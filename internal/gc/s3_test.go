// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package gc

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The S3 tests of upstream's garbage-collection.test.ts that delete nothing, against the bucket model, then tests of the safety rules at their boundaries.
// Upstream's "rollbackBufferDays > 0 -- assets to be tagged" uses the full action and checks that nothing is deleted; it runs here with the tag action, as "action = tag -- does not delete" does, so the two are one test (M.3-D12).

// The toolkit stack is one of the stacks ListStacks gives, which upstream's mocked ToolkitInfo isn't, so three stacks are read where upstream reads two.

func TestS3TagsIsolatedObjects(t *testing.T) {
	e := newEnv(t)
	e.defaultObjects()
	if err := e.collect(t, Options{Action: ActionTag, Type: TypeS3, RollbackBufferDays: 3}); err != nil {
		t.Fatal(err)
	}
	if got := e.calls("ListStacks"); got != 1 {
		t.Errorf("ListStacks calls = %d, want 1", got)
	}
	if got := e.calls("ListObjectsV2"); got != 2 {
		t.Errorf("ListObjectsV2 calls = %d, want 2", got)
	}
	if got := e.calls("GetObjectTagging"); got != 3 {
		t.Errorf("GetObjectTagging calls = %d, want 3", got)
	}
	// asset2 already has the tag, though its value isn't a time.
	var tagged []string
	for _, c := range e.f.CallsTo("PutObjectTagging") {
		tagged = append(tagged, c.Params.Get("Key"))
	}
	slices.Sort(tagged)
	if !slices.Equal(tagged, []string{"asset1", "asset3"}) {
		t.Errorf("PutObjectTagging keys = %q, want asset1 and asset3", tagged)
	}
	want := []awsfake.S3Tag{{Key: "aws-cdk:isolated", Value: "946684800000"}}
	for _, key := range []string{"asset1", "asset3"} {
		if got := e.bucket.tags(key); !slices.Equal(got, want) {
			t.Errorf("%s tags = %v, want %v", key, got, want)
		}
	}
	if got := e.calls("DeleteObjectTagging"); got != 0 {
		t.Errorf("DeleteObjectTagging calls = %d, want 0", got)
	}
	e.wantDebug(t, "true false", "Parsing through 3 stacks", "Done parsing through stacks", "Found bootstrap bucket BUCKET_NAME with 3 objects", "Parsing through 3 objects in batches", "3 isolated assets", "0 not isolated assets", "3 objects total", "Filtering out assets that are not old enough to delete", "0 deletable assets", "2 taggable assets", "0 assets to untag", "Tagged 2 assets")
	if got, want := e.texts(iohost.LevelInfo), []string{"[100.00%] 3 files scanned: 2 assets (0.00 MiB) tagged, 0 assets (0.00 MiB) deleted."}; !slices.Equal(got, want) {
		t.Errorf("info messages = %q, want %q", got, want)
	}
}

func TestS3PrintReadsTagsButWritesNone(t *testing.T) {
	e := newEnv(t)
	e.defaultObjects()
	// An object in use with the isolated tag isn't untagged either.
	e.bucket.add(&fakeObject{key: "abcde.zip", modified: new(daysAgo(10)), tags: []awsfake.S3Tag{{Key: s3IsolatedTag, Value: "1"}}})
	if err := e.collect(t, Options{Action: ActionPrint, Type: TypeS3, RollbackBufferDays: 3}); err != nil {
		t.Fatal(err)
	}
	if got := e.calls("GetObjectTagging"); got != 4 {
		t.Errorf("GetObjectTagging calls = %d, want 4", got)
	}
	if got := e.calls("PutObjectTagging") + e.calls("DeleteObjectTagging"); got != 0 {
		t.Errorf("tagging calls = %d, want 0", got)
	}
	e.wantDebug(t, "3 isolated assets", "1 not isolated assets", "1 assets to untag")
	if got, want := e.texts(iohost.LevelInfo), []string{"[100.00%] 4 files scanned: 3 assets (0.00 MiB) eligible for deletion."}; !slices.Equal(got, want) {
		t.Errorf("info messages = %q, want %q", got, want)
	}
}

// With no rollback buffer, no tag is read or written, whatever the action; a negative buffer, which upstream's > 0 takes as none, is refused (M.3-D4, TestCollectRefusesNegativeBuffers).
func TestS3NoRollbackBufferTouchesNoTags(t *testing.T) {
	for _, action := range []Action{ActionPrint, ActionTag} {
		t.Run(fmt.Sprintf("action %d", action), func(t *testing.T) {
			e := newEnv(t)
			e.defaultObjects()
			if err := e.collect(t, Options{Action: action, Type: TypeS3}); err != nil {
				t.Fatal(err)
			}
			if got := e.calls("GetObjectTagging") + e.calls("PutObjectTagging") + e.calls("DeleteObjectTagging"); got != 0 {
				t.Errorf("tagging calls = %d, want 0", got)
			}
			e.wantDebug(t, "3 isolated assets", "3 deletable assets", "0 taggable assets", "0 assets to untag")
		})
	}
}

// The smallest positive buffer reads tags.
func TestS3TinyRollbackBufferReadsTags(t *testing.T) {
	e := newEnv(t)
	e.defaultObjects()
	if err := e.collect(t, Options{Action: ActionPrint, Type: TypeS3, RollbackBufferDays: math.SmallestNonzeroFloat64}); err != nil {
		t.Fatal(err)
	}
	if got := e.calls("GetObjectTagging"); got != 3 {
		t.Errorf("GetObjectTagging calls = %d, want 3", got)
	}
}

// Upstream's "tag only" test with a large number of objects: 10,000, every fifth in use, and every other one tagged, so that 4,000 isolated objects are tagged and 1,000 in use are untagged.
// The bucket gives pages of 1,000, where upstream's mock gives all 10,000 at once, so it is listed ten times to count and ten to read.
func TestS3TagsManyObjects(t *testing.T) {
	const keyCount = 10000
	e := newEnv(t)
	var inUse []string
	for i := 0; i < keyCount; i += 5 {
		inUse = append(inUse, fmt.Sprintf("asset%dhash", i))
	}
	e.stack("Stack3", "CREATE_COMPLETE", "abcde", inUse...)
	for i := range keyCount {
		o := &fakeObject{key: fmt.Sprintf("asset%dhash", i), modified: new(time.Unix(0, 0))}
		if i%2 == 0 {
			o.tags = []awsfake.S3Tag{{Key: s3IsolatedTag, Value: strconv.FormatInt(daysAgo(30).UnixMilli(), 10)}}
		}
		e.bucket.add(o)
	}
	if err := e.collect(t, Options{Action: ActionTag, Type: TypeS3, RollbackBufferDays: 1}); err != nil {
		t.Fatal(err)
	}
	for op, want := range map[string]int{"ListStacks": 1, "ListObjectsV2": 20, "GetObjectTagging": keyCount, "DeleteObjectTagging": 1000, "PutObjectTagging": 5000} {
		if got := e.calls(op); got != want {
			t.Errorf("%s calls = %d, want %d", op, got, want)
		}
	}
	e.wantDebug(t, "800 isolated assets", "200 not isolated assets", "1000 objects total", "400 deletable assets", "400 taggable assets", "100 assets to untag")
}

// A batch takes pages until it holds at least 1,000 objects, counting only those old enough.
func TestS3BatchesFillAcrossPages(t *testing.T) {
	e := newEnv(t)
	e.bucket.pageSize = 400
	for i := range 2500 {
		modified := daysAgo(10)
		if i%400 == 0 {
			modified = epoch // too young
		}
		e.bucket.add(&fakeObject{key: fmt.Sprintf("k%d", i), modified: &modified})
	}
	if err := e.collect(t, Options{Action: ActionPrint, Type: TypeS3}); err != nil {
		t.Fatal(err)
	}
	var totals []string
	for _, d := range e.texts(iohost.LevelDebug) {
		var n int
		if _, err := fmt.Sscanf(d, "%d objects total", &n); err == nil {
			totals = append(totals, d)
		}
	}
	// Pages of 399, 399 and 399 old objects make the first batch, the next three pages the second, and the last page of 100, one of them young, the third.
	if want := []string{"1197 objects total", "1197 objects total", "99 objects total"}; !slices.Equal(totals, want) {
		t.Errorf("batches = %q, want %q", totals, want)
	}
	if got := e.calls("ListObjectsV2"); got != 14 {
		t.Errorf("ListObjectsV2 calls = %d, want 7 to count and 7 to read", got)
	}
	if got := e.texts(iohost.LevelInfo); len(got) != 1 || got[0] != "[99.72%] 2493 files scanned: 2493 assets (0.00 MiB) eligible for deletion." {
		t.Errorf("info messages = %q", got)
	}
}

// A batch is full at 1,000 objects: pages of 333 make a batch of four pages, 1,332, not three, 999.
func TestS3BatchSize(t *testing.T) {
	e := newEnv(t)
	e.bucket.pageSize = 333
	for i := range 1400 {
		e.bucket.add(&fakeObject{key: fmt.Sprintf("k%d", i), modified: new(daysAgo(10))})
	}
	if err := e.collect(t, Options{Action: ActionPrint, Type: TypeS3}); err != nil {
		t.Fatal(err)
	}
	e.wantDebug(t, "1332 objects total", "68 objects total")
}

// The created buffer's cutoff is strict, to the millisecond: an object modified exactly at the start less the buffer is kept out of the batch, as is one with no time, or one modified after the start.
func TestS3CreatedBufferCutoff(t *testing.T) {
	for _, tc := range []struct {
		name     string
		days     float64
		modified *time.Time
		want     bool
	}{
		{"a millisecond before the cutoff", 1, new(daysAgo(1).Add(-time.Millisecond)), true},
		{"at the cutoff", 1, new(daysAgo(1)), false},
		{"a millisecond after the cutoff", 1, new(daysAgo(1).Add(time.Millisecond)), false},
		{"no buffer, a millisecond before the start", 0, new(epoch.Add(-time.Millisecond)), true},
		{"no buffer, at the start", 0, new(epoch), false},
		{"no buffer, a year after the start", 0, new(epoch.AddDate(1, 0, 0)), false},
		{"no time, no buffer", 0, nil, false},
		// A fractional cutoff is a Date, truncated toward zero: 2^-27 days is 0.64 ms, so the cutoff is a millisecond before the start.
		{"truncated cutoff, at it", 1.0 / (1 << 27), new(epoch.Add(-time.Millisecond)), false},
		{"truncated cutoff, before it", 1.0 / (1 << 27), new(epoch.Add(-2 * time.Millisecond)), true},
		// A cutoff beyond a Date's range is an invalid Date, which nothing is before.
		{"cutoff out of range", 2e8, new(time.Unix(0, 0)), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.bucket.add(&fakeObject{key: "qqq.zip", modified: tc.modified})
			if err := e.collect(t, Options{Action: ActionPrint, Type: TypeS3, CreatedBufferDays: tc.days}); err != nil {
				t.Fatal(err)
			}
			want := "[0.00%] 0 files scanned: 0 assets (0.00 MiB) eligible for deletion."
			if tc.want {
				want = "[100.00%] 1 files scanned: 1 assets (0.00 MiB) eligible for deletion."
			}
			if got := e.texts(iohost.LevelInfo); len(got) != 1 || got[0] != want {
				t.Errorf("info messages = %q, want %q", got, want)
			}
		})
	}
}

// An object with no key is left out; the count is the pages' KeyCount; and an empty continuation token ends the listing, as JavaScript's falsy "" does.
func TestS3ListingEdges(t *testing.T) {
	e := newEnv(t)
	e.f.On("ListObjectsV2", `<ListBucketResult><KeyCount>7</KeyCount><NextContinuationToken></NextContinuationToken><Contents><Size>5</Size><LastModified>1990-01-01T00:00:00.000Z</LastModified></Contents><Contents><Key>k</Key><Size>7</Size><LastModified>1990-01-01T00:00:00.000Z</LastModified></Contents></ListBucketResult>`)
	if err := e.collect(t, Options{Action: ActionPrint, Type: TypeS3}); err != nil {
		t.Fatal(err)
	}
	e.wantDebug(t, "Found bootstrap bucket BUCKET_NAME with 7 objects", "1 objects total")
	if got := e.calls("ListObjectsV2"); got != 2 {
		t.Errorf("ListObjectsV2 calls = %d, want 2", got)
	}
}

// A listing with nothing old enough makes no batch.
func TestS3NoBatchWhenNothingIsOldEnough(t *testing.T) {
	e := newEnv(t)
	e.bucket.add(&fakeObject{key: "qqq", modified: new(epoch)})
	if err := e.collect(t, Options{Action: ActionPrint, Type: TypeS3}); err != nil {
		t.Fatal(err)
	}
	for _, d := range e.texts(iohost.LevelDebug) {
		if strings.HasSuffix(d, "objects total") {
			t.Errorf("debug message %q, want no batch", d)
		}
	}
}

// An object is in use when its key, up to its first ".", is in a live stack's text.
func TestS3ObjectsInUseByKeyPrefix(t *testing.T) {
	e := newEnv(t)
	e.stack("Assets", "CREATE_COMPLETE", "abcde", "s3://bucket/cafe.zip", "beef")
	for _, key := range []string{"cafe.zip", "cafe.json", "beef.tar.gz", "cafe", "caf.zip", "beefy.zip", "be.e.f", ".zip", "fine.zip"} {
		e.bucket.add(&fakeObject{key: key, modified: new(daysAgo(10)), tags: []awsfake.S3Tag{{Key: s3IsolatedTag, Value: "1"}}})
	}
	if err := e.collect(t, Options{Action: ActionTag, Type: TypeS3, RollbackBufferDays: 1}); err != nil {
		t.Fatal(err)
	}
	// "caf", "be" and "" are in the texts too, and "fine" is in "undefined", the toolkit stack's parameters.
	var untagged []string
	for _, c := range e.f.CallsTo("DeleteObjectTagging") {
		untagged = append(untagged, c.Params.Get("Key"))
	}
	slices.Sort(untagged)
	if want := []string{".zip", "be.e.f", "beef.tar.gz", "caf.zip", "cafe", "cafe.json", "cafe.zip", "fine.zip"}; !slices.Equal(untagged, want) {
		t.Errorf("untagged = %q, want %q", untagged, want)
	}
	e.wantDebug(t, "1 isolated assets", "8 not isolated assets", "1 deletable assets", "0 taggable assets", "8 assets to untag")
}

// With no live stack, the empty prefix of a key starting with "." is in no text, so the object is isolated.
func TestS3EmptyPrefixIsolatedWithoutStacks(t *testing.T) {
	e := newEnv(t)
	e.cfn.EditStack("CDKToolkit", func(s *awsfake.FakeStack) { s.Status = "DELETE_FAILED" })
	for _, name := range []string{"Stack1", "Stack2"} {
		e.cfn.EditStack(name, func(s *awsfake.FakeStack) { s.Status = "REVIEW_IN_PROGRESS" })
	}
	e.bucket.add(&fakeObject{key: ".zip", modified: new(daysAgo(10))})
	if err := e.collect(t, Options{Action: ActionPrint, Type: TypeS3}); err != nil {
		t.Fatal(err)
	}
	e.wantDebug(t, "Parsing through 0 stacks", "1 isolated assets", "0 not isolated assets")
}

// Untagging deletes the tag set and puts back the other tags, an empty set included; tagging keeps them too, adding the isolated tag, where upstream's writes the isolated tag alone, dropping unused.zip's owner tag (M.3-D7).
func TestS3TagAndUntagKeepOtherTags(t *testing.T) {
	e := newEnv(t)
	e.stack("Assets", "CREATE_COMPLETE", "abcde", "inuse1", "inuse2")
	e.bucket.add(&fakeObject{key: "inuse1.zip", modified: new(daysAgo(10)), tags: []awsfake.S3Tag{{Key: "owner", Value: "me"}, {Key: s3IsolatedTag, Value: "5"}, {Key: "aws-cdk:isolated2", Value: "x"}}})
	e.bucket.add(&fakeObject{key: "inuse2.zip", modified: new(daysAgo(10)), tags: []awsfake.S3Tag{{Key: s3IsolatedTag, Value: "5"}}})
	e.bucket.add(&fakeObject{key: "unused.zip", modified: new(daysAgo(10)), tags: []awsfake.S3Tag{{Key: "owner", Value: "me"}}})
	if err := e.collect(t, Options{Action: ActionTag, Type: TypeS3, RollbackBufferDays: 1}); err != nil {
		t.Fatal(err)
	}
	ops := map[string][]string{}
	for _, c := range e.f.Calls() {
		if c.Op == "PutObjectTagging" || c.Op == "DeleteObjectTagging" {
			ops[c.Params.Get("Key")] = append(ops[c.Params.Get("Key")], c.Op)
		}
	}
	untag := []string{"DeleteObjectTagging", "PutObjectTagging"}
	if want := map[string][]string{"unused.zip": {"PutObjectTagging"}, "inuse1.zip": untag, "inuse2.zip": untag}; !maps.EqualFunc(ops, want, slices.Equal) {
		t.Errorf("tagging calls = %q, want %q", ops, want)
	}
	for key, want := range map[string][]awsfake.S3Tag{
		"inuse1.zip": {{Key: "owner", Value: "me"}, {Key: "aws-cdk:isolated2", Value: "x"}},
		"inuse2.zip": nil,
		"unused.zip": {{Key: "owner", Value: "me"}, {Key: s3IsolatedTag, Value: "946684800000"}},
	} {
		if got := e.bucket.tags(key); !slices.Equal(got, want) {
			t.Errorf("%s tags = %v, want %v", key, got, want)
		}
	}
}

// Tags are read, added and removed for 50 objects at once, and no more.
func TestS3TagCallsRunConcurrently(t *testing.T) {
	e := newEnv(t)
	for i := range 120 {
		tagged := []awsfake.S3Tag{{Key: s3IsolatedTag, Value: "5"}}
		e.bucket.add(&fakeObject{key: fmt.Sprintf("unused%d.zip", i), modified: new(daysAgo(10))})
		e.bucket.add(&fakeObject{key: fmt.Sprintf("inuse.%d.zip", i), modified: new(daysAgo(10)), tags: tagged})
	}
	e.stack("Assets", "CREATE_COMPLETE", "abcde", "inuse")
	var mu sync.Mutex
	inFlight, most := map[string]int{}, map[string]int{}
	track := func(op string, handle func(awsfake.Call) awsfake.Response) {
		e.f.Handle(op, func(c awsfake.Call) awsfake.Response {
			mu.Lock()
			inFlight[op]++
			most[op] = max(most[op], inFlight[op])
			mu.Unlock()
			// The bubble's clock moves only once every call that can start has.
			time.Sleep(time.Millisecond)
			mu.Lock()
			inFlight[op]--
			mu.Unlock()
			return handle(c)
		})
	}
	track("GetObjectTagging", e.bucket.getTagging)
	track("PutObjectTagging", e.bucket.putTagging)
	track("DeleteObjectTagging", e.bucket.deleteTagging)
	if err := e.collect(t, Options{Action: ActionTag, Type: TypeS3, RollbackBufferDays: 1}); err != nil {
		t.Fatal(err)
	}
	if want := map[string]int{"GetObjectTagging": 50, "PutObjectTagging": 50, "DeleteObjectTagging": 50}; !maps.Equal(most, want) {
		t.Errorf("most calls at once = %v, want %v", most, want)
	}
	if n := e.calls("PutObjectTagging"); n != 240 {
		t.Errorf("PutObjectTagging calls = %d, want one for each of the 240 objects", n)
	}
}

// Cancelling while an object is untagged still puts back its other tags, which its tag set was deleted with.
func TestS3UntagPutsTagsBackWhenCancelled(t *testing.T) {
	e := newEnv(t)
	e.stack("Assets", "CREATE_COMPLETE", "abcde", "inuse")
	e.bucket.add(&fakeObject{key: "inuse.zip", modified: new(daysAgo(10)), tags: []awsfake.S3Tag{{Key: "owner", Value: "me"}, {Key: s3IsolatedTag, Value: "5"}}})
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		e.f.Handle("DeleteObjectTagging", func(c awsfake.Call) awsfake.Response {
			cancel()
			return e.bucket.deleteTagging(c)
		})
		_ = Collect(ctx, iohelper.New(e.rec, iohost.ActionGC), envOf(), e.f.ConfigFor(region), Options{Action: ActionTag, Type: TypeS3, RollbackBufferDays: 1})
	})
	if got, want := e.bucket.tags("inuse.zip"), []awsfake.S3Tag{{Key: "owner", Value: "me"}}; !slices.Equal(got, want) {
		t.Errorf("tags = %v, want %v", got, want)
	}
}

// stallingClient is an HTTP client whose requests the function answers.
type stallingClient func(*http.Request) (*http.Response, error)

func (f stallingClient) Do(r *http.Request) (*http.Response, error) { return f(r) }

// A connection to S3 that stalls while an object is untagged holds a cancelled collection for [untagGrace] only.
func TestS3UntagStalledWhenCancelled(t *testing.T) {
	e := newEnv(t)
	e.stack("Assets", "CREATE_COMPLETE", "abcde", "inuse")
	e.bucket.add(&fakeObject{key: "inuse.zip", modified: new(daysAgo(10)), tags: []awsfake.S3Tag{{Key: s3IsolatedTag, Value: "5"}}})
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var cancelled time.Time
		cfg := e.f.ConfigFor(region)
		fake := cfg.HTTPClient
		cfg.HTTPClient = stallingClient(func(r *http.Request) (*http.Response, error) {
			if r.Method != http.MethodDelete {
				return fake.Do(r)
			}
			cancelled = time.Now()
			cancel()
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		err := Collect(ctx, iohelper.New(e.rec, iohost.ActionGC), envOf(), cfg, Options{Action: ActionTag, Type: TypeS3, RollbackBufferDays: 1})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Collect() = %v, want the cancellation", err)
		}
		if d := time.Since(cancelled); d != untagGrace {
			t.Errorf("Collect() returned %v after it was cancelled, want %v", d, untagGrace)
		}
	})
}

// The tag set keeps the object's other tags, in order, where upstream's is the isolated tag alone (M.3-D7), and a blank isolated tag is replaced, not repeated, since S3 refuses two tags with one key (M.3-D13).
func TestIsolatedTagSet(t *testing.T) {
	show := func(tags []types.Tag) []string {
		var out []string
		for _, t := range tags {
			out = append(out, aws.ToString(t.Key)+"="+aws.ToString(t.Value))
		}
		return out
	}
	for _, tc := range []struct {
		tags []types.Tag
		want []string
	}{
		{nil, []string{"aws-cdk:isolated=1234"}},
		{[]types.Tag{{Key: aws.String("owner"), Value: aws.String("me")}, {Key: aws.String("team"), Value: aws.String("x")}}, []string{"owner=me", "team=x", "aws-cdk:isolated=1234"}},
		{[]types.Tag{{Key: aws.String(s3IsolatedTag), Value: aws.String(" ")}, {Key: aws.String("owner"), Value: aws.String("me")}}, []string{"owner=me", "aws-cdk:isolated=1234"}},
	} {
		if got := show(isolatedTagSet(tc.tags, 1234)); !slices.Equal(got, tc.want) {
			t.Errorf("isolatedTagSet(%q) = %q, want %q", show(tc.tags), got, tc.want)
		}
	}
}

// An object that has S3's limit of 10 tags already can't take the isolated tag: S3 refuses the tag set, the pass fails with S3's error, and the object is left unmarked, so never deleted (M.3-D7).
func TestS3ObjectAtTagLimitIsNeverMarked(t *testing.T) {
	e := newEnv(t)
	var tags []awsfake.S3Tag
	for i := range 10 {
		tags = append(tags, awsfake.S3Tag{Key: fmt.Sprintf("k%d", i), Value: "v"})
	}
	e.bucket.add(&fakeObject{key: "full.zip", modified: new(daysAgo(10)), tags: tags})
	e.bucket.add(&fakeObject{key: "other.zip", modified: new(daysAgo(10))})
	if err := e.collect(t, Options{Action: ActionTag, Type: TypeS3, RollbackBufferDays: 1}); err != nil {
		t.Fatalf("collect: %v, want the pass to go on past the full object", err)
	}
	if n := len(e.f.CallsTo("PutObjectTagging")); n != 1 {
		t.Errorf("PutObjectTagging calls = %d, want 1, for other.zip alone", n)
	}
	if got := e.bucket.tags("full.zip"); !slices.Equal(got, tags) {
		t.Errorf("full.zip tags = %v, want them unchanged", got)
	}
	if got := e.bucket.tags("other.zip"); len(got) != 1 || got[0].Key != s3IsolatedTag {
		t.Errorf("other.zip tags = %v, want the isolated tag", got)
	}
	want := "Not tagging full.zip as isolated: it has 10 tags, S3's limit, so it won't be deleted"
	if !slices.ContainsFunc(e.rec.Messages(), func(m iohost.Message) bool { return m.Level == iohost.LevelWarn && m.Text == want }) {
		t.Errorf("no warning %q; messages: %v", want, e.rec.Messages())
	}
}

// An isolated object whose isolated tag is blank is tagged again with the pass's start, and isn't one to delete, where upstream reads white space as 1970, old enough to delete, and never tags again an object whose tag is empty (M.3-D13).
func TestS3BlankIsolatedTagIsTaggedAgain(t *testing.T) {
	e := newEnv(t)
	for key, value := range map[string]string{"empty": "", "space": " ", "lines": "\n\t　", "old": "1"} {
		e.bucket.add(&fakeObject{key: key, modified: new(daysAgo(10)), tags: []awsfake.S3Tag{{Key: "owner", Value: "me"}, {Key: s3IsolatedTag, Value: value}}})
	}
	// An object in use with a blank isolated tag is untagged still, as upstream untags any object with the tag's key.
	e.bucket.add(&fakeObject{key: "abcde.zip", modified: new(daysAgo(10)), tags: []awsfake.S3Tag{{Key: s3IsolatedTag, Value: " "}}})
	if err := e.collect(t, Options{Action: ActionTag, Type: TypeS3, RollbackBufferDays: 1}); err != nil {
		t.Fatal(err)
	}
	if calls := e.f.CallsTo("DeleteObjectTagging"); len(calls) != 1 || calls[0].Params.Get("Key") != "abcde.zip" {
		t.Errorf("DeleteObjectTagging calls = %+v, want one, for abcde.zip", calls)
	}
	var tagged []string
	for _, c := range e.f.CallsTo("PutObjectTagging") {
		tagged = append(tagged, c.Params.Get("Key"))
	}
	// The last call puts back abcde.zip's other tags, none.
	slices.Sort(tagged[:len(tagged)-1])
	if want := []string{"empty", "lines", "space", "abcde.zip"}; !slices.Equal(tagged, want) {
		t.Errorf("PutObjectTagging keys = %q, want %q", tagged, want)
	}
	want := []awsfake.S3Tag{{Key: "owner", Value: "me"}, {Key: s3IsolatedTag, Value: "946684800000"}}
	for _, key := range []string{"empty", "lines", "space"} {
		if got := e.bucket.tags(key); !slices.Equal(got, want) {
			t.Errorf("%s tags = %v, want %v", key, got, want)
		}
	}
	if got := e.bucket.tags("abcde.zip"); len(got) != 0 {
		t.Errorf("abcde.zip tags = %v, want none", got)
	}
	e.wantDebug(t, "4 isolated assets", "1 not isolated assets", "1 deletable assets", "3 taggable assets", "1 assets to untag", "Tagged 3 assets")
}

// Every object a pass tags gets the pass's start as its value, however long the pass takes.
func TestS3TagValueIsThePassStart(t *testing.T) {
	e := newEnv(t)
	for _, key := range []string{"qqq1", "qqq2"} {
		e.bucket.add(&fakeObject{key: key, modified: new(daysAgo(10))})
	}
	e.f.Handle("PutObjectTagging", func(c awsfake.Call) awsfake.Response {
		time.Sleep(time.Hour)
		return e.bucket.putTagging(c)
	})
	if err := e.collect(t, Options{Action: ActionTag, Type: TypeS3, RollbackBufferDays: 1}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"qqq1", "qqq2"} {
		if got := e.bucket.tags(key); len(got) != 1 || got[0].Value != "946684800000" {
			t.Errorf("%s tags = %v, want the pass's start", key, got)
		}
	}
}

// A response with no tag set leaves an object's tags unread, which fails the batch before anything is tagged, as upstream's getTag and hasTag throw.
func TestS3TagsNotLoaded(t *testing.T) {
	for _, tc := range []struct {
		name, key, want string
	}{
		{"isolated", "unused", "Cannot call getTag before allTags"},
		{"in use", "abcde", "Cannot call hasTag before allTags"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.bucket.add(&fakeObject{key: "other", modified: new(daysAgo(10))})
			e.bucket.add(&fakeObject{key: tc.key, modified: new(daysAgo(10)), noTagSet: true})
			err := e.collect(t, Options{Action: ActionTag, Type: TypeS3, RollbackBufferDays: 1})
			if got, want := toolkitCodes(err), []string{"GarbageCollectionFailed", "S3GarbageCollectionFailed", "TagsNotLoaded"}; !slices.Equal(got, want) || err.Error() != tc.want {
				t.Errorf("error = %v, codes %q, want %s with codes %q", err, got, tc.want, want)
			}
			if got := e.calls("PutObjectTagging"); got != 0 {
				t.Errorf("PutObjectTagging calls = %d, want 0", got)
			}
		})
	}
}

func TestObjectAssetIsolatedTagBefore(t *testing.T) {
	limit, valid := cutoff(epochMillis, 1) // 946598400000
	for _, tc := range []struct {
		value string
		want  bool
	}{
		{"946598399999", true},
		{"946598400000", false},
		{"946598400001", false},
		{"946598399999.9", true}, // truncated to 946598399999
		{"946598400000.9", false},
		{"0", true},
		{"-8.64e15", true},
		{"-8640000000000001", false}, // beyond a Date's range
		{"8.64e15", false},
		{"-Infinity", false},
		{"", false},
		{" ", false},     // Number(" ") is 0, which upstream reads as 1970 (M.3-D13)
		{"　\r\n", false}, // as above
		{" 0 ", true},
		{"abc", false},
		{"2000-01-01T00:00:00.000Z", false},
		{"0x10", true},
		{" 1e3\n", true},
		{"1_000", false},
	} {
		o := &objectAsset{tags: []types.Tag{{Key: aws.String("other"), Value: aws.String("1")}, {Key: aws.String(s3IsolatedTag), Value: aws.String(tc.value)}}, tagsRead: true}
		if got := o.isolatedTagBefore(limit, valid); got != tc.want {
			t.Errorf("isolatedTagBefore with value %q = %v, want %v", tc.value, got, tc.want)
		}
	}
	untagged := &objectAsset{tags: []types.Tag{{Key: aws.String("aws-cdk:isolatedX"), Value: aws.String("1")}, {Key: nil, Value: aws.String("1")}}, tagsRead: true}
	if untagged.hasIsolatedTag() || untagged.isolatedTagBefore(limit, valid) {
		t.Error("an object without the tag's exact key counts as tagged")
	}
	noValue := &objectAsset{tags: []types.Tag{{Key: aws.String(s3IsolatedTag)}}}
	if noValue.isolatedTagBefore(limit, valid) {
		t.Error("a tag with no value is before the cutoff")
	}
	if _, ok := noValue.isolatedSince(); ok || !noValue.hasIsolatedTag() {
		t.Error("a tag with no value counts as isolated since a time, or as no tag to untag")
	}
	if (&objectAsset{tags: []types.Tag{{Key: aws.String(s3IsolatedTag), Value: aws.String("1")}}}).isolatedTagBefore(0, false) {
		t.Error("a tag is before an invalid cutoff")
	}
	// A Date truncates toward zero, so -0.5 is the epoch itself.
	zero, valid := cutoff(epochMillis, 10957)
	for value, want := range map[string]bool{"-0.5": false, "-1": true, "0": false} {
		o := &objectAsset{tags: []types.Tag{{Key: aws.String(s3IsolatedTag), Value: aws.String(value)}}}
		if got := o.isolatedTagBefore(zero, valid); got != want {
			t.Errorf("isolatedTagBefore(%q) of the epoch = %v, want %v", value, got, want)
		}
	}
}

func TestObjectAssetFileName(t *testing.T) {
	for key, want := range map[string]string{"abc.zip": "abc", "abc": "abc", "a.b.c": "a", ".zip": "", "": "", "dir/abc.zip": "dir/abc"} {
		if got := (&objectAsset{key: key}).fileName(); got != want {
			t.Errorf("fileName(%q) = %q, want %q", key, got, want)
		}
	}
}
