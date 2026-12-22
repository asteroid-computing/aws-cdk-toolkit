// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package gc

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"golang.org/x/sync/errgroup"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// S3 is the part of the S3 API a collection uses.
type S3 interface {
	ListObjectsV2(ctx context.Context, in *s3.ListObjectsV2Input, opts ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
	GetObjectTagging(ctx context.Context, in *s3.GetObjectTaggingInput, opts ...func(*s3.Options)) (*s3.GetObjectTaggingOutput, error)
	PutObjectTagging(ctx context.Context, in *s3.PutObjectTaggingInput, opts ...func(*s3.Options)) (*s3.PutObjectTaggingOutput, error)
	DeleteObjectTagging(ctx context.Context, in *s3.DeleteObjectTaggingInput, opts ...func(*s3.Options)) (*s3.DeleteObjectTaggingOutput, error)
}

// objectAsset is an object in the bootstrap bucket: upstream's ObjectAsset.
type objectAsset struct {
	key  string
	size int64

	tags     []types.Tag
	tagsRead bool // whether tags has been read, which a response without a tag set leaves false
}

func (o *objectAsset) bytes() int64 { return o.size }

// fileName returns the key up to its first ".", the asset's hash, which a stack names when the object is in use.
//
// M.3-D17: mirrors upstream, approved by the owner (#95): a key starting with "." has the empty name, which every text contains, so the object is in use while any stack is live, and unused otherwise, as any key that isn't an asset's is judged by its name.
func (o *objectAsset) fileName() string {
	name, _, _ := strings.Cut(o.key, ".")
	return name
}

// readTags reads the object's tags, which a batch does once.
func (o *objectAsset) readTags(ctx context.Context, client S3, bucket string) error {
	out, err := client.GetObjectTagging(ctx, &s3.GetObjectTaggingInput{Bucket: aws.String(bucket), Key: aws.String(o.key)})
	if err != nil {
		return err
	}
	o.tags, o.tagsRead = out.TagSet, out.TagSet != nil
	return nil
}

// isolatedTag returns the value of the object's isolated tag, found by its key, and whether it has one.
func (o *objectAsset) isolatedTag() (string, bool) {
	for _, t := range o.tags {
		if aws.ToString(t.Key) == s3IsolatedTag {
			return aws.ToString(t.Value), true
		}
	}
	return "", false
}

func (o *objectAsset) hasIsolatedTag() bool {
	_, ok := o.isolatedTag()
	return ok
}

// isolatedSince returns the value of the object's isolated tag, and whether it has one that isn't blank.
//
// A blank value, empty or white space alone, counts as no tag, so the object is tagged again with the pass's start and gets the whole buffer, which fixes an upstream defect (M.3-D13, #95): upstream converts a value of white space to 0, so the object reads as isolated in 1970, old enough to delete, and an empty value never becomes old enough, nor is it tagged again.
func (o *objectAsset) isolatedSince() (string, bool) {
	v, ok := o.isolatedTag()
	return v, ok && !blank(v)
}

// isolatedTagBefore reports whether the object was tagged isolated before limit, a time value: its tag's value converted as Number converts it, and compared as a Date.
// A blank value, or one that isn't a valid Date, is never before anything.
func (o *objectAsset) isolatedTagBefore(limit int64, limitValid bool) bool {
	v, ok := o.isolatedSince()
	if !ok {
		return false
	}
	return before(jsNumber(v), limit, limitValid)
}

// requireTags fails, as upstream's getTag and hasTag throw, when an object's tags weren't read: an isolated object's first, which the deletable filter meets before the untaggable filter meets an object in use.
func requireTags(isolated, notIsolated []*objectAsset) error {
	for _, o := range isolated {
		if !o.tagsRead {
			return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "TagsNotLoaded", Msg: "Cannot call getTag before allTags"}
		}
	}
	for _, o := range notIsolated {
		if !o.tagsRead {
			return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "TagsNotLoaded", Msg: "Cannot call hasTag before allTags"}
		}
	}
	return nil
}

// collectS3 collects the bootstrap bucket's objects: upstream's garbageCollectS3.
func (c *collector) collectS3(ctx context.Context) error {
	bucket, err := c.toolkit.BucketName()
	if err != nil {
		return err
	}
	count, err := countObjects(ctx, c.s3, bucket)
	if err != nil {
		return err
	}
	p := newPrinter(c.io, count, c.opts.Action)
	if err := c.io.Debugf(ctx, "Found bootstrap bucket %s with %d objects", bucket, count); err != nil {
		return err
	}
	err = c.s3Batches(ctx, p, bucket, count)
	if err != nil {
		err = failed("S3GarbageCollectionFailed", "", err)
	}
	if perr := p.stop(ctx); err == nil {
		err = perr
	}
	return err
}

func (c *collector) s3Batches(ctx context.Context, p *printer, bucket string, count int) error {
	start := now()
	graceDays := c.opts.RollbackBufferDays
	if err := c.io.Debugf(ctx, "Parsing through %d objects in batches", count); err != nil {
		return err
	}
	if err := p.start(ctx); err != nil {
		return err
	}
	return bucketBatches(ctx, c.s3, bucket, start, c.opts.CreatedBufferDays, func(batch []*objectAsset) error {
		if err := c.refresh.noOlderThan(ctx, refreshHorizon); err != nil {
			return err
		}
		active := c.active.snapshot()
		var isolated, notIsolated []*objectAsset
		for _, o := range batch {
			if !active.contains(o.fileName()) {
				isolated = append(isolated, o)
			} else {
				notIsolated = append(notIsolated, o)
			}
		}
		if err := c.debug(ctx, fmt.Sprintf("%d isolated assets", len(isolated)), fmt.Sprintf("%d not isolated assets", len(notIsolated)), fmt.Sprintf("%d objects total", len(batch))); err != nil {
			return err
		}

		deletables, taggables, untaggables := isolated, []*objectAsset(nil), []*objectAsset(nil)
		if graceDays > 0 {
			if err := c.io.Debugf(ctx, "Filtering out assets that are not old enough to delete"); err != nil {
				return err
			}
			if err := eachObject(ctx, batch, func(o *objectAsset) error { return o.readTags(ctx, c.s3, bucket) }); err != nil {
				return err
			}
			if err := requireTags(isolated, notIsolated); err != nil {
				return err
			}
			limit, valid := cutoff(start, graceDays)
			deletables = filter(isolated, func(o *objectAsset) bool { return o.isolatedTagBefore(limit, valid) })
			taggables = filter(isolated, func(o *objectAsset) bool { _, ok := o.isolatedSince(); return !ok })
			untaggables = filter(notIsolated, (*objectAsset).hasIsolatedTag)
		}
		if err := c.debug(ctx, fmt.Sprintf("%d deletable assets", len(deletables)), fmt.Sprintf("%d taggable assets", len(taggables)), fmt.Sprintf("%d assets to untag", len(untaggables))); err != nil {
			return err
		}

		if c.opts.Action.tags() && len(taggables) > 0 {
			if err := c.tagS3(ctx, p, bucket, taggables, start); err != nil {
				return err
			}
		}
		if c.opts.Action.tags() && len(untaggables) > 0 {
			if err := c.untagS3(ctx, bucket, untaggables); err != nil {
				return err
			}
		}
		if c.opts.Action == ActionPrint {
			p.reportEligible(len(isolated), totalSize(isolated))
		}
		p.reportScanned(len(batch))
		return nil
	})
}

// maxTagCalls is the most objects whose tags are read or written at once: upstream's P_LIMIT.
const maxTagCalls = 50

// untagGrace is how long an object being untagged when the collection is cancelled has to get its other tags back.
// The SDK's requests have no timeout, so without it a stalled connection would hold the collection.
const untagGrace = 30 * time.Second

// outlive returns a context with ctx's values that is done grace after ctx is, or once the function it returns is called.
func outlive(ctx context.Context, grace time.Duration) (context.Context, context.CancelFunc) {
	longer, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() {
		select {
		case <-time.After(grace):
			cancel()
		case <-longer.Done():
		}
	})
	return longer, func() {
		stop()
		cancel()
	}
}

// eachObject calls fn with each object, at most [maxTagCalls] at once, and returns the first error, starting no more once there is one or ctx is done, and waiting for those already started.
func eachObject(ctx context.Context, objects []*objectAsset, fn func(*objectAsset) error) error {
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(maxTagCalls)
	for _, o := range objects {
		g.Go(func() error {
			if err := gctx.Err(); err != nil {
				return err
			}
			return fn(o)
		})
	}
	return g.Wait()
}

// tagS3 tags each object as isolated since start.
// An object that has S3's limit of 10 tags already has no room for the isolated tag: it is left untagged, with a warning, and not counted, so it is never marked or deleted, and the rest of the pass goes on (M.3-D7).
// Any other error S3 returns fails the pass.
func (c *collector) tagS3(ctx context.Context, p *printer, bucket string, taggables []*objectAsset, start int64) error {
	tagged := make([]*objectAsset, 0, len(taggables))
	for _, o := range taggables {
		if len(otherTags(o.tags)) >= s3MaxTags {
			if err := c.io.Warnf(ctx, "Not tagging %s as isolated: it has %d tags, S3's limit, so it won't be deleted", o.key, s3MaxTags); err != nil {
				return err
			}
			continue
		}
		tagged = append(tagged, o)
	}
	if err := eachObject(ctx, tagged, func(o *objectAsset) error {
		_, err := c.s3.PutObjectTagging(ctx, &s3.PutObjectTaggingInput{Bucket: aws.String(bucket), Key: aws.String(o.key), Tagging: &types.Tagging{TagSet: isolatedTagSet(o.tags, start)}})
		return err
	}); err != nil {
		return err
	}
	p.reportTagged(len(tagged), totalSize(tagged))
	return c.io.Debugf(ctx, "Tagged %d assets", len(tagged))
}

// s3MaxTags is the most tags S3 lets an object have.
const s3MaxTags = 10

// isolatedTagSet returns the tag set that marks an object as isolated since start, in milliseconds, given its tags: its other tags, in order, then the isolated tag, which replaces a blank one (M.3-D13).
//
// The object's other tags are kept, which fixes an upstream defect (M.3-D7, #95): upstream writes the isolated tag alone, so tagging an object drops its other tags, though untagging keeps them.
// An object with S3's limit of 10 tags already has no room for the isolated tag, so tagS3 leaves it untagged.
func isolatedTagSet(tags []types.Tag, start int64) []types.Tag {
	return append(otherTags(tags), types.Tag{Key: aws.String(s3IsolatedTag), Value: aws.String(strconv.FormatInt(start, 10))})
}

// otherTags returns the tags that aren't the isolated tag, in order, never nil.
func otherTags(tags []types.Tag) []types.Tag {
	rest := make([]types.Tag, 0, len(tags)+1)
	for _, t := range tags {
		if aws.ToString(t.Key) != s3IsolatedTag {
			rest = append(rest, t)
		}
	}
	return rest
}

// untagS3 removes the isolated tag from each object, keeping its other tags: it deletes the tag set and then puts back the rest.
// Untagging isn't counted in the progress, as upstream treats it as a detail.
func (c *collector) untagS3(ctx context.Context, bucket string, untaggables []*objectAsset) error {
	if err := eachObject(ctx, untaggables, func(o *objectAsset) error {
		// Once an object's tags are deleted they must be put back, even when ctx is done.
		ctx, cancel := outlive(ctx, untagGrace)
		defer cancel()
		if _, err := c.s3.DeleteObjectTagging(ctx, &s3.DeleteObjectTaggingInput{Bucket: aws.String(bucket), Key: aws.String(o.key)}); err != nil {
			return err
		}
		_, err := c.s3.PutObjectTagging(ctx, &s3.PutObjectTaggingInput{Bucket: aws.String(bucket), Key: aws.String(o.key), Tagging: &types.Tagging{TagSet: otherTags(o.tags)}})
		return err
	}); err != nil {
		return err
	}
	return c.io.Debugf(ctx, "Untagged %d assets", len(untaggables))
}

// countObjects returns the number of objects in bucket: upstream's numObjectsInBucket.
func countObjects(ctx context.Context, client S3, bucket string) (int, error) {
	total := 0
	var token *string
	for {
		out, err := client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(bucket), ContinuationToken: token})
		if err != nil {
			return 0, err
		}
		total += int(aws.ToInt32(out.KeyCount))
		if token = out.NextContinuationToken; aws.ToString(token) == "" {
			return total, nil
		}
	}
}

// bucketBatches calls fn with the bucket's objects in batches of at least [batchSize], listing a page at a time until a batch is full or the listing ends: upstream's readBucketInBatches.
// An object is left out unless it has a key and was last modified before the created buffer's cutoff; one with no time is taken as modified at start, so it never is.
func bucketBatches(ctx context.Context, client S3, bucket string, start int64, createdBufferDays float64, fn func([]*objectAsset) error) error {
	limit, valid := cutoff(start, createdBufferDays)
	var token *string
	for {
		var batch []*objectAsset
		for len(batch) < batchSize {
			out, err := client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(bucket), ContinuationToken: token})
			if err != nil {
				return err
			}
			for _, obj := range out.Contents {
				key := aws.ToString(obj.Key)
				modified := start
				if obj.LastModified != nil {
					modified = obj.LastModified.UnixMilli()
				}
				if key != "" && before(float64(modified), limit, valid) {
					batch = append(batch, &objectAsset{key: key, size: aws.ToInt64(obj.Size)})
				}
			}
			if token = out.NextContinuationToken; aws.ToString(token) == "" {
				break
			}
		}
		if len(batch) > 0 {
			if err := fn(batch); err != nil {
				return err
			}
		}
		if aws.ToString(token) == "" {
			return nil
		}
	}
}

// filter returns the elements of xs that keep reports true for, in order.
func filter[A any](xs []A, keep func(A) bool) []A {
	var out []A
	for _, x := range xs {
		if keep(x) {
			out = append(out, x)
		}
	}
	return out
}
