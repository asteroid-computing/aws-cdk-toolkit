// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package gc

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/jsonjs"
)

// ECR is the part of the ECR API a collection uses.
type ECR interface {
	ListImages(ctx context.Context, in *ecr.ListImagesInput, opts ...func(*ecr.Options)) (*ecr.ListImagesOutput, error)
	DescribeImages(ctx context.Context, in *ecr.DescribeImagesInput, opts ...func(*ecr.Options)) (*ecr.DescribeImagesOutput, error)
	BatchGetImage(ctx context.Context, in *ecr.BatchGetImageInput, opts ...func(*ecr.Options)) (*ecr.BatchGetImageOutput, error)
	PutImage(ctx context.Context, in *ecr.PutImageInput, opts ...func(*ecr.Options)) (*ecr.PutImageOutput, error)
	BatchDeleteImage(ctx context.Context, in *ecr.BatchDeleteImageInput, opts ...func(*ecr.Options)) (*ecr.BatchDeleteImageOutput, error)
}

// imageAsset is an image in the bootstrap repository: upstream's ImageAsset.
type imageAsset struct {
	digest   string
	size     int64
	tags     []string
	manifest string
}

func (i *imageAsset) bytes() int64 { return i.size }

// isolatedTag returns the image's first tag that contains the isolated tag, and whether it has one.
func (i *imageAsset) isolatedTag() (string, bool) {
	for _, t := range i.tags {
		if strings.Contains(t, ecrIsolatedTag) {
			return t, true
		}
	}
	return "", false
}

func (i *imageAsset) hasIsolatedTag() bool {
	_, ok := i.isolatedTag()
	return ok
}

// isolatedSince returns the time field of the image's first isolated tag that has one, the fourth "-"-separated field of <i>-aws-cdk.isolated-<ms>, and whether there is one.
//
// A tag whose field is missing or blank counts as no tag, so the image is tagged again with the time it is tagged and gets the whole buffer, which fixes an upstream defect (M.3-D13, #95): upstream reads the first isolated tag only, and one without a time never becomes old enough, nor is the image tagged again.
// ECR's tags can't hold white space, so a blank field here is a missing or empty one; the rule is the object's, whose white space upstream converts to 0, a tag from 1970.
// The tag again is a second isolated tag, since PutImage adds a tag, so the first with a time is the one read.
func (i *imageAsset) isolatedSince() (string, bool) {
	for _, t := range i.tags {
		if !strings.Contains(t, ecrIsolatedTag) {
			continue
		}
		if fields := strings.Split(t, "-"); len(fields) >= 4 && !blank(fields[3]) {
			return fields[3], true
		}
	}
	return "", false
}

// isolatedTagBefore reports whether the image was tagged isolated before limit, a time value: its isolated tag's time field converted as Number converts it, and compared as a Date.
// A missing or blank field, or one that isn't a valid Date, is never before anything.
func (i *imageAsset) isolatedTagBefore(limit int64, limitValid bool) bool {
	v, ok := i.isolatedSince()
	if !ok {
		return false
	}
	return before(jsNumber(v), limit, limitValid)
}

// imageTag returns the isolated tag for the nth image tagged in a batch, with the time it is tagged, since ':' isn't valid in an ECR tag.
func imageTag(n int) string {
	return fmt.Sprintf("%d-%s-%d", n, ecrIsolatedTag, now())
}

// collectECR collects the bootstrap repository's images: upstream's garbageCollectEcr.
func (c *collector) collectECR(ctx context.Context) error {
	repo, err := c.toolkit.RepositoryName()
	if err != nil {
		return err
	}
	count, err := countImages(ctx, c.ecr, repo)
	if err != nil {
		return err
	}
	p := newPrinter(c.io, count, c.opts.Action)
	if err := c.io.Debugf(ctx, "Found bootstrap repo %s with %d images", repo, count); err != nil {
		return err
	}
	err = c.ecrBatches(ctx, p, repo, count)
	if err != nil {
		err = failed("EcrGarbageCollectionFailed", "", err)
	}
	if perr := p.stop(ctx); err == nil {
		err = perr
	}
	return err
}

func (c *collector) ecrBatches(ctx context.Context, p *printer, repo string, count int) error {
	start := now()
	graceDays := c.opts.RollbackBufferDays
	if err := c.io.Debugf(ctx, "Parsing through %d images in batches", count); err != nil {
		return err
	}
	if err := p.start(ctx); err != nil {
		return err
	}
	return repoBatches(ctx, c.ecr, repo, start, c.opts.CreatedBufferDays, func(batch []*imageAsset) error {
		if err := c.refresh.noOlderThan(ctx, refreshHorizon); err != nil {
			return err
		}
		active := c.active.snapshot()
		var isolated, notIsolated []*imageAsset
		for _, img := range batch {
			if !slices.ContainsFunc(img.tags, active.contains) {
				isolated = append(isolated, img)
			} else {
				notIsolated = append(notIsolated, img)
			}
		}
		if err := c.debug(ctx, fmt.Sprintf("%d isolated images", len(isolated)), fmt.Sprintf("%d not isolated images", len(notIsolated)), fmt.Sprintf("%d images total", len(batch))); err != nil {
			return err
		}

		deletables, taggables, untaggables := isolated, []*imageAsset(nil), []*imageAsset(nil)
		if graceDays > 0 {
			if err := c.io.Debugf(ctx, "Filtering out images that are not old enough to delete"); err != nil {
				return err
			}
			limit, valid := cutoff(start, graceDays)
			deletables = filter(isolated, func(img *imageAsset) bool { return img.isolatedTagBefore(limit, valid) })
			taggables = filter(isolated, func(img *imageAsset) bool { _, ok := img.isolatedSince(); return !ok })
			untaggables = filter(notIsolated, (*imageAsset).hasIsolatedTag)
		}
		if err := c.debug(ctx, fmt.Sprintf("%d deletable assets", len(deletables)), fmt.Sprintf("%d taggable assets", len(taggables)), fmt.Sprintf("%d assets to untag", len(untaggables))); err != nil {
			return err
		}

		if c.opts.Action.tags() && len(taggables) > 0 {
			if err := c.tagECR(ctx, p, repo, taggables); err != nil {
				return err
			}
		}
		if c.opts.Action.tags() && len(untaggables) > 0 {
			if err := c.untagECR(ctx, repo, untaggables); err != nil {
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

// tagECR adds an isolated tag to each image, one at a time, by putting its manifest again with the new tag.
// An access-denied error fails the collection; any other leaves the image untagged until a later run, with a debug message, as upstream does for a tag that collides.
// Only the images whose tagging succeeded are counted as tagged, which fixes an upstream defect (M.3-D15, #95): upstream counts every image it tried to tag, its failures included.
func (c *collector) tagECR(ctx context.Context, p *printer, repo string, taggables []*imageAsset) error {
	var tagged []*imageAsset
	for n, img := range taggables {
		_, err := c.ecr.PutImage(ctx, &ecr.PutImageInput{RepositoryName: aws.String(repo), ImageDigest: aws.String(img.digest), ImageManifest: aws.String(img.manifest), ImageTag: aws.String(imageTag(n))})
		if err == nil {
			tagged = append(tagged, img)
			continue
		}
		if isAccessDenied(err) || ctx.Err() != nil {
			return err
		}
		tags, jerr := jsonStrings(img.tags)
		if jerr != nil {
			return jerr
		}
		if err := c.io.Debugf(ctx, "Warning: unable to tag image %s with %s due to the following error: %s", tags, imageTag(n), jsString(err)); err != nil {
			return err
		}
	}
	p.reportTagged(len(tagged), totalSize(tagged))
	return c.io.Debugf(ctx, "Tagged %d assets", len(tagged))
}

// isAccessDenied reports whether err is an AWS error named AccessDenied or AccessDeniedException: upstream's isAccessDeniedError.
func isAccessDenied(err error) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) && (apiErr.ErrorCode() == "AccessDenied" || apiErr.ErrorCode() == "AccessDeniedException")
}

// jsonStrings returns ss as JSON.stringify writes an array of strings.
func jsonStrings(ss []string) (string, error) {
	b, err := json.Marshal(ss)
	if err != nil {
		return "", err
	}
	b, err = jsonjs.Stringify(b, "")
	return string(b), err
}

// untagECR removes each image's first isolated tag, one at a time, with BatchDeleteImage naming the tag, which removes the tag and leaves the image, as long as it has another.
// Untagging isn't counted in the progress, as upstream treats it as a detail.
//
// M.3-D18: mirrors upstream, approved by the owner (#95): ECR deletes an image whose last tag goes, but an image is untagged only when it is in use, so it has another tag a stack names, unless its isolated tag is itself the only one a stack's text contains.
func (c *collector) untagECR(ctx context.Context, repo string, untaggables []*imageAsset) error {
	for _, img := range untaggables {
		tag, _ := img.isolatedTag()
		if _, err := c.ecr.BatchDeleteImage(ctx, &ecr.BatchDeleteImageInput{RepositoryName: aws.String(repo), ImageIds: []types.ImageIdentifier{{ImageTag: aws.String(tag)}}}); err != nil {
			return err
		}
	}
	return c.io.Debugf(ctx, "Untagged %d assets", len(untaggables))
}

// countImages returns the number of image IDs in repo, tagged or not: upstream's numImagesInRepo.
func countImages(ctx context.Context, client ECR, repo string) (int, error) {
	total := 0
	var token *string
	for {
		out, err := client.ListImages(ctx, &ecr.ListImagesInput{RepositoryName: aws.String(repo), NextToken: token})
		if err != nil {
			return 0, err
		}
		total += len(out.ImageIds)
		if token = out.NextToken; aws.ToString(token) == "" {
			return total, nil
		}
	}
}

// repoBatches calls fn with the repository's tagged images in batches of at least [batchSize], listing a page at a time until a batch is full or the listing ends: upstream's readRepoInBatches.
// A page's images are described, and their manifests read, by digest; an image is left out unless it has a digest and was pushed before the created buffer's cutoff, and one with no time is taken as pushed at start, so it never is.
// Images with no tag are never listed.
func repoBatches(ctx context.Context, client ECR, repo string, start int64, createdBufferDays float64, fn func([]*imageAsset) error) error {
	limit, valid := cutoff(start, createdBufferDays)
	var token *string
	for {
		var batch []*imageAsset
		for len(batch) < batchSize {
			out, err := client.ListImages(ctx, &ecr.ListImagesInput{RepositoryName: aws.String(repo), NextToken: token})
			if err != nil {
				return err
			}
			if len(out.ImageIds) == 0 {
				// An empty page follows its next token, which fixes an upstream defect (M.3-D14, #95): upstream stops the batch without taking the page's token, so the next batch asks for the same page again, until the context ends.
				if token = out.NextToken; aws.ToString(token) == "" {
					break
				}
				continue
			}
			ids := taggedDigests(out.ImageIds)
			described, err := client.DescribeImages(ctx, &ecr.DescribeImagesInput{RepositoryName: aws.String(repo), ImageIds: ids})
			if err != nil {
				return err
			}
			got, err := client.BatchGetImage(ctx, &ecr.BatchGetImageInput{RepositoryName: aws.String(repo), ImageIds: ids})
			if err != nil {
				return err
			}
			for _, d := range described.ImageDetails {
				var manifest string
				for _, img := range got.Images {
					if img.ImageId != nil && aws.ToString(img.ImageId.ImageDigest) == aws.ToString(d.ImageDigest) {
						manifest = aws.ToString(img.ImageManifest)
						break
					}
				}
				pushed := start
				if d.ImagePushedAt != nil {
					pushed = d.ImagePushedAt.UnixMilli()
				}
				if aws.ToString(d.ImageDigest) != "" && before(float64(pushed), limit, valid) {
					batch = append(batch, &imageAsset{digest: *d.ImageDigest, size: aws.ToInt64(d.ImageSizeInBytes), tags: d.ImageTags, manifest: manifest})
				}
			}
			if token = out.NextToken; aws.ToString(token) == "" {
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

// taggedDigests returns the distinct digests of the image IDs that have both a digest and a tag, in the order first seen: upstream's imageMap.
// The result is never nil, so that a page of untagged images describes no image, rather than every image in the repository, as DescribeImages without image IDs would.
func taggedDigests(ids []types.ImageIdentifier) []types.ImageIdentifier {
	out := []types.ImageIdentifier{}
	seen := map[string]bool{}
	for _, id := range ids {
		digest := aws.ToString(id.ImageDigest)
		if digest == "" || aws.ToString(id.ImageTag) == "" || seen[digest] {
			continue
		}
		seen[digest] = true
		out = append(out, types.ImageIdentifier{ImageDigest: aws.String(digest)})
	}
	return out
}
