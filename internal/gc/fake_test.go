// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package gc

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The tests run collections against awsfake: CloudFormation's model, with the toolkit stack and the stacks that use assets, and models of the bootstrap bucket and repository below, served through the fake's handlers.
// Every collection runs in a testing/synctest bubble, so it starts at the bubble's epoch, and time moves only when the test or a handler sleeps.

const (
	account    = "123456789012"
	region     = "us-east-1"
	bucketName = "BUCKET_NAME"
	repoName   = "REPO_NAME"
)

// epoch is when a synctest bubble starts, and so when every collection in these tests starts.
var epoch = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// epochMillis is epoch in milliseconds.
const epochMillis = 946684800000

// dayDuration is a day, as a [time.Duration].
const dayDuration = 24 * time.Hour

func daysAgo(d float64) time.Time {
	return epoch.Add(-time.Duration(d * float64(dayDuration)))
}

type testEnv struct {
	f      *awsfake.Server
	cfn    *awsfake.CloudFormation
	bucket *fakeBucket
	repo   *fakeRepo
	rec    *toolkittest.Recorder
}

// newEnv returns a fake with the toolkit stack, CDKToolkit, with no Qualifier parameter, the two stacks of upstream's tests, whose templates name "abcde", an empty bucket and an empty repository.
func newEnv(t *testing.T) *testEnv {
	t.Helper()
	f := awsfake.New(t)
	e := &testEnv{f: f, cfn: awsfake.NewCloudFormation(f, awsfake.CloudFormationOptions{}), bucket: newBucket(t, f), repo: newRepo(t, f), rec: &toolkittest.Recorder{}}
	e.toolkitStack("")
	e.stack("Stack1", "CREATE_COMPLETE", "abcde")
	e.stack("Stack2", "UPDATE_COMPLETE", "abcde")
	return e
}

// toolkitStack sets up the toolkit stack, with a Qualifier parameter when qualifier isn't empty.
func (e *testEnv) toolkitStack(qualifier string) {
	s := awsfake.StackSetup{
		Name: "CDKToolkit",
		Outputs: []types.Output{
			{OutputKey: aws.String("BucketName"), OutputValue: aws.String(bucketName)},
			{OutputKey: aws.String("ImageRepositoryName"), OutputValue: aws.String(repoName)},
			{OutputKey: aws.String("BootstrapVersion"), OutputValue: aws.String("999")},
		},
	}
	if qualifier != "" {
		s.TemplateBody = `{"Parameters":{"Qualifier":{"Type":"String"}}}`
		s.Parameters = []types.Parameter{{ParameterKey: aws.String("Qualifier"), ParameterValue: aws.String(qualifier)}}
	}
	e.cfn.CreateStackSync(s)
}

// stack sets up a stack in status, bootstrapped with qualifier, whose template names each of names, and returns its ID.
func (e *testEnv) stack(name, status, qualifier string, names ...string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = strconv.Quote(n)
	}
	body := fmt.Sprintf(`{"Parameters":{"BootstrapVersion":{"Type":"AWS::SSM::Parameter::Value<String>","Default":"/cdk-bootstrap/%s/version"}},"Resources":{"R":{"Type":"AWS::Test::Thing","Properties":{"Names":[%s]}}}}`, qualifier, strings.Join(quoted, ","))
	return e.cfn.CreateStackSync(awsfake.StackSetup{Name: name, Status: status, TemplateBody: body})
}

// collect runs Collect in a synctest bubble.
func (e *testEnv) collect(t *testing.T, opts Options) error {
	t.Helper()
	var err error
	synctest.Test(t, func(t *testing.T) {
		err = Collect(t.Context(), iohelper.New(e.rec, iohost.ActionGC), envOf(), e.f.ConfigFor(region), opts)
	})
	return err
}

// envOf returns the environment the tests collect in.
func envOf() cloudassembly.Environment {
	return cloudassembly.MakeEnvironment(account, region)
}

// texts returns the texts of the generic messages at level, in order.
func (e *testEnv) texts(level iohost.Level) []string {
	var out []string
	for _, m := range e.rec.Messages() {
		if m.Level == level && m.Code == "" {
			out = append(out, m.Text)
		}
	}
	return out
}

// wantDebug checks that the debug messages include each of want, in order.
func (e *testEnv) wantDebug(t *testing.T, want ...string) {
	t.Helper()
	got := e.texts(iohost.LevelDebug)
	i := 0
	for _, g := range got {
		if i < len(want) && g == want[i] {
			i++
		}
	}
	if i < len(want) {
		t.Errorf("debug messages = %q\nwant, in order, %q", got, want)
	}
}

// calls returns the number of calls to op.
func (e *testEnv) calls(op string) int {
	return len(e.f.CallsTo(op))
}

// defaultObjects adds upstream's three objects: asset1, 2 days old; asset2, 10 days old and tagged isolated with a date that isn't a number; and asset3, 100 days old.
func (e *testEnv) defaultObjects() {
	e.bucket.add(&fakeObject{key: "asset1", modified: new(daysAgo(2))})
	e.bucket.add(&fakeObject{key: "asset2", modified: new(daysAgo(10)), tags: []awsfake.S3Tag{{Key: s3IsolatedTag, Value: "2000-01-01T00:00:00.000Z"}}})
	e.bucket.add(&fakeObject{key: "asset3", modified: new(daysAgo(100))})
}

// defaultImages adds upstream's three images: digest3 (klmno), 2 days old; digest2 (fghij), 10 days old; and digest1 (abcde, which the stacks name), 100 days old.
func (e *testEnv) defaultImages() {
	e.repo.add(&fakeImage{digest: "digest3", tags: []string{"klmno"}, pushed: secondsAgo(2), size: new(int64(100)), manifest: "manifest3"})
	e.repo.add(&fakeImage{digest: "digest2", tags: []string{"fghij"}, pushed: secondsAgo(10), size: new(int64(300_000_000)), manifest: "manifest2"})
	e.repo.add(&fakeImage{digest: "digest1", tags: []string{"abcde"}, pushed: secondsAgo(100), size: new(int64(1_000_000_000)), manifest: "manifest1"})
}

// secondsAgo returns the time d days before epoch, in seconds since 1970, as ECR gives a push time.
func secondsAgo(d float64) *float64 {
	return new(float64(daysAgo(d).UnixMilli()) / 1000)
}

// fakeObject is an object in a [fakeBucket].
type fakeObject struct {
	key      string
	size     *int64
	modified *time.Time
	tags     []awsfake.S3Tag

	// noTagSet makes GetObjectTagging answer with no TagSet element.
	noTagSet bool
}

// fakeBucket is the bootstrap bucket: its objects, listed a page at a time, and their tags.
type fakeBucket struct {
	t        *testing.T
	mu       sync.Mutex
	objects  []*fakeObject
	pageSize int
}

func newBucket(t *testing.T, f *awsfake.Server) *fakeBucket {
	b := &fakeBucket{t: t, pageSize: 1000}
	f.Handle("ListObjectsV2", b.list)
	f.Handle("GetObjectTagging", b.getTagging)
	f.Handle("PutObjectTagging", b.putTagging)
	f.Handle("DeleteObjectTagging", b.deleteTagging)
	return b
}

func (b *fakeBucket) add(o *fakeObject) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.objects = append(b.objects, o)
}

// tags returns an object's tags.
func (b *fakeBucket) tags(key string) []awsfake.S3Tag {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.object(key).tags)
}

func (b *fakeBucket) object(key string) *fakeObject {
	for _, o := range b.objects {
		if o.key == key {
			return o
		}
	}
	return nil
}

func (b *fakeBucket) checkBucket(c awsfake.Call) {
	if got := c.Params.Get("Bucket"); got != bucketName {
		b.t.Errorf("%s on bucket %q, want %q", c.Op, got, bucketName)
	}
}

func (b *fakeBucket) list(c awsfake.Call) awsfake.Response {
	b.checkBucket(c)
	b.mu.Lock()
	defer b.mu.Unlock()
	from := 0
	if tok := c.Params.Get("continuation-token"); tok != "" {
		from, _ = strconv.Atoi(tok)
	}
	to := min(from+b.pageSize, len(b.objects))
	next := ""
	if to < len(b.objects) {
		next = strconv.Itoa(to)
	}
	var page []awsfake.S3Object
	for _, o := range b.objects[from:to] {
		page = append(page, awsfake.S3Object{Key: o.key, Size: o.size, LastModified: o.modified})
	}
	return awsfake.Response{Status: http.StatusOK, Body: awsfake.ListObjectsV2Page(next, page...)}
}

func noSuchKey() awsfake.Response {
	return awsfake.Response{Status: http.StatusNotFound, Body: awsfake.S3Error("NoSuchKey", "The specified key does not exist.")}
}

func (b *fakeBucket) getTagging(c awsfake.Call) awsfake.Response {
	b.checkBucket(c)
	b.mu.Lock()
	defer b.mu.Unlock()
	o := b.object(c.Params.Get("Key"))
	switch {
	case o == nil:
		return noSuchKey()
	case o.noTagSet:
		return awsfake.Response{Status: http.StatusOK, Body: "<Tagging></Tagging>"}
	}
	return awsfake.Response{Status: http.StatusOK, Body: awsfake.GetObjectTaggingResponse(o.tags...)}
}

func (b *fakeBucket) putTagging(c awsfake.Call) awsfake.Response {
	b.checkBucket(c)
	tags, err := awsfake.S3TagSet(c.Body)
	if err != nil || !strings.Contains(c.Body, "<TagSet") {
		b.t.Errorf("PutObjectTagging body %q: %v, want a tag set", c.Body, err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	o := b.object(c.Params.Get("Key"))
	if o == nil {
		return noSuchKey()
	}
	// S3 refuses more than 10 tags, and two with the same key.
	if len(tags) > 10 {
		return awsfake.Response{Status: http.StatusBadRequest, Body: awsfake.S3Error("BadRequest", "Object tags cannot be greater than 10")}
	}
	for i, t := range tags {
		if slices.ContainsFunc(tags[:i], func(u awsfake.S3Tag) bool { return u.Key == t.Key }) {
			return awsfake.Response{Status: http.StatusBadRequest, Body: awsfake.S3Error("InvalidTag", "Cannot provide multiple Tags with the same key")}
		}
	}
	o.tags = tags
	return awsfake.Response{Status: http.StatusOK}
}

func (b *fakeBucket) deleteTagging(c awsfake.Call) awsfake.Response {
	b.checkBucket(c)
	b.mu.Lock()
	defer b.mu.Unlock()
	o := b.object(c.Params.Get("Key"))
	if o == nil {
		return noSuchKey()
	}
	o.tags = nil
	return awsfake.Response{Status: http.StatusNoContent}
}

// fakeImage is an image in a [fakeRepo].
type fakeImage struct {
	digest   string
	tags     []string
	pushed   *float64 // seconds since 1970, as ECR gives it
	size     *int64
	manifest string
}

// fakeRepo is the bootstrap repository: its images, listed a page of image IDs at a time, described, read and tagged by digest, and untagged by tag.
// It never deletes an image, and fails the test when asked to delete one by its digest.
type fakeRepo struct {
	t        *testing.T
	mu       sync.Mutex
	images   []*fakeImage
	pageSize int

	// putImage, when set, answers PutImage instead of the model.
	putImage func(tag string) *awsfake.Response
}

func newRepo(t *testing.T, f *awsfake.Server) *fakeRepo {
	r := &fakeRepo{t: t, pageSize: 100}
	f.Handle("ListImages", r.listImages)
	f.Handle("DescribeImages", r.describeImages)
	f.Handle("BatchGetImage", r.batchGetImage)
	f.Handle("PutImage", r.putImageCall)
	f.Handle("BatchDeleteImage", r.batchDeleteImage)
	return r
}

func (r *fakeRepo) add(img *fakeImage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.images = append(r.images, img)
}

// tags returns an image's tags.
func (r *fakeRepo) tags(digest string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.image(digest).tags)
}

func (r *fakeRepo) image(digest string) *fakeImage {
	for _, img := range r.images {
		if img.digest == digest {
			return img
		}
	}
	return nil
}

type imageID struct {
	ImageDigest string `json:"imageDigest,omitzero"`
	ImageTag    string `json:"imageTag,omitzero"`
}

type ecrRequest struct {
	RepositoryName string     `json:"repositoryName"`
	NextToken      string     `json:"nextToken"`
	ImageIDs       *[]imageID `json:"imageIds"`
	ImageDigest    string     `json:"imageDigest"`
	ImageManifest  string     `json:"imageManifest"`
	ImageTag       string     `json:"imageTag"`
}

func (r *fakeRepo) request(c awsfake.Call) ecrRequest {
	var req ecrRequest
	if err := json.Unmarshal([]byte(c.Body), &req, json.RejectUnknownMembers(false)); err != nil {
		r.t.Errorf("%s body %q: %v", c.Op, c.Body, err)
	}
	if req.RepositoryName != repoName {
		r.t.Errorf("%s on repository %q, want %q", c.Op, req.RepositoryName, repoName)
	}
	return req
}

func jsonResponse(v any) awsfake.Response {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return awsfake.Response{Status: http.StatusOK, Body: string(b)}
}

func ecrError(code, message string) awsfake.Response {
	return awsfake.Response{Status: http.StatusBadRequest, Body: fmt.Sprintf(`{"__type":%q,"message":%q}`, code, message)}
}

func (r *fakeRepo) listImages(c awsfake.Call) awsfake.Response {
	req := r.request(c)
	r.mu.Lock()
	defer r.mu.Unlock()
	var ids []imageID
	for _, img := range r.images {
		if len(img.tags) == 0 {
			ids = append(ids, imageID{ImageDigest: img.digest})
		}
		for _, tag := range img.tags {
			ids = append(ids, imageID{ImageDigest: img.digest, ImageTag: tag})
		}
	}
	from := 0
	if req.NextToken != "" {
		from, _ = strconv.Atoi(req.NextToken)
	}
	to := min(from+r.pageSize, len(ids))
	out := struct {
		ImageIDs  []imageID `json:"imageIds"`
		NextToken string    `json:"nextToken,omitzero"`
	}{ImageIDs: ids[from:to]}
	if to < len(ids) {
		out.NextToken = strconv.Itoa(to)
	}
	return jsonResponse(out)
}

// requested returns the images whose digests req names, in the repository's order, failing the test when req names none, since ECR then describes every image.
func (r *fakeRepo) requested(c awsfake.Call, req ecrRequest) []*fakeImage {
	if req.ImageIDs == nil {
		r.t.Errorf("%s without imageIds: %s", c.Op, c.Body)
		return nil
	}
	var out []*fakeImage
	for _, img := range r.images {
		if slices.ContainsFunc(*req.ImageIDs, func(id imageID) bool { return id.ImageDigest == img.digest }) {
			out = append(out, img)
		}
	}
	return out
}

func (r *fakeRepo) describeImages(c awsfake.Call) awsfake.Response {
	req := r.request(c)
	r.mu.Lock()
	defer r.mu.Unlock()
	type detail struct {
		ImageDigest      string   `json:"imageDigest"`
		ImageTags        []string `json:"imageTags,omitzero"`
		ImagePushedAt    *float64 `json:"imagePushedAt,omitzero"`
		ImageSizeInBytes *int64   `json:"imageSizeInBytes,omitzero"`
	}
	out := struct {
		ImageDetails []detail `json:"imageDetails"`
	}{ImageDetails: []detail{}}
	for _, img := range r.requested(c, req) {
		out.ImageDetails = append(out.ImageDetails, detail{img.digest, img.tags, img.pushed, img.size})
	}
	return jsonResponse(out)
}

func (r *fakeRepo) batchGetImage(c awsfake.Call) awsfake.Response {
	req := r.request(c)
	r.mu.Lock()
	defer r.mu.Unlock()
	type image struct {
		ImageID       imageID `json:"imageId"`
		ImageManifest string  `json:"imageManifest"`
	}
	out := struct {
		Images []image `json:"images"`
	}{Images: []image{}}
	for _, img := range r.requested(c, req) {
		out.Images = append(out.Images, image{imageID{ImageDigest: img.digest}, img.manifest})
	}
	return jsonResponse(out)
}

func (r *fakeRepo) putImageCall(c awsfake.Call) awsfake.Response {
	req := r.request(c)
	if r.putImage != nil {
		if resp := r.putImage(req.ImageTag); resp != nil {
			return *resp
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	img := r.image(req.ImageDigest)
	if img == nil {
		return ecrError("ImageNotFoundException", "no such image")
	}
	if img.manifest != req.ImageManifest {
		r.t.Errorf("PutImage of %s with manifest %q, want %q", req.ImageDigest, req.ImageManifest, img.manifest)
	}
	for _, other := range r.images {
		if slices.Contains(other.tags, req.ImageTag) {
			return ecrError("ImageTagAlreadyExistsException", fmt.Sprintf("The image tag '%s' already exists", req.ImageTag))
		}
	}
	img.tags = append(img.tags, req.ImageTag)
	return jsonResponse(map[string]any{"image": map[string]any{"imageId": imageID{img.digest, req.ImageTag}}})
}

func (r *fakeRepo) batchDeleteImage(c awsfake.Call) awsfake.Response {
	req := r.request(c)
	r.mu.Lock()
	defer r.mu.Unlock()
	var done []imageID
	for _, id := range *req.ImageIDs {
		if id.ImageDigest != "" {
			r.t.Errorf("BatchDeleteImage of digest %s: part 1 deletes no image", id.ImageDigest)
			continue
		}
		for _, img := range r.images {
			if i := slices.Index(img.tags, id.ImageTag); i >= 0 {
				img.tags = slices.Delete(img.tags, i, i+1)
				done = append(done, imageID{img.digest, id.ImageTag})
			}
		}
	}
	return jsonResponse(map[string]any{"imageIds": done, "failures": []any{}})
}
