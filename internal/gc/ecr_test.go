package gc

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The ECR tests of upstream's garbage-collection.test.ts that delete nothing, against the repository model, then tests of the safety rules at their boundaries.
// Upstream's "rollbackBufferDays > 0 -- assets to be tagged" and its permission error use the full action and check that nothing is deleted; they run here with the tag action, so the first is one test with "action = tag -- does not delete" and "tags are unique" (M.3-D12).

// putImageTags returns the digest and tag of each PutImage call, in order.
func (e *testEnv) putImageTags(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, c := range e.f.CallsTo("PutImage") {
		req := e.repo.request(c)
		out = append(out, req.ImageDigest+" "+req.ImageTag)
	}
	return out
}

func TestECRTagsIsolatedImages(t *testing.T) {
	e := newEnv(t)
	e.defaultImages()
	if err := e.collect(t, Options{Action: ActionTag, Type: TypeECR, RollbackBufferDays: 3}); err != nil {
		t.Fatal(err)
	}
	if got := e.calls("ListStacks"); got != 1 {
		t.Errorf("ListStacks calls = %d, want 1", got)
	}
	if want := []string{"digest3 0-aws-cdk.isolated-946684800000", "digest2 1-aws-cdk.isolated-946684800000"}; !slices.Equal(e.putImageTags(t), want) {
		t.Errorf("PutImage calls = %q, want %q", e.putImageTags(t), want)
	}
	if got := e.calls("BatchDeleteImage"); got != 0 {
		t.Errorf("BatchDeleteImage calls = %d, want 0", got)
	}
	if got := e.repo.tags("digest1"); !slices.Equal(got, []string{"abcde"}) {
		t.Errorf("digest1 tags = %q, want it untouched", got)
	}
	e.wantDebug(t, "false true", "Found bootstrap repo REPO_NAME with 3 images", "Parsing through 3 images in batches", "2 isolated images", "1 not isolated images", "3 images total", "Filtering out images that are not old enough to delete", "0 deletable assets", "2 taggable assets", "0 assets to untag", "Tagged 2 assets")
	if got, want := e.texts(iohost.LevelInfo), []string{"[100.00%] 3 files scanned: 2 assets (286.10 MiB) tagged, 0 assets (0.00 MiB) deleted."}; !slices.Equal(got, want) {
		t.Errorf("info messages = %q, want %q", got, want)
	}
}

// Each image gets the time it is tagged, so images tagged later in a pass get later times.
func TestECRTagTimeIsWhenTagged(t *testing.T) {
	e := newEnv(t)
	e.defaultImages()
	e.repo.putImage = func(string) *awsfake.Response {
		time.Sleep(time.Second)
		return nil
	}
	if err := e.collect(t, Options{Action: ActionTag, Type: TypeECR, RollbackBufferDays: 3}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"digest3 0-aws-cdk.isolated-946684800000", "digest2 1-aws-cdk.isolated-946684801000"}; !slices.Equal(e.putImageTags(t), want) {
		t.Errorf("PutImage calls = %q, want %q", e.putImageTags(t), want)
	}
}

func TestECRTaggingFailsOnAccessDenied(t *testing.T) {
	e := newEnv(t)
	e.defaultImages()
	e.repo.putImage = func(string) *awsfake.Response {
		r := ecrError("AccessDeniedException", "User is not authorized to perform: ecr:PutImage")
		return &r
	}
	err := e.collect(t, Options{Action: ActionTag, Type: TypeECR, RollbackBufferDays: 3})
	if err == nil || !strings.Contains(err.Error(), "ecr:PutImage") {
		t.Fatalf("error = %v, want the permission error", err)
	}
	// M.3-D5: mirrors upstream pending review: the error is stringified twice, and its cause lost.
	if want := "EcrGarbageCollectionFailed: AccessDeniedException: User is not authorized to perform: ecr:PutImage"; err.Error() != want || !errors.Is(err, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "GarbageCollectionFailed"}) {
		t.Errorf("error = %#v, want GarbageCollectionFailed: %s", err, want)
	}
	if _, ok := errors.AsType[smithy.APIError](err); ok {
		t.Error("the error keeps its cause")
	}
	if got := e.calls("PutImage"); got != 1 {
		t.Errorf("PutImage calls = %d, want 1", got)
	}
	// The pass's progress is still reported once more.
	if got := e.texts(iohost.LevelInfo); len(got) != 1 {
		t.Errorf("info messages = %q, want one", got)
	}
}

// Upstream's isAccessDeniedError names two codes; any other error leaves the image untagged, with a debug message, and the pass carries on, counting it as tagged.
func TestECRTaggingCarriesOnAfterOtherErrors(t *testing.T) {
	for _, code := range []string{"AccessDenied", "AccessDeniedException", "ImageTagAlreadyExistsException", "ThrottlingException"} {
		t.Run(code, func(t *testing.T) {
			e := newEnv(t)
			e.defaultImages()
			e.repo.putImage = func(tag string) *awsfake.Response {
				if strings.HasPrefix(tag, "0-") {
					r := ecrError(code, "nope")
					return &r
				}
				return nil
			}
			err := e.collect(t, Options{Action: ActionTag, Type: TypeECR, RollbackBufferDays: 3})
			if strings.HasPrefix(code, "AccessDenied") {
				if err == nil || err.Error() != "EcrGarbageCollectionFailed: "+code+": nope" {
					t.Errorf("error = %v, want the access-denied error", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := e.calls("PutImage"); got != 2 {
				t.Errorf("PutImage calls = %d, want 2", got)
			}
			e.wantDebug(t, `Warning: unable to tag image ["klmno"] with 0-aws-cdk.isolated-946684800000 due to the following error: `+code+": nope", "Tagged 2 assets")
		})
	}
}

func TestECRPrintTagsNothing(t *testing.T) {
	e := newEnv(t)
	e.defaultImages()
	// An image in use with an isolated tag isn't untagged either.
	e.repo.add(&fakeImage{digest: "inuse", tags: []string{"cdk-bootstrap", "0-aws-cdk.isolated-1"}, pushed: secondsAgo(10)})
	if err := e.collect(t, Options{Action: ActionPrint, Type: TypeECR, RollbackBufferDays: 3}); err != nil {
		t.Fatal(err)
	}
	if got := e.calls("PutImage") + e.calls("BatchDeleteImage"); got != 0 {
		t.Errorf("tagging calls = %d, want 0", got)
	}
	e.wantDebug(t, "2 isolated images", "2 not isolated images", "1 assets to untag")
	if got, want := e.texts(iohost.LevelInfo), []string{"[80.00%] 4 files scanned: 2 assets (286.10 MiB) eligible for deletion."}; !slices.Equal(got, want) {
		t.Errorf("info messages = %q, want %q", got, want)
	}
}

// With no rollback buffer, or a negative one, no image is tagged or untagged (M.3-D4, mirrored pending review, for the negative one).
func TestECRNoRollbackBufferTouchesNoTags(t *testing.T) {
	for _, days := range []float64{0, -1} {
		e := newEnv(t)
		e.defaultImages()
		e.repo.add(&fakeImage{digest: "inuse", tags: []string{"cdk-bootstrap", "0-aws-cdk.isolated-1"}, pushed: secondsAgo(10)})
		if err := e.collect(t, Options{Action: ActionTag, Type: TypeECR, RollbackBufferDays: days}); err != nil {
			t.Fatal(err)
		}
		if got := e.calls("PutImage") + e.calls("BatchDeleteImage"); got != 0 {
			t.Errorf("%v days: tagging calls = %d, want 0", days, got)
		}
		e.wantDebug(t, "2 isolated images", "2 deletable assets", "0 taggable assets", "0 assets to untag")
	}
}

// An image described without tags is isolated, and its failed tagging is reported with its tags as [].
func TestECRImageWithoutDescribedTags(t *testing.T) {
	e := newEnv(t)
	e.f.On("ListImages", `{"imageIds":[{"imageDigest":"d1","imageTag":"qqq1"}]}`)
	e.f.On("DescribeImages", `{"imageDetails":[{"imageDigest":"d1","imagePushedAt":1}]}`)
	e.f.On("BatchGetImage", `{"images":[{"imageId":{"imageDigest":"d1"},"imageManifest":"m"}]}`)
	e.repo.putImage = func(string) *awsfake.Response {
		r := ecrError("ImageTagAlreadyExistsException", "taken")
		return &r
	}
	if err := e.collect(t, Options{Action: ActionTag, Type: TypeECR, RollbackBufferDays: 1}); err != nil {
		t.Fatal(err)
	}
	e.wantDebug(t, "1 isolated images", `Warning: unable to tag image [] with 0-aws-cdk.isolated-946684800000 due to the following error: ImageTagAlreadyExistsException: taken`)
}

// An image in use that has an isolated tag is untagged by its first isolated tag alone; an isolated image with one isn't tagged again, and is one part 2 may delete if its tag is old enough.
func TestECRUntagsImagesInUse(t *testing.T) {
	e := newEnv(t)
	e.repo.add(&fakeImage{digest: "inuse", tags: []string{"abcde", "0-aws-cdk.isolated-5", "1-aws-cdk.isolated-6"}, pushed: secondsAgo(10)})
	e.repo.add(&fakeImage{digest: "old", tags: []string{"qqq1", "3-aws-cdk.isolated-946598399999"}, pushed: secondsAgo(10)})
	e.repo.add(&fakeImage{digest: "recent", tags: []string{"qqq2", "3-aws-cdk.isolated-946598400000"}, pushed: secondsAgo(10)})
	if err := e.collect(t, Options{Action: ActionTag, Type: TypeECR, RollbackBufferDays: 1}); err != nil {
		t.Fatal(err)
	}
	calls := e.f.CallsTo("BatchDeleteImage")
	if len(calls) != 1 || !strings.Contains(calls[0].Body, `"imageIds":[{"imageTag":"0-aws-cdk.isolated-5"}]`) {
		t.Errorf("BatchDeleteImage calls = %+v, want one for the first isolated tag", calls)
	}
	if got := e.repo.tags("inuse"); !slices.Equal(got, []string{"abcde", "1-aws-cdk.isolated-6"}) {
		t.Errorf("inuse tags = %q", got)
	}
	if got := e.calls("PutImage"); got != 0 {
		t.Errorf("PutImage calls = %d, want 0", got)
	}
	e.wantDebug(t, "2 isolated images", "1 not isolated images", "1 deletable assets", "0 taggable assets", "1 assets to untag", "Untagged 1 assets")
}

func TestImageAssetIsolatedTagBefore(t *testing.T) {
	limit, valid := cutoff(epochMillis, 1) // 946598400000
	for _, tc := range []struct {
		tags []string
		want bool
	}{
		{[]string{"0-aws-cdk.isolated-946598399999"}, true},
		{[]string{"0-aws-cdk.isolated-946598400000"}, false},
		{[]string{"x", "12-aws-cdk.isolated-946598399999"}, true},
		{[]string{"0-aws-cdk.isolated-946598399999-extra"}, true},
		{[]string{"0-aws-cdk.isolated-"}, false},
		{[]string{"aws-cdk.isolated-946598399999"}, false}, // its fourth field is missing
		{[]string{"a-b-aws-cdk.isolated-1"}, false},        // its fourth field is "cdk.isolated"
		{[]string{"0-aws-cdk.isolated-abc"}, false},
		{[]string{"0-aws-cdk.isolated-0x1"}, true},
		{[]string{"0-aws-cdk.isolated-9e15"}, false},                                 // beyond a Date's range
		{[]string{"0-aws-cdk.isolated-946598400000", "1-aws-cdk.isolated-1"}, false}, // only the first isolated tag counts
		{[]string{"qqq"}, false},
		{nil, false},
	} {
		img := &imageAsset{tags: tc.tags}
		if got := img.isolatedTagBefore(limit, valid); got != tc.want {
			t.Errorf("isolatedTagBefore(%q) = %v, want %v", tc.tags, got, tc.want)
		}
	}
	if (&imageAsset{tags: []string{"0-aws-cdk.isolated-1"}}).isolatedTagBefore(0, false) {
		t.Error("a tag is before an invalid cutoff")
	}
	for tags, want := range map[string]bool{"0-aws-cdk.isolated-1": true, "fooaws-cdk.isolatedbar": true, "aws-cdk:isolated": false, "aws-cdk-isolated": false} {
		if got := (&imageAsset{tags: []string{"a", tags}}).hasIsolatedTag(); got != want {
			t.Errorf("hasIsolatedTag(%q) = %v, want %v", tags, got, want)
		}
	}
}

// Images are in use when any of their tags is in a live stack's text; untagged images are never listed, so never touched, and a page of them alone describes no image.
func TestECRUntaggedImagesNeverTouched(t *testing.T) {
	e := newEnv(t)
	e.repo.pageSize = 2
	e.repo.add(&fakeImage{digest: "untagged1", pushed: secondsAgo(10)})
	e.repo.add(&fakeImage{digest: "untagged2", pushed: secondsAgo(10)})
	e.repo.add(&fakeImage{digest: "multi", tags: []string{"qqq", "cdk-bootstrap"}, pushed: secondsAgo(10)})
	e.repo.add(&fakeImage{digest: "lonely", tags: []string{"qqq2"}, pushed: secondsAgo(10)})
	if err := e.collect(t, Options{Action: ActionTag, Type: TypeECR, RollbackBufferDays: 1}); err != nil {
		t.Fatal(err)
	}
	describes := e.f.CallsTo("DescribeImages")
	if len(describes) != 3 || !strings.Contains(describes[0].Body, `"imageIds":[]`) || !strings.Contains(describes[1].Body, `"imageIds":[{"imageDigest":"multi"}]`) || !strings.Contains(describes[2].Body, `"imageIds":[{"imageDigest":"lonely"}]`) {
		t.Errorf("DescribeImages calls = %+v", describes)
	}
	if want := []string{"lonely 0-aws-cdk.isolated-946684800000"}; !slices.Equal(e.putImageTags(t), want) {
		t.Errorf("PutImage calls = %q, want %q", e.putImageTags(t), want)
	}
	e.wantDebug(t, "Found bootstrap repo REPO_NAME with 5 images", "1 isolated images", "1 not isolated images", "2 images total")
}

// The created buffer's cutoff is strict, as for objects; ECR gives push times in seconds, so these are whole or half seconds.
func TestECRCreatedBufferCutoff(t *testing.T) {
	for _, tc := range []struct {
		name   string
		days   float64
		pushed *float64
		want   bool
	}{
		{"half a second before the cutoff", 1, new(float64(daysAgo(1).Unix()) - 0.5), true},
		{"at the cutoff", 1, new(float64(daysAgo(1).Unix())), false},
		{"half a second after the cutoff", 1, new(float64(daysAgo(1).Unix()) + 0.5), false},
		{"no time", 0, nil, false},
		{"no time, negative buffer", -1, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.repo.add(&fakeImage{digest: "d", tags: []string{"qqq"}, pushed: tc.pushed})
			if err := e.collect(t, Options{Action: ActionPrint, Type: TypeECR, CreatedBufferDays: tc.days}); err != nil {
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

// A batch takes pages until it holds at least 1,000 images.
func TestECRBatchesFillAcrossPages(t *testing.T) {
	e := newEnv(t)
	for i := range 1150 {
		e.repo.add(&fakeImage{digest: fmt.Sprintf("d%d", i), tags: []string{fmt.Sprintf("qqq%d", i)}, pushed: secondsAgo(10)})
	}
	if err := e.collect(t, Options{Action: ActionPrint, Type: TypeECR}); err != nil {
		t.Fatal(err)
	}
	e.wantDebug(t, "1000 images total", "150 images total")
	if got := e.calls("ListImages"); got != 24 {
		t.Errorf("ListImages calls = %d, want 12 to count and 12 to read", got)
	}
	if got := e.calls("DescribeImages"); got != 12 {
		t.Errorf("DescribeImages calls = %d, want 12", got)
	}
}

// An image described without a digest is left out, a page with nothing old enough makes no batch, and an empty next token ends the listing, as JavaScript's falsy "" does.
func TestECRListingEdges(t *testing.T) {
	e := newEnv(t)
	e.f.On("ListImages", `{"imageIds":[{"imageDigest":"d1","imageTag":"qqq1"},{"imageDigest":"d2","imageTag":"qqq2"}],"nextToken":""}`)
	e.f.On("DescribeImages", `{"imageDetails":[{"imageTags":["qqq1"],"imagePushedAt":1}, {"imageDigest":"d2","imageTags":["qqq2"]}]}`)
	e.f.On("BatchGetImage", `{"images":[]}`)
	if err := e.collect(t, Options{Action: ActionPrint, Type: TypeECR}); err != nil {
		t.Fatal(err)
	}
	if got := e.calls("ListImages"); got != 2 {
		t.Errorf("ListImages calls = %d, want 2", got)
	}
	for _, d := range e.texts(iohost.LevelDebug) {
		if strings.HasSuffix(d, "images total") {
			t.Errorf("debug message %q, want no batch", d)
		}
	}
}

// A repository with no images is listed once to count and once to read.
func TestECREmptyRepository(t *testing.T) {
	e := newEnv(t)
	if err := e.collect(t, Options{Action: ActionTag, Type: TypeECR, RollbackBufferDays: 1}); err != nil {
		t.Fatal(err)
	}
	if got := e.calls("ListImages"); got != 2 {
		t.Errorf("ListImages calls = %d, want 2", got)
	}
	if got := e.calls("DescribeImages"); got != 0 {
		t.Errorf("DescribeImages calls = %d, want 0", got)
	}
	if got := e.texts(iohost.LevelInfo); len(got) != 1 || got[0] != "[100.00%] 0 files scanned: 0 assets (0.00 MiB) tagged, 0 assets (0.00 MiB) deleted." {
		t.Errorf("info messages = %q", got)
	}
}

// Upstream's loop doesn't advance its token past a page with no image IDs, so it asks for the same page again until the context ends; mirrored, and a defect to raise.
func TestECREmptyPageWithTokenRepeats(t *testing.T) {
	e := newEnv(t)
	e.repo.add(&fakeImage{digest: "d", tags: []string{"qqq"}, pushed: secondsAgo(10)})
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var mu sync.Mutex
		calls := 0
		e.f.Handle("ListImages", func(c awsfake.Call) awsfake.Response {
			mu.Lock()
			defer mu.Unlock()
			calls++
			switch {
			case calls == 1 || calls == 3: // the first page, to count and to read
				return jsonResponse(map[string]any{"imageIds": []imageID{{"d", "qqq"}}, "nextToken": "t"})
			case calls == 50:
				cancel()
			}
			return jsonResponse(map[string]any{"imageIds": []imageID{}})
		})
		err := Collect(ctx, iohelper.New(e.rec, iohost.ActionGC), cloudassembly.MakeEnvironment(account, region), e.f.ConfigFor(region), Options{Action: ActionPrint, Type: TypeECR})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want the context's", err)
		}
		if calls != 50 {
			t.Errorf("ListImages calls = %d, want 50, until the context ended", calls)
		}
		for _, c := range e.f.CallsTo("ListImages")[3:] {
			if req := e.repo.request(c); req.NextToken != "t" {
				t.Errorf("ListImages call with token %q, want t", req.NextToken)
			}
		}
	})
}
