// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package assets

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// From upstream's assetpublishing.test.ts.
func TestPublishMessages(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.file(t, "simple_file.txt", "Test file contents")
	d := dest()
	d.BucketName, d.ObjectKey = "test-bucket", "test-key"
	en := e.entry("simpleAsset", cloudassembly.FileSource{Path: "simple_file.txt"}, d)
	en.Asset.(*cloudassembly.FileAssetEntry).ID.DestinationID = "testDestination"
	en.StackName = "Stack"
	e.publish(t, en, PublishOptions{AllowCrossAccount: true})

	want := []string{
		"Stack: start: Publishing simpleAsset:testDestination",
		"Stack: check: Check s3://test-bucket/test-key",
		"Stack: upload: Upload s3://test-bucket/test-key",
		"Stack: success: Published simpleAsset:testDestination",
	}
	if got := e.texts(); !slices.Equal(got, want) {
		t.Errorf("messages = %q, want %q", got, want)
	}
	var codes []string
	for _, m := range e.messages() {
		codes = append(codes, m.Code)
		if p, ok := m.Data.(iohost.PublishAssetEvent); !ok || p.Message != m.Text {
			t.Errorf("message %q has payload %#v", m.Text, m.Data)
		}
	}
	if want := []string{"CDK_ASSETS_I5270", "CDK_ASSETS_I5271", "CDK_ASSETS_I5271", "CDK_ASSETS_I5275"}; !slices.Equal(codes, want) {
		t.Errorf("codes = %q, want %q", codes, want)
	}
}

// From upstream's assetpublishing.test.ts and progress.test.ts.
func TestPublishSeveralDestinations(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.file(t, "multi_file.txt", "Multifile contents")
	d1, d2 := dest(), dest()
	d1.BucketName, d1.ObjectKey, d1.Region = "test-bucket-1", "test-key-1", "us-test-1"
	d2.BucketName, d2.ObjectKey, d2.Region = "test-bucket-2", "test-key-2", "us-test-2"
	var wg sync.WaitGroup
	for i, d := range []cloudassembly.FileDestination{d1, d2} {
		en := e.entry("multiAsset", cloudassembly.FileSource{Path: "multi_file.txt"}, d)
		en.Asset.(*cloudassembly.FileAssetEntry).ID.DestinationID = []string{"destination1", "destination2"}[i]
		wg.Go(func() { e.publish(t, en, PublishOptions{AllowCrossAccount: true}) })
	}
	wg.Wait()
	all := strings.Join(e.texts(), "\n")
	for _, want := range []string{"start: Publishing multiAsset:destination1", "start: Publishing multiAsset:destination2", "success: Published multiAsset:destination1", "success: Published multiAsset:destination2"} {
		if !strings.Contains(all, want) {
			t.Errorf("messages lack %q:\n%s", want, all)
		}
	}
}

func TestBuildMessages(t *testing.T) {
	e := newEnv(t)
	en := e.simple(t)
	if err := e.p.Build(t.Context(), en); err != nil {
		t.Fatal(err)
	}
	if got, want := e.texts(), []string{"start: Building theAsset", "success: Built theAsset"}; !slices.Equal(got, want) {
		t.Errorf("messages = %q, want %q", got, want)
	}
	if n := len(e.f.Calls()); n != 0 {
		t.Errorf("building a file asset made %d AWS calls, want none", n)
	}
}

// TestPublishEventPayload pins H.2-D8's fix: each event's payload carries its entry as the asset, the entry's own progress, 0 until it finishes and 100 once it has, and the stack name of the call's own entry.
// Upstream's, for the same calls, has no asset; its percentages, counted over the manifest's entries, builds and publishes both, are 0, 100, 100, 100, 100, 200, 0 and 100; and every message of the manifest starts with "First", the first caller's stack name.
func TestPublishEventPayload(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	en := e.simple(t)
	en.StackName = "First"
	if err := e.p.Build(t.Context(), en); err != nil {
		t.Fatal(err)
	}
	en.StackName = "Second"
	e.publish(t, en, PublishOptions{AllowCrossAccount: true})
	other := en
	other.Manifest = "another manifest"
	if err := e.p.Build(t.Context(), other); err != nil {
		t.Fatal(err)
	}

	type event struct {
		text    string
		percent int
	}
	var got []event
	for _, m := range e.messages() {
		p := m.Data.(iohost.PublishAssetEvent)
		if p.Asset != en.Asset {
			t.Errorf("message %q has asset %v, want the entry's", m.Text, p.Asset)
		}
		got = append(got, event{m.Text, p.ProgressPercentage})
	}
	want := []event{
		{"First: start: Building theAsset", 0},
		{"First: success: Built theAsset", 100},
		{"Second: start: Publishing theAsset:theDestination", 0},
		{"Second: check: Check s3://some_bucket/some_key", 0},
		{"Second: upload: Upload s3://some_bucket/some_key", 0},
		{"Second: success: Published theAsset:theDestination", 100},
		{"Second: start: Building theAsset", 0},
		{"Second: success: Built theAsset", 100},
	}
	if !slices.Equal(got, want) {
		t.Errorf("events = %v, want %v", got, want)
	}
}

func TestPublishEventPayloadOfFailure(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	en := e.entry("theAsset", cloudassembly.FileSource{Path: "missing_file"}, dest())
	if err := e.p.Publish(t.Context(), en, PublishOptions{AllowCrossAccount: true}); err == nil {
		t.Fatal("Publish succeeded, want the missing file's failure")
	}
	msgs := e.messages()
	last := msgs[len(msgs)-1]
	if p := last.Data.(iohost.PublishAssetEvent); p.Type != iohost.AssetEventFail || p.ProgressPercentage != 100 || p.Asset != en.Asset {
		t.Errorf("last payload = %#v, want the failure, at 100, with the entry", p)
	}
}

// From upstream's placeholders.test.ts, the file half.
func TestPlaceholders(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.f.RegisterRole(account, "arn:aws:iam::11111:role/role-11111")
	e.file(t, "some_file", "FILE_CONTENTS")
	en := e.entry("fileAsset", cloudassembly.FileSource{Path: "some_file"}, cloudassembly.FileDestination{
		AWSDestination: cloudassembly.AWSDestination{AssumeRoleARN: "arn:aws:iam::${AWS::AccountId}:role/role-${AWS::AccountId}"},
		BucketName:     "some_bucket-${AWS::AccountId}-${AWS::Region}",
		ObjectKey:      "some_key-${AWS::AccountId}-${AWS::Region}",
	})
	e.f.On("ListObjectsV2", awsfake.ListObjectsV2Response(awsfake.S3Object{Key: "some_key-11111-us-north-50"}))
	e.publish(t, en, PublishOptions{AllowCrossAccount: true})
	if r := e.f.AssumedRoles(); len(r) != 1 || r[0].RoleARN != "arn:aws:iam::11111:role/role-11111" {
		t.Errorf("assumed roles = %+v", r)
	}
	awsfake.WantParams(t, e.f.CallsTo("ListObjectsV2")[0], map[string]string{"Bucket": "some_bucket-11111-us-north-50", "prefix": "some_key-11111-us-north-50"})
}

func TestIsPublished(t *testing.T) {
	e := newEnv(t)
	e.f.On("ListObjectsV2", awsfake.ListObjectsV2Response(awsfake.S3Object{Key: "some_key"}))
	ok, err := e.p.IsPublished(t.Context(), e.simple(t), true)
	if err != nil || !ok {
		t.Fatalf("IsPublished = %v, %v, want true", ok, err)
	}
	if got, want := e.texts(), []string{"check: Check s3://some_bucket/some_key", "found: Found s3://some_bucket/some_key"}; !slices.Equal(got, want) {
		t.Errorf("messages = %q, want %q", got, want)
	}
}

func TestIsPublishedNotFound(t *testing.T) {
	e := newEnv(t)
	e.f.On("ListObjectsV2", awsfake.ListObjectsV2Response(awsfake.S3Object{Key: "some_key.other"}))
	ok, err := e.p.IsPublished(t.Context(), e.simple(t), true)
	if err != nil || ok {
		t.Fatalf("IsPublished = %v, %v, want false", ok, err)
	}
	if got, want := e.texts(), []string{"check: Check s3://some_bucket/some_key"}; !slices.Equal(got, want) {
		t.Errorf("messages = %q, want %q", got, want)
	}
}

func TestIsPublishedFailureIsNotPublished(t *testing.T) {
	e := newEnv(t)
	e.f.OnError("ListObjectsV2", http.StatusForbidden, awsfake.S3Error("AccessDenied", "Access Denied"))
	ok, err := e.p.IsPublished(t.Context(), e.simple(t), true)
	if err != nil || ok {
		t.Fatalf("IsPublished = %v, %v, want false", ok, err)
	}
	e.wantText(t, "debug: Access Denied")
}

func TestIsPublishedRoleFailureIsNotPublished(t *testing.T) {
	e := newEnv(t)
	en := e.simple(t)
	en.Asset.(*cloudassembly.FileAssetEntry).Destination.AssumeRoleARN = "arn:aws:iam::22222:role/unknown"
	en.Env = cloudassembly.MakeEnvironment("22222", region)
	ok, err := e.p.IsPublished(t.Context(), en, true)
	if err != nil || ok {
		t.Fatalf("IsPublished = %v, %v, want false", ok, err)
	}
	if got := e.texts(); len(got) != 1 || !strings.HasPrefix(got[0], "debug: ") {
		t.Errorf("messages = %q, want one debug message", got)
	}
}

// TestIsPublishedCancelled pins H.2-D9's fix: a cancelled context is IsPublished's error, after the debug message any failure to check gets, where upstream's catch counts it as not published, as it counts the failure in TestIsPublishedRoleFailureIsNotPublished.
func TestIsPublishedCancelled(t *testing.T) {
	expired := func(t *testing.T) context.Context {
		ctx, cancel := context.WithDeadline(t.Context(), time.Unix(0, 0))
		t.Cleanup(cancel)
		return ctx
	}
	for _, tc := range []struct {
		name string
		ctx  func(*testing.T) context.Context
		want error
	}{
		{"cancelled", cancelled, context.Canceled},
		{"past its deadline", expired, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			en := e.simple(t)
			// Warm the access, so that the cancellation reaches the S3 call.
			if _, err := e.p.access.ForDestination(t.Context(), en.Env, dest().AWSDestination); err != nil {
				t.Fatal(err)
			}
			e.f.On("ListObjectsV2", awsfake.ListObjectsV2Response(awsfake.S3Object{Key: "some_key"}))
			ok, err := e.p.IsPublished(tc.ctx(t), en, true)
			if !errors.Is(err, tc.want) || ok {
				t.Fatalf("IsPublished = %v, %v, want false and %v (H.2-D9)", ok, err, tc.want)
			}
			if got := e.texts(); len(got) != 2 || !strings.HasPrefix(got[1], "debug: ") {
				t.Errorf("messages = %q, want a check and a debug message with the context's error", got)
			}
		})
	}
}

// TestIsPublishedChecksOwnership pins H.2-D5's fix: where cross-account publishing is forbidden, IsPublished checks the bucket's owner first, and an object in another account's bucket isn't published, so that Publish runs and refuses the bucket, where upstream's check lists the key alone and reports it published.
func TestIsPublishedChecksOwnership(t *testing.T) {
	e := newEnv(t)
	someoneElsesBucket(e.f)
	e.f.On("ListObjectsV2", awsfake.ListObjectsV2Response(awsfake.S3Object{Key: "some_key"}))
	en := e.simple(t)
	ok, err := e.p.IsPublished(t.Context(), en, false)
	if err != nil || ok {
		t.Fatalf("IsPublished = %v, %v, want false, though the key is listed", ok, err)
	}
	if n := len(e.f.CallsTo("GetBucketLocation")); n == 0 {
		t.Error("no GetBucketLocation calls, want the ownership checked")
	}
	if n := len(e.f.CallsTo("ListObjectsV2")); n != 0 {
		t.Errorf("%d ListObjectsV2 calls, want none, the bucket being someone else's", n)
	}
	err = e.p.Publish(t.Context(), en, PublishOptions{})
	wantPublishError(t, err, unexpectedOwner("some_bucket", account))
}

func TestIsPublishedOwnBucketWhenCrossAccountForbidden(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.f.On("ListObjectsV2", awsfake.ListObjectsV2Response(awsfake.S3Object{Key: "some_key"}))
	ok, err := e.p.IsPublished(t.Context(), e.simple(t), false)
	if err != nil || !ok {
		t.Fatalf("IsPublished = %v, %v, want true", ok, err)
	}
	calls := e.f.CallsTo("GetBucketLocation")
	if len(calls) != 2 || calls[1].Header.Get("X-Amz-Expected-Bucket-Owner") != account {
		t.Errorf("GetBucketLocation calls = %+v, want two, the second expecting %s", calls, account)
	}
}

func TestIsPublishedSkipsOwnershipWhenCrossAccountAllowed(t *testing.T) {
	e := newEnv(t)
	someoneElsesBucket(e.f)
	e.f.On("ListObjectsV2", awsfake.ListObjectsV2Response(awsfake.S3Object{Key: "some_key"}))
	ok, err := e.p.IsPublished(t.Context(), e.simple(t), true)
	if err != nil || !ok {
		t.Fatalf("IsPublished = %v, %v, want true, as upstream reports", ok, err)
	}
	if n := len(e.f.CallsTo("GetBucketLocation")); n != 0 {
		t.Errorf("%d GetBucketLocation calls, want none", n)
	}
}

// From upstream's files.test.ts: external assets.
func TestExternalAssetFoundRunsNothing(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.f.On("ListObjectsV2", awsfake.ListObjectsV2Response(awsfake.S3Object{Key: "some_key"}))
	d := dest()
	d.BucketName = "some_external_bucket"
	e.publish(t, e.entry("externalAsset", cloudassembly.FileSource{Executable: []string{"sometool-that-does-not-exist"}}, d), PublishOptions{AllowCrossAccount: true})
	awsfake.WantParams(t, e.f.CallsTo("ListObjectsV2")[0], map[string]string{"Bucket": "some_external_bucket", "prefix": "some_key", "max-keys": "1"})
}

// script writes an executable shell script to name in dir, and returns its path.
func script(t *testing.T, dir, name, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the test commands are shell scripts")
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestExternalAssetUploaded(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.file(t, "some_external_file", "ZIP_FILE_THAT_IS_DEFINITELY_NOT_EMPTY")
	tool := script(t, e.dir, "sometool", "echo building >&2\necho '  "+filepath.Join(e.dir, "some_external_file")+"  '\n")
	e.publish(t, e.entry("externalAsset", cloudassembly.FileSource{Executable: []string{tool, "an arg"}}, dest()), PublishOptions{AllowCrossAccount: true})

	puts := e.f.CallsTo("PutObject")
	if len(puts) != 1 || puts[0].Body != "ZIP_FILE_THAT_IS_DEFINITELY_NOT_EMPTY" || puts[0].Header.Get("Content-Type") != "application/zip" {
		t.Fatalf("PutObject calls = %+v", puts)
	}
	e.wantText(t, "build: Building asset source using command: '"+tool+",an arg'")
	e.wantText(t, "shell_open: "+tool+" 'an arg'")
	e.wantText(t, "shell_stderr: building")
	e.wantText(t, "shell_stdout:   "+filepath.Join(e.dir, "some_external_file")+"  ")
}

func TestExternalAssetFails(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	tool := script(t, e.dir, "sometool", "echo it broke >&2\nexit 3\n")
	err := e.p.Publish(t.Context(), e.entry("externalAsset", cloudassembly.FileSource{Executable: []string{tool}}, dest()), PublishOptions{AllowCrossAccount: true})
	wantPublishError(t, err, tool+" exited with error code 3: it broke")
	if n := len(e.f.CallsTo("PutObject")); n != 0 {
		t.Errorf("%d PutObject calls, want none", n)
	}
}

func TestEmptyExecutableFails(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	err := e.p.Publish(t.Context(), e.entry("externalAsset", cloudassembly.FileSource{Executable: []string{}}, dest()), PublishOptions{AllowCrossAccount: true})
	wantPublishError(t, err, "run() requires a non-empty argv")
}

// TestSeveralDestinationsPackageOnce pins H.2-D4's fix: an asset with two destinations is packaged once, so its command runs once, where upstream's runs it once per destination, concurrently.
func TestSeveralDestinationsPackageOnce(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.file(t, "out.zip", "ZIP_FILE_THAT_IS_DEFINITELY_NOT_EMPTY")
	runs := filepath.Join(e.dir, "runs")
	tool := script(t, e.dir, "sometool", "echo run >> '"+runs+"'\necho '"+filepath.Join(e.dir, "out.zip")+"'\n")
	var wg sync.WaitGroup
	for _, id := range []string{"d1", "d2"} {
		d := dest()
		d.ObjectKey = id
		en := e.entry("externalAsset", cloudassembly.FileSource{Executable: []string{tool}}, d)
		en.Asset.(*cloudassembly.FileAssetEntry).ID.DestinationID = id
		wg.Go(func() { e.publish(t, en, PublishOptions{AllowCrossAccount: true}) })
	}
	wg.Wait()
	b, err := os.ReadFile(runs)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), "run\n"); n != 1 {
		t.Errorf("the command ran %d times, want once for both destinations", n)
	}
	if n := len(e.f.CallsTo("PutObject")); n != 2 {
		t.Errorf("%d PutObject calls, want one per destination", n)
	}
}

func TestFailedPackagingIsTriedAgain(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.file(t, "out.zip", "ZIP_FILE_THAT_IS_DEFINITELY_NOT_EMPTY")
	runs := filepath.Join(e.dir, "runs")
	// The command fails the first time it runs, and prints the zip's path after.
	tool := script(t, e.dir, "sometool", "if [ -e '"+runs+"' ]; then echo '"+filepath.Join(e.dir, "out.zip")+"'; else echo run > '"+runs+"'; exit 1; fi\n")
	en := e.entry("externalAsset", cloudassembly.FileSource{Executable: []string{tool}}, dest())
	if err := e.p.Publish(t.Context(), en, PublishOptions{AllowCrossAccount: true}); err == nil {
		t.Fatal("the first Publish succeeded, want the command's failure")
	}
	e.publish(t, en, PublishOptions{AllowCrossAccount: true})
	if n := len(e.f.CallsTo("PutObject")); n != 1 {
		t.Errorf("%d PutObject calls, want one, after the second packaging", n)
	}
}

// From upstream's zipping.test.ts.
func TestZipUpload(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.file(t, "some_dir/some_file", "FILE_CONTENTS")
	en := e.entry("theAsset", cloudassembly.FileSource{Path: "some_dir", Packaging: cloudassembly.FileAssetPackagingZipDirectory}, dest())
	e.publish(t, en, PublishOptions{AllowCrossAccount: true})
	put := e.f.CallsTo("PutObject")[0]
	if put.Header.Get("Content-Type") != "application/zip" || !strings.HasPrefix(put.Body, "PK") {
		t.Errorf("upload = %q with content type %q, want a zip", put.Body, put.Header.Get("Content-Type"))
	}
	zipped := filepath.Join(e.dir, ".cache", "theAsset.zip")
	e.wantText(t, "build: Zip "+filepath.Join(e.dir, "some_dir")+" -> "+zipped)

	// Another action's publish reuses the zip; this action's packaged it once already (H.2-D4).
	e.p = New(e.p.io, e.p.access, e.p.docker)
	e.publish(t, en, PublishOptions{AllowCrossAccount: true})
	e.wantText(t, "cached: From cache "+zipped)
	if got := e.f.CallsTo("PutObject")[1].Body; got != put.Body {
		t.Error("the second upload differs from the first")
	}
}

// From upstream's zipping.test.ts.
func TestZipSymlinks(t *testing.T) {
	const reject = cloudassembly.FileAssetSymlinksFollowInternalRejectExternal
	for _, tc := range []struct {
		name     string
		symlinks cloudassembly.FileAssetSymlinks
		external bool
		want     string
	}{
		{"accepts symlinks inside the directory", reject, false, ""},
		{"rejects symlinks pointing outside the directory", reject, true, "points outside it"},
		{"FOLLOW_ALL follows external symlinks", cloudassembly.FileAssetSymlinksFollowAll, true, ""},
		{"defaults to following external symlinks", "", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.s3OK()
			e.file(t, "some_dir/some_file", "FILE_CONTENTS")
			target := "some_file"
			if tc.external {
				target = tree(t, map[string]string{"other_file": "OUTSIDE"})
			}
			symlink(t, target, filepath.Join(e.dir, "some_dir", "link"))
			en := e.entry("theAsset", cloudassembly.FileSource{Path: "some_dir", Packaging: cloudassembly.FileAssetPackagingZipDirectory, Symlinks: tc.symlinks}, dest())
			err := e.p.Publish(t.Context(), en, PublishOptions{AllowCrossAccount: true})
			if tc.want == "" {
				if err != nil || len(e.f.CallsTo("PutObject")) != 1 {
					t.Errorf("Publish() = %v, %d PutObject calls, want an upload", err, len(e.f.CallsTo("PutObject")))
				}
				return
			}
			wantPublishError(t, err, tc.want)
			if n := len(e.f.CallsTo("PutObject")); n != 0 {
				t.Errorf("%d PutObject calls, want none", n)
			}
		})
	}
}

// Building, publishing and checking an asset that says how to treat symbolic links, but isn't zipped, all fail.
func TestSymlinksRejectedForNonZipPackaging(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.file(t, "some_dir/some_file", "FILE_CONTENTS")
	en := e.entry("theAsset", cloudassembly.FileSource{Path: "some_dir/some_file", Packaging: cloudassembly.FileAssetPackagingFile, Symlinks: cloudassembly.FileAssetSymlinksFollowAll}, dest())
	const want = "File manifest entry theAsset:theDestination: symlinks can only be specified if packaging is set to ZIP_DIRECTORY"
	wantPublishError(t, e.p.Publish(t.Context(), en, PublishOptions{AllowCrossAccount: true}), want)
	if err := e.p.Build(t.Context(), en); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Build() = %v, want %q", err, want)
	}
	if ok, err := e.p.IsPublished(t.Context(), en, true); ok || err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("IsPublished() = %v, %v, want %q", ok, err, want)
	}
	if calls := e.f.Calls(); len(calls) != 0 {
		t.Errorf("AWS calls = %v, want none", calls)
	}
}

// TestRerunSkipsUpload is "re-runs skip the upload" at unit level: once the key is there, publishing again uploads nothing.
func TestRerunSkipsUpload(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.f.On("ListObjectsV2", awsfake.ListObjectsV2Response(), awsfake.ListObjectsV2Response(awsfake.S3Object{Key: "some_key"}))
	en := e.simple(t)
	e.publish(t, en, PublishOptions{AllowCrossAccount: true})
	e.publish(t, en, PublishOptions{AllowCrossAccount: true})
	if n := len(e.f.CallsTo("PutObject")); n != 1 {
		t.Errorf("%d PutObject calls, want 1", n)
	}
}

// A failure fails only its own entry, where upstream's publisher keeps every failure it has had (Epic H's EH-5).
func TestFailureFailsOnlyItsEntry(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	en := e.simple(t)
	e.f.OnError("PutObject", http.StatusForbidden, awsfake.S3Error("AccessDenied", "Access Denied"))
	e.f.Then("PutObject", http.StatusOK, "")
	err := e.p.Publish(t.Context(), en, PublishOptions{AllowCrossAccount: true})
	wantPublishError(t, err, "Access Denied")
	e.wantText(t, "fail: Access Denied")
	e.publish(t, en, PublishOptions{AllowCrossAccount: true})
	if err := e.p.Build(t.Context(), en); err != nil {
		t.Errorf("Build after a failed publish = %v", err)
	}
}

// From upstream's progress.test.ts, where an abort stops the run: here a done context does.
func TestPublishCancelled(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	en := e.simple(t)
	// Warm the access, so that the cancellation reaches the S3 calls.
	if _, err := e.p.access.ForDestination(t.Context(), en.Env, dest().AWSDestination); err != nil {
		t.Fatal(err)
	}
	err := e.p.Publish(cancelled(t), en, PublishOptions{AllowCrossAccount: true})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want the cancellation", err)
	}
	if n := len(e.f.CallsTo("PutObject")); n != 0 {
		t.Errorf("%d PutObject calls, want none", n)
	}
}

func TestPublishCancelledBeforePackaging(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.f.OnError("GetBucketEncryption", http.StatusForbidden, awsfake.S3Error("AccessDenied", "Access Denied"))
	en := e.entry("theAsset", cloudassembly.FileSource{Path: "some_dir", Packaging: cloudassembly.FileAssetPackagingZipDirectory}, dest())
	e.file(t, "some_dir/f", "x")
	// Cancel on the encryption's debug message, the last thing before packaging.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e.p.io = iohelper.New(cancellingHost{e.rec, "debug: Could not read", cancel}, iohost.ActionDeploy)
	err := e.p.Publish(ctx, en, PublishOptions{AllowCrossAccount: true})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want the cancellation", err)
	}
	if _, serr := os.Stat(filepath.Join(e.dir, ".cache", "theAsset.zip")); serr == nil {
		t.Error("the asset was zipped after the context was done")
	}
}

// cancellingHost records messages, and calls cancel on the first whose text starts with prefix.
type cancellingHost struct {
	*toolkittest.Recorder
	prefix string
	cancel func()
}

func (h cancellingHost) Notify(ctx context.Context, m iohost.Message) error {
	if strings.HasPrefix(m.Text, h.prefix) {
		h.cancel()
	}
	return h.Recorder.Notify(ctx, m)
}

func TestHostFailureFailsTheAction(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	en := e.simple(t)
	hostErr := errors.New("host is gone")
	e.rec.Err = hostErr
	if err := e.p.Publish(t.Context(), en, PublishOptions{AllowCrossAccount: true}); err != hostErr {
		t.Errorf("Publish = %v, want the host's error", err)
	}
	if err := e.p.Build(t.Context(), en); err != hostErr {
		t.Errorf("Build = %v, want the host's error", err)
	}
	e.f.On("ListObjectsV2", awsfake.ListObjectsV2Response(awsfake.S3Object{Key: "some_key"}))
	if _, err := e.p.IsPublished(t.Context(), en, true); err != hostErr {
		t.Errorf("IsPublished = %v, want the host's error", err)
	}
}

func TestHostFailureMidPublish(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	hostErr := errors.New("host is gone")
	e.f.Handle("GetBucketLocation", func(awsfake.Call) awsfake.Response {
		e.rec.Err = hostErr
		return awsfake.Response{Status: http.StatusOK, Body: "<LocationConstraint/>"}
	})
	e.f.On("GetBucketLocation")
	if err := e.p.Publish(t.Context(), e.simple(t), PublishOptions{AllowCrossAccount: true}); err != hostErr {
		t.Errorf("Publish = %v, want the host's error alone", err)
	}
}
