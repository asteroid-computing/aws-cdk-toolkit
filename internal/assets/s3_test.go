// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package assets

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

func TestPartSize(t *testing.T) {
	// S3 refuses parts under 5 MiB, except the last, and uploads of more than 10,000 parts.
	if minPartSize != 5*1024*1024 || maxParts != 10000 {
		t.Fatalf("minPartSize = %d, maxParts = %d, want S3's limits, 5 MiB and 10000", minPartSize, maxParts)
	}
	for _, tc := range []struct{ size, want int64 }{
		{0, minPartSize},
		{minPartSize + 1, minPartSize},
		{minPartSize * maxParts, minPartSize},
		{minPartSize*maxParts + 1, minPartSize + 1},
		{100 << 30, (100<<30 + maxParts - 1) / maxParts},
	} {
		if got := partSize(tc.size); got != tc.want {
			t.Errorf("partSize(%d) = %d, want %d", tc.size, got, tc.want)
		}
	}
}

// multipartFake answers a multipart upload's calls, each part with an ETag naming its number.
func multipartFake(t *testing.T) *awsfake.Server {
	f := awsfake.New(t)
	f.On("CreateMultipartUpload", "<InitiateMultipartUploadResult><Bucket>b</Bucket><Key>k</Key><UploadId>up-1</UploadId></InitiateMultipartUploadResult>")
	f.Handle("UploadPart", func(c awsfake.Call) awsfake.Response {
		return awsfake.Response{Status: http.StatusOK, Header: http.Header{"Etag": {`"etag-` + c.Params.Get("partNumber") + `"`}}}
	})
	f.On("CompleteMultipartUpload", "<CompleteMultipartUploadResult><Bucket>b</Bucket><Key>k</Key></CompleteMultipartUploadResult>")
	f.On("AbortMultipartUpload", "")
	return f
}

// bigFile writes a file of size bytes, each byte its offset modulo 251, and returns its path and content.
func bigFile(t *testing.T, size int) (string, []byte) {
	t.Helper()
	b := make([]byte, size)
	for i := range b {
		b[i] = byte(i % 251)
	}
	p := filepath.Join(t.TempDir(), "big")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p, b
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return base64.StdEncoding.EncodeToString(s[:])
}

func TestUploadMultipart(t *testing.T) {
	f := multipartFake(t)
	path, data := bigFile(t, minPartSize+1)
	client := s3.NewFromConfig(f.ConfigFor(region))
	err := upload(t.Context(), client, uploadInput{bucket: "b", key: "k", path: path, contentType: "application/zip", encryption: bucketEncryption{kind: encryptionKMS, kmsKeyID: "key"}})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(f.CallsTo("PutObject")); n != 0 {
		t.Errorf("%d PutObject calls, want none", n)
	}
	create := f.CallsTo("CreateMultipartUpload")
	if len(create) != 1 {
		t.Fatalf("%d CreateMultipartUpload calls, want 1", len(create))
	}
	for h, want := range map[string]string{"Content-Type": "application/zip", "X-Amz-Checksum-Algorithm": "SHA256", "X-Amz-Server-Side-Encryption": "aws:kms", "X-Amz-Server-Side-Encryption-Aws-Kms-Key-Id": "key"} {
		if got := create[0].Header.Get(h); got != want {
			t.Errorf("CreateMultipartUpload header %s = %q, want %q", h, got, want)
		}
	}

	parts := f.CallsTo("UploadPart")
	if len(parts) != 2 {
		t.Fatalf("%d UploadPart calls, want 2", len(parts))
	}
	chunks := map[string][]byte{"1": data[:minPartSize], "2": data[minPartSize:]}
	for _, p := range parts {
		n := p.Params.Get("partNumber")
		awsfake.WantParams(t, p, map[string]string{"uploadId": "up-1", "Bucket": "b", "Key": "k"})
		if !bytes.Equal([]byte(p.Body), chunks[n]) {
			t.Errorf("part %s has %d bytes, want %d", n, len(p.Body), len(chunks[n]))
		}
		if got, want := p.Header.Get("X-Amz-Checksum-Sha256"), sha(chunks[n]); got != want {
			t.Errorf("part %s checksum = %q, want %q", n, got, want)
		}
	}

	complete := f.CallsTo("CompleteMultipartUpload")
	if len(complete) != 1 {
		t.Fatalf("%d CompleteMultipartUpload calls, want 1", len(complete))
	}
	var body struct {
		Parts []struct {
			ETag           string
			PartNumber     int
			ChecksumSHA256 string
		} `xml:"Part"`
	}
	if err := xml.Unmarshal([]byte(complete[0].Body), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Parts) != 2 {
		t.Fatalf("completion lists %d parts, want 2: %s", len(body.Parts), complete[0].Body)
	}
	for i, p := range body.Parts {
		n := strconv.Itoa(i + 1)
		if p.PartNumber != i+1 || p.ETag != `"etag-`+n+`"` || p.ChecksumSHA256 != sha(chunks[n]) {
			t.Errorf("completion part %d = %+v", i+1, p)
		}
	}
	if n := len(f.CallsTo("AbortMultipartUpload")); n != 0 {
		t.Errorf("%d AbortMultipartUpload calls, want none", n)
	}
}

func TestUploadAtPartSizeIsOnePut(t *testing.T) {
	f := multipartFake(t)
	f.On("PutObject", "")
	path, _ := bigFile(t, minPartSize)
	if err := upload(t.Context(), s3.NewFromConfig(f.ConfigFor(region)), uploadInput{bucket: "b", key: "k", path: path, contentType: "x/y"}); err != nil {
		t.Fatal(err)
	}
	if n := len(f.CallsTo("PutObject")); n != 1 {
		t.Errorf("%d PutObject calls, want 1", n)
	}
	if n := len(f.CallsTo("CreateMultipartUpload")); n != 0 {
		t.Errorf("%d CreateMultipartUpload calls, want none", n)
	}
}

func TestUploadPartFailureAborts(t *testing.T) {
	f := multipartFake(t)
	f.OnError("UploadPart", http.StatusForbidden, awsfake.S3Error("AccessDenied", "no parts for you"))
	path, _ := bigFile(t, 3*minPartSize+1)
	err := upload(t.Context(), s3.NewFromConfig(f.ConfigFor(region)), uploadInput{bucket: "b", key: "k", path: path})
	if errorText(err) != "no parts for you" {
		t.Errorf("error = %v, want the part's", err)
	}
	if n := len(f.CallsTo("CompleteMultipartUpload")); n != 0 {
		t.Errorf("%d CompleteMultipartUpload calls, want none", n)
	}
	abort := f.CallsTo("AbortMultipartUpload")
	if len(abort) != 1 {
		t.Fatalf("%d AbortMultipartUpload calls, want 1", len(abort))
	}
	awsfake.WantParams(t, abort[0], map[string]string{"uploadId": "up-1", "Bucket": "b", "Key": "k"})
}

func TestUploadCompleteFailureAborts(t *testing.T) {
	f := multipartFake(t)
	f.OnError("CompleteMultipartUpload", http.StatusBadRequest, awsfake.S3Error("InvalidPart", "bad part"))
	path, _ := bigFile(t, minPartSize+1)
	if err := upload(t.Context(), s3.NewFromConfig(f.ConfigFor(region)), uploadInput{bucket: "b", key: "k", path: path}); errorText(err) != "bad part" {
		t.Errorf("error = %v, want the completion's", err)
	}
	if n := len(f.CallsTo("AbortMultipartUpload")); n != 1 {
		t.Errorf("%d AbortMultipartUpload calls, want 1", n)
	}
}

// A cancelled upload is aborted all the same, as cleanup (G.10).
func TestUploadCancelledAborts(t *testing.T) {
	f := multipartFake(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.Handle("UploadPart", func(awsfake.Call) awsfake.Response {
		cancel()
		return awsfake.Response{Status: http.StatusOK}
	})
	path, _ := bigFile(t, minPartSize+1)
	if err := upload(ctx, s3.NewFromConfig(f.ConfigFor(region)), uploadInput{bucket: "b", key: "k", path: path}); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want the cancellation", err)
	}
	if n := len(f.CallsTo("CompleteMultipartUpload")); n != 0 {
		t.Errorf("%d CompleteMultipartUpload calls, want none", n)
	}
	if n := len(f.CallsTo("AbortMultipartUpload")); n != 1 {
		t.Errorf("%d AbortMultipartUpload calls, want 1, made under a context that isn't cancelled", n)
	}
}

func TestUploadCreateFailure(t *testing.T) {
	f := multipartFake(t)
	f.OnError("CreateMultipartUpload", http.StatusForbidden, awsfake.S3Error("AccessDenied", "no uploads"))
	path, _ := bigFile(t, minPartSize+1)
	if err := upload(t.Context(), s3.NewFromConfig(f.ConfigFor(region)), uploadInput{bucket: "b", key: "k", path: path}); errorText(err) != "no uploads" {
		t.Errorf("error = %v", err)
	}
	if n := len(f.CallsTo("AbortMultipartUpload")) + len(f.CallsTo("UploadPart")); n != 0 {
		t.Errorf("%d calls after the failed creation, want none", n)
	}
}

func TestUploadMissingFile(t *testing.T) {
	f := awsfake.New(t)
	err := upload(t.Context(), s3.NewFromConfig(f.ConfigFor(region)), uploadInput{bucket: "b", key: "k", path: filepath.Join(t.TempDir(), "missing")})
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("error = %v, want the file's absence", err)
	}
}

func TestEncryptionFor(t *testing.T) {
	for _, tc := range []struct {
		algorithm string
		want      bucketEncryption
	}{
		{"AES256", bucketEncryption{kind: encryptionAES256}},
		{"aws:kms", bucketEncryption{kind: encryptionKMS, kmsKeyID: "k"}},
		// H.2-D6: upstream recognizes neither this algorithm nor any other.
		{"aws:kms:dsse", bucketEncryption{kind: encryptionKMSDSSE, kmsKeyID: "k"}},
		{"", bucketEncryption{kind: encryptionNone}},
	} {
		if got := encryptionFor(types.ServerSideEncryption(tc.algorithm), "k"); got != tc.want {
			t.Errorf("encryptionFor(%q) = %+v, want %+v", tc.algorithm, got, tc.want)
		}
	}
}
