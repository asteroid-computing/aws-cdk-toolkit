// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package assets

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
)

// The tests of upstream's files.test.ts, in its order.

func TestEncryptionReadOnceForSeveralAssets(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.f.On("ListObjectsV2", awsfake.ListObjectsV2Response(awsfake.S3Object{Key: "some_key.but_not_the_one"}))
	e.file(t, "plain_text.txt", "FILE_CONTENTS")
	e.file(t, "image.png", "FILE_CONTENTS")
	txt, png := dest(), dest()
	txt.ObjectKey, png.ObjectKey = "some_key.txt", "some_key.png"
	e.publish(t, e.entry("theTextAsset", cloudassembly.FileSource{Path: "plain_text.txt"}, txt), PublishOptions{AllowCrossAccount: true})
	e.publish(t, e.entry("theImageAsset", cloudassembly.FileSource{Path: "image.png"}, png), PublishOptions{AllowCrossAccount: true})

	if n := len(e.f.CallsTo("PutObject")); n != 2 {
		t.Errorf("%d PutObject calls, want 2", n)
	}
	if n := len(e.f.CallsTo("GetBucketEncryption")); n != 1 {
		t.Errorf("%d GetBucketEncryption calls, want 1", n)
	}
}

func TestFileAlreadyExists(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(map[bool]string{false: "unforced", true: "forced"}[force], func(t *testing.T) {
			e := newEnv(t)
			e.s3OK()
			e.f.On("ListObjectsV2", awsfake.ListObjectsV2Response(awsfake.S3Object{Key: "some_key"}))
			e.publish(t, e.simple(t), PublishOptions{AllowCrossAccount: true, Force: force})

			puts := len(e.f.CallsTo("PutObject"))
			if force {
				if puts != 1 {
					t.Errorf("%d PutObject calls, want 1", puts)
				}
				if n := len(e.f.CallsTo("ListObjectsV2")); n != 0 {
					t.Errorf("%d ListObjectsV2 calls, want none when forced", n)
				}
				return
			}
			if puts != 0 {
				t.Errorf("%d PutObject calls, want none", puts)
			}
			lists := e.f.CallsTo("ListObjectsV2")
			if len(lists) != 1 {
				t.Fatalf("%d ListObjectsV2 calls, want 1", len(lists))
			}
			awsfake.WantParams(t, lists[0], map[string]string{"Bucket": "some_bucket", "prefix": "some_key", "max-keys": "1", "list-type": "2"})
			e.wantText(t, "found: Found s3://some_bucket/some_key")
		})
	}
}

func TestTinyFileIsNotACacheHit(t *testing.T) {
	for _, tc := range []struct {
		size  int64
		found bool
	}{{5, false}, {22, false}, {23, true}} {
		e := newEnv(t)
		e.s3OK()
		e.f.On("ListObjectsV2", awsfake.ListObjectsV2Response(awsfake.S3Object{Key: "some_key", Size: &tc.size}))
		e.publish(t, e.simple(t), PublishOptions{AllowCrossAccount: true})
		if got, want := len(e.f.CallsTo("PutObject")), map[bool]int{false: 1, true: 0}[tc.found]; got != want {
			t.Errorf("object of %d bytes: %d PutObject calls, want %d", tc.size, got, want)
		}
	}
}

func TestUploadWhenListReturnsAnotherKey(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.f.On("ListObjectsV2", awsfake.ListObjectsV2Response(awsfake.S3Object{Key: "some_key.but_not_the_one"}))
	e.publish(t, e.simple(t), PublishOptions{AllowCrossAccount: true})
	if n := len(e.f.CallsTo("PutObject")); n != 1 {
		t.Errorf("%d PutObject calls, want 1", n)
	}
}

// encryption returns a GetBucketEncryption answer whose first rule applies algorithm, with keyID unless it is empty.
func encryption(algorithm, keyID string) string {
	key := ""
	if keyID != "" {
		key = "<KMSMasterKeyID>" + keyID + "</KMSMasterKeyID>"
	}
	return "<ServerSideEncryptionConfiguration><Rule><ApplyServerSideEncryptionByDefault><SSEAlgorithm>" + algorithm + "</SSEAlgorithm>" + key + "</ApplyServerSideEncryptionByDefault><BucketKeyEnabled>false</BucketKeyEnabled></Rule></ServerSideEncryptionConfiguration>"
}

func TestUploadEncryptionHeaders(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		body       string
		sse, keyID string
	}{
		{"AES256", http.StatusOK, encryption("AES256", ""), "AES256", ""},
		{"aws:kms with its key", http.StatusOK, encryption("aws:kms", "the-key-id"), "aws:kms", "the-key-id"},
		{"aws:kms with the default key", http.StatusOK, encryption("aws:kms", ""), "aws:kms", ""},
		{"no rules", http.StatusOK, "<ServerSideEncryptionConfiguration/>", "", ""},
		{"access denied", http.StatusForbidden, awsfake.S3Error("AccessDenied", "Access Denied"), "", ""},
		{"another error", http.StatusBadRequest, awsfake.S3Error("Weird", "weird"), "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.s3OK()
			e.f.OnError("GetBucketEncryption", tc.status, tc.body)
			e.publish(t, e.simple(t), PublishOptions{AllowCrossAccount: true})
			puts := e.f.CallsTo("PutObject")
			if len(puts) != 1 {
				t.Fatalf("%d PutObject calls, want 1", len(puts))
			}
			h := puts[0].Header
			if got := h.Get("X-Amz-Server-Side-Encryption"); got != tc.sse {
				t.Errorf("encryption header = %q, want %q", got, tc.sse)
			}
			if got := h.Get("X-Amz-Server-Side-Encryption-Aws-Kms-Key-Id"); got != tc.keyID {
				t.Errorf("key header = %q, want %q", got, tc.keyID)
			}
			if got := h.Get("Content-Type"); got != "application/octet-stream" {
				t.Errorf("content type = %q", got)
			}
			if puts[0].Body != "FILE_CONTENTS" {
				t.Errorf("body = %q", puts[0].Body)
			}
		})
	}
}

func TestNoEncryptionHeaderWhenAccessDeniedSaysWhy(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.f.OnError("GetBucketEncryption", http.StatusForbidden, awsfake.S3Error("AccessDenied", "Access Denied"))
	e.publish(t, e.simple(t), PublishOptions{AllowCrossAccount: true})
	e.wantText(t, `debug: Could not read encryption settings of bucket 'some_bucket': uploading with default settings ("cdk bootstrap" to version 9 if your organization's policies prevent a successful upload or to get rid of this message).`)
}

func TestNoEncryptionHeaderWhenEncryptionSaysNoBucket(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.f.OnError("GetBucketEncryption", http.StatusNotFound, awsfake.S3Error("NoSuchBucket", "gone"))
	e.publish(t, e.simple(t), PublishOptions{AllowCrossAccount: true})
	e.wantText(t, "debug: No bucket named 'some_bucket'. Is account 11111 bootstrapped?")
	if h := e.f.CallsTo("PutObject")[0].Header.Get("X-Amz-Server-Side-Encryption"); h != "" {
		t.Errorf("encryption header = %q, want none", h)
	}
}

// TestDSSEBucketGetsItsHeader pins H.2-D6's fix: a bucket whose default is aws:kms:dsse gets aws:kms:dsse and its key ID, where upstream sends no encryption header.
func TestDSSEBucketGetsItsHeader(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.f.On("GetBucketEncryption", encryption("aws:kms:dsse", "the-key-id"))
	e.publish(t, e.simple(t), PublishOptions{AllowCrossAccount: true})
	h := e.f.CallsTo("PutObject")[0].Header
	if got, key := h.Get("X-Amz-Server-Side-Encryption"), h.Get("X-Amz-Server-Side-Encryption-Aws-Kms-Key-Id"); got != "aws:kms:dsse" || key != "the-key-id" {
		t.Errorf("encryption headers = %q and %q, want aws:kms:dsse and the-key-id", got, key)
	}
}

func TestSHA256Checksum(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.publish(t, e.simple(t), PublishOptions{AllowCrossAccount: true})
	h := e.f.CallsTo("PutObject")[0].Header
	sum := sha256.Sum256([]byte("FILE_CONTENTS"))
	if got, want := h.Get("X-Amz-Checksum-Sha256"), base64.StdEncoding.EncodeToString(sum[:]); got != want {
		t.Errorf("checksum = %q, want %q", got, want)
	}
	if got := h.Get("X-Amz-Sdk-Checksum-Algorithm"); got != "SHA256" {
		t.Errorf("checksum algorithm = %q, want SHA256", got)
	}
}

func TestContentTypes(t *testing.T) {
	if len(mimeTypes) == 0 {
		t.Skip("the content-type table is empty until ./walle upstream mime copies mime's type lists")
	}
	e := newEnv(t)
	e.s3OK()
	e.file(t, "plain_text.txt", "FILE_CONTENTS")
	e.file(t, "image.png", "FILE_CONTENTS")
	txt, png := dest(), dest()
	txt.ObjectKey, png.ObjectKey = "some_key.txt", "some_key.png"
	e.publish(t, e.entry("theTextAsset", cloudassembly.FileSource{Path: "plain_text.txt"}, txt), PublishOptions{AllowCrossAccount: true})
	e.publish(t, e.entry("theImageAsset", cloudassembly.FileSource{Path: "image.png"}, png), PublishOptions{AllowCrossAccount: true})
	for i, want := range []string{"text/plain", "image/png"} {
		if got := e.f.CallsTo("PutObject")[i].Header.Get("Content-Type"); got != want {
			t.Errorf("upload %d: content type %q, want %q", i, got, want)
		}
	}
}

func TestUploadWhenListReturnsNoKey(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.publish(t, e.simple(t), PublishOptions{AllowCrossAccount: true})
	puts := e.f.CallsTo("PutObject")
	if len(puts) != 1 {
		t.Fatalf("%d PutObject calls, want 1", len(puts))
	}
	awsfake.WantParams(t, puts[0], map[string]string{"Bucket": "some_bucket", "Key": "some_key"})
	if puts[0].Body != "FILE_CONTENTS" {
		t.Errorf("body = %q", puts[0].Body)
	}
}

func TestSuccessDoesNotLookUpTheAccount(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	en := e.simple(t)
	// Reaching the destination looks up the default account and assumes the role; nothing after it should ask STS.
	if _, err := e.p.access.ForDestination(t.Context(), en.Env, dest().AWSDestination); err != nil {
		t.Fatal(err)
	}
	before := len(e.f.CallsTo("GetCallerIdentity"))
	e.publish(t, en, PublishOptions{AllowCrossAccount: true})
	if after := len(e.f.CallsTo("GetCallerIdentity")); after != before {
		t.Errorf("%d GetCallerIdentity calls while publishing, want none", after-before)
	}
}

func TestAbsolutePath(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.file(t, "elsewhere/some_file", "FILE_CONTENTS")
	d := dest()
	d.BucketName = "some_other_bucket"
	en := e.entry("theAsset", cloudassembly.FileSource{Path: filepath.Join(e.dir, "elsewhere", "some_file")}, d)
	en.Dir = filepath.Join(e.dir, "cdk.out")
	e.publish(t, en, PublishOptions{AllowCrossAccount: true})
	if body := e.f.CallsTo("PutObject")[0].Body; body != "FILE_CONTENTS" {
		t.Errorf("body = %q", body)
	}
}

func TestMissingPath(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	err := e.p.Publish(t.Context(), e.entry("theAsset", cloudassembly.FileSource{Packaging: cloudassembly.FileAssetPackagingZipDirectory}, dest()), PublishOptions{AllowCrossAccount: true})
	wantPublishError(t, err, `'path' is expected in the File asset source, got: {"packaging":"zip"}`)
}

func TestDestinationRoleAndRegion(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	d := dest()
	d.Region = "eu-west-3"
	en := e.simple(t)
	en.Asset.(*cloudassembly.FileAssetEntry).Destination = d
	e.publish(t, en, PublishOptions{AllowCrossAccount: true})
	if r := e.f.AssumedRoles(); len(r) != 1 || r[0].RoleARN != role {
		t.Errorf("assumed roles = %+v, want %s", r, role)
	}
	auth := e.f.CallsTo("GetBucketLocation")[0].Header.Get("Authorization")
	if !strings.Contains(auth, "/eu-west-3/s3/") {
		t.Errorf("S3 calls are signed for %q, want the destination's region", auth)
	}
}

func TestNoAccessToBucket(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.f.OnError("GetBucketLocation", http.StatusForbidden, awsfake.S3Error("AccessDenied", "Access Denied"))
	err := e.p.Publish(t.Context(), e.simple(t), PublishOptions{AllowCrossAccount: true})
	wantPublishError(t, err, "Bucket named 'some_bucket' exists, but we dont have access to it.")
	e.wantText(t, "fail: Bucket named 'some_bucket' exists, but we dont have access to it.")
}

func TestNoSuchBucket(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.f.OnError("GetBucketLocation", http.StatusNotFound, awsfake.S3Error("NoSuchBucket", "The specified bucket does not exist"))
	err := e.p.Publish(t.Context(), e.simple(t), PublishOptions{AllowCrossAccount: true})
	wantPublishError(t, err, "No bucket named 'some_bucket'. Is account 11111 bootstrapped?")
}

func TestBucketCheckFailure(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.f.OnError("GetBucketLocation", http.StatusBadRequest, awsfake.S3Error("InvalidBucketName", "bad name"))
	err := e.p.Publish(t.Context(), e.simple(t), PublishOptions{AllowCrossAccount: true})
	wantPublishError(t, err, "bad name")
	e.wantText(t, "fail: bad name")
}

// someoneElsesBucket makes the bucket reachable, except with an expected owner, as another account's bucket is.
func someoneElsesBucket(f *awsfake.Server) {
	f.Handle("GetBucketLocation", func(c awsfake.Call) awsfake.Response {
		if c.Header.Get("X-Amz-Expected-Bucket-Owner") != "" {
			return awsfake.Response{Status: http.StatusForbidden, Body: awsfake.S3Error("AccessDenied", "Access Denied")}
		}
		return awsfake.Response{Status: http.StatusOK, Body: "<LocationConstraint/>"}
	})
}

func TestCrossAccountRefused(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.f.On("GetBucketLocation")
	someoneElsesBucket(e.f)
	err := e.p.Publish(t.Context(), e.simple(t), PublishOptions{})
	wantPublishError(t, err, "❗❗ UNEXPECTED BUCKET OWNER DETECTED ❗❗")
	wantPublishError(t, err, "S3 bucket some_bucket was\n              originally created in account 11111 as part")
	calls := e.f.CallsTo("GetBucketLocation")
	if len(calls) != 2 || calls[0].Header.Get("X-Amz-Expected-Bucket-Owner") != "" || calls[1].Header.Get("X-Amz-Expected-Bucket-Owner") != account {
		t.Errorf("GetBucketLocation calls = %+v, want one without an expected owner and one with %s", calls, account)
	}
	if n := len(e.f.CallsTo("PutObject")); n != 0 {
		t.Errorf("%d PutObject calls, want none", n)
	}
}

func TestCrossAccountAllowed(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.f.On("GetBucketLocation")
	someoneElsesBucket(e.f)
	e.publish(t, e.simple(t), PublishOptions{AllowCrossAccount: true})
	if n := len(e.f.CallsTo("PutObject")); n != 1 {
		t.Errorf("%d PutObject calls, want 1", n)
	}
}

func TestOwnershipCacheDoesNotLeakAllowedIntoForbidden(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.f.On("GetBucketLocation")
	someoneElsesBucket(e.f)
	e.file(t, "plain_text.txt", "FILE_CONTENTS")
	e.file(t, "image.png", "FILE_CONTENTS")
	txt, png := dest(), dest()
	txt.ObjectKey, png.ObjectKey = "some_key.txt", "some_key.png"
	e.publish(t, e.entry("theTextAsset", cloudassembly.FileSource{Path: "plain_text.txt"}, txt), PublishOptions{AllowCrossAccount: true})
	err := e.p.Publish(t.Context(), e.entry("theImageAsset", cloudassembly.FileSource{Path: "image.png"}, png), PublishOptions{})
	wantPublishError(t, err, "UNEXPECTED BUCKET OWNER DETECTED")
}

func TestOwnershipCachedPerBucketAndAccount(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	en := e.simple(t)
	e.publish(t, en, PublishOptions{})
	e.publish(t, en, PublishOptions{})
	if n := len(e.f.CallsTo("GetBucketLocation")); n != 2 {
		t.Errorf("%d GetBucketLocation calls, want 2, once without and once with the expected owner", n)
	}
}

// TestBucketOwnerAfterExpectedOwnerFindsNoBucket pins upstream's reading of a bucket that is found without an expected owner but not with one: only NO_ACCESS makes it someone else's.
func TestBucketOwnerAfterExpectedOwnerFindsNoBucket(t *testing.T) {
	e := newEnv(t)
	e.s3OK()
	e.f.On("GetBucketLocation", "<LocationConstraint/>")
	e.f.Then("GetBucketLocation", http.StatusNotFound, awsfake.S3Error("NoSuchBucket", "gone"))
	e.publish(t, e.simple(t), PublishOptions{})
	if n := len(e.f.CallsTo("PutObject")); n != 1 {
		t.Errorf("%d PutObject calls, want 1", n)
	}
}
