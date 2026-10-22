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
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// Edge cases of the file handler, the upload and the zip that upstream's tests don't reach.

func TestAllowedCrossAccountChecksOwnershipOnce(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.publish(t, e.simple(t), PublishOptions{AllowCrossAccount: true})
	calls := e.f.CallsTo("GetBucketLocation")
	if len(calls) != 1 || calls[0].Header.Get("X-Amz-Expected-Bucket-Owner") != "" {
		t.Errorf("GetBucketLocation calls = %+v, want one, without an expected owner", calls)
	}
}

func TestAllAccessDisabled(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.f.OnError("GetBucketLocation", http.StatusForbidden, awsfake.S3Error("AllAccessDisabled", "All access to this object has been disabled"))
	wantPublishError(t, e.p.Publish(t.Context(), e.simple(t), PublishOptions{AllowCrossAccount: true}), "exists, but we dont have access to it.")

	e = newEnv(t)
	e.s3OK()
	e.f.OnError("GetBucketEncryption", http.StatusForbidden, awsfake.S3Error("AllAccessDisabled", "All access to this object has been disabled"))
	e.publish(t, e.simple(t), PublishOptions{AllowCrossAccount: true})
	e.wantText(t, `debug: Could not read encryption settings of bucket 'some_bucket': uploading with default settings ("cdk bootstrap" to version 9 if your organization's policies prevent a successful upload or to get rid of this message).`)
}

// A read of the bucket's encryption that a cancellation cut short isn't cached as the bucket's answer.
func TestCancelledEncryptionNotCached(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	en := e.simple(t)
	ctx, cancel := context.WithCancel(t.Context())
	e.f.On("GetBucketEncryption")
	e.f.Handle("GetBucketEncryption", func(awsfake.Call) awsfake.Response {
		cancel()
		return awsfake.Response{Status: http.StatusOK, Body: encryption("AES256", "")}
	})
	if err := e.p.Publish(ctx, en, PublishOptions{AllowCrossAccount: true}); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the cancellation", err)
	}
	e.publish(t, en, PublishOptions{AllowCrossAccount: true})
	if h := e.f.CallsTo("PutObject")[0].Header.Get("X-Amz-Server-Side-Encryption"); h != "AES256" {
		t.Errorf("encryption header = %q, want AES256, read again after the cancellation", h)
	}
}

// The encryption is read once per bucket, and each bucket's applies to its own uploads.
func TestEncryptionPerBucket(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.f.On("GetBucketEncryption")
	e.f.Handle("GetBucketEncryption", func(c awsfake.Call) awsfake.Response {
		if c.Params.Get("Bucket") == "aes" {
			return awsfake.Response{Status: http.StatusOK, Body: encryption("AES256", "")}
		}
		return awsfake.Response{Status: http.StatusOK, Body: encryption("aws:kms", "k")}
	})
	for _, bucket := range []string{"aes", "kms"} {
		en := e.simple(t)
		fe := *en.Asset.(*cloudassembly.FileAssetEntry)
		fe.Destination.BucketName = bucket
		en.Asset = &fe
		e.publish(t, en, PublishOptions{AllowCrossAccount: true})
	}
	puts := e.f.CallsTo("PutObject")
	if a, k := puts[0].Header.Get("X-Amz-Server-Side-Encryption"), puts[1].Header.Get("X-Amz-Server-Side-Encryption"); a != "AES256" || k != "aws:kms" {
		t.Errorf("encryption headers = %q and %q, want AES256 and aws:kms", a, k)
	}
}

func TestKMSDefaultKeySendsNoKeyHeader(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.f.On("GetBucketEncryption", encryption("aws:kms", ""))
	e.publish(t, e.simple(t), PublishOptions{AllowCrossAccount: true})
	h := e.f.CallsTo("PutObject")[0].Header
	if _, ok := h["X-Amz-Server-Side-Encryption-Aws-Kms-Key-Id"]; ok {
		t.Errorf("headers = %v, want no key ID, so that S3 uses the bucket's default key", h)
	}
}

// Each destination's account is its own, in the messages that name it.
func TestAccountPerDestination(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.f.OnError("GetBucketLocation", http.StatusNotFound, awsfake.S3Error("NoSuchBucket", "gone"))
	e.f.RegisterRole("22222", "arn:aws:iam::22222:role/file-publishing", account)
	first := e.simple(t)
	second := e.simple(t)
	fe := *second.Asset.(*cloudassembly.FileAssetEntry)
	fe.Destination.AssumeRoleARN = "arn:aws:iam::22222:role/file-publishing"
	second.Asset = &fe
	second.Env = cloudassembly.MakeEnvironment("22222", region)
	wantPublishError(t, e.p.Publish(t.Context(), first, PublishOptions{}), "Is account 11111 bootstrapped?")
	wantPublishError(t, e.p.Publish(t.Context(), second, PublishOptions{}), "Is account 22222 bootstrapped?")
}

func TestFailCode(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.f.OnError("GetBucketLocation", http.StatusForbidden, awsfake.S3Error("AccessDenied", "Access Denied"))
	e.p.Publish(t.Context(), e.simple(t), PublishOptions{AllowCrossAccount: true})
	msgs := e.messages()
	if last := msgs[len(msgs)-1]; last.Code != "CDK_ASSETS_E5279" || last.Level != iohost.LevelError {
		t.Errorf("last message = %+v, want CDK_ASSETS_E5279 at error level", last)
	}
}

// A host that fails a message during a publish fails the action with its error, and no failure message follows.
func TestHostFailureOnce(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	hostErr := errors.New("host is gone")
	e.p.io = iohelper.New(&failOnce{Recorder: e.rec, prefix: "check: ", err: hostErr}, iohost.ActionDeploy)
	if err := e.p.Publish(t.Context(), e.simple(t), PublishOptions{AllowCrossAccount: true}); err != hostErr {
		t.Errorf("Publish = %v, want the host's error alone", err)
	}
	for _, text := range e.texts() {
		if len(text) >= 5 && text[:5] == "fail:" {
			t.Errorf("a failure message followed the host's failure: %q", text)
		}
	}
}

// failOnce records messages, and fails the first whose text starts with prefix.
type failOnce struct {
	*toolkittest.Recorder
	prefix string
	err    error

	mu     sync.Mutex
	failed bool
}

func (h *failOnce) Notify(ctx context.Context, m iohost.Message) error {
	h.mu.Lock()
	fail := !h.failed && len(m.Text) >= len(h.prefix) && m.Text[:len(h.prefix)] == h.prefix
	if fail {
		h.failed = true
	}
	h.mu.Unlock()
	if fail {
		return h.err
	}
	return h.Recorder.Notify(ctx, m)
}

// Each part declares its own length, the last one's shorter.
func TestUploadPartLengths(t *testing.T) {
	f := multipartFake(t)
	path, _ := bigFile(t, minPartSize+3)
	if err := upload(t.Context(), s3.NewFromConfig(f.ConfigFor(region)), uploadInput{bucket: "b", key: "k", path: path}); err != nil {
		t.Fatal(err)
	}
	for _, p := range f.CallsTo("UploadPart") {
		if got, want := p.Header.Get("Content-Length"), strconv.Itoa(len(p.Body)); got != want {
			t.Errorf("part %s declares %s bytes and sends %s", p.Params.Get("partNumber"), got, want)
		}
	}
}

// At most 4 parts are uploaded at once, and 4 are.
// Each part waits until 4 are in flight, so the overlap doesn't depend on timing; the timeout fails a limit below 4 rather than hanging.
func TestUploadPartConcurrency(t *testing.T) {
	f := multipartFake(t)
	var mu sync.Mutex
	active, most := 0, 0
	full := make(chan struct{})
	fill := sync.OnceFunc(func() { close(full) })
	f.Handle("UploadPart", func(c awsfake.Call) awsfake.Response {
		mu.Lock()
		active++
		most = max(most, active)
		if active == partConcurrency {
			fill()
		}
		mu.Unlock()
		select {
		case <-full:
		case <-time.After(10 * time.Second):
		}
		mu.Lock()
		active--
		mu.Unlock()
		return awsfake.Response{Status: http.StatusOK, Header: http.Header{"Etag": {`"e"`}}}
	})
	path, _ := bigFile(t, 6*minPartSize)
	if err := upload(t.Context(), s3.NewFromConfig(f.ConfigFor(region)), uploadInput{bucket: "b", key: "k", path: path}); err != nil {
		t.Fatal(err)
	}
	if most != 4 {
		t.Errorf("%d parts at most were uploaded at once, want 4", most)
	}
}

// After a part fails, no new part starts.
func TestUploadStopsAfterAFailedPart(t *testing.T) {
	f := multipartFake(t)
	f.OnError("UploadPart", http.StatusForbidden, awsfake.S3Error("AccessDenied", "no"))
	path, _ := bigFile(t, 12*minPartSize)
	upload(t.Context(), s3.NewFromConfig(f.ConfigFor(region)), uploadInput{bucket: "b", key: "k", path: path})
	if n := len(f.CallsTo("UploadPart")); n > partConcurrency+1 {
		t.Errorf("%d parts were tried after the first failed, want no more than were running", n)
	}
}

func TestZipDirectoryExported(t *testing.T) {
	dir := tree(t, map[string]string{"a.txt": "a"})
	out := filepath.Join(t.TempDir(), "out.zip")
	if err := ZipDirectory(t.Context(), dir, out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(out); err != nil {
		t.Error(err)
	}
}
