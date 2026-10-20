// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package awsfake

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

func TestS3Call(t *testing.T) {
	for _, tc := range []struct {
		method, target, op, bucket, key string
	}{
		{"GET", "/b?list-type=2&prefix=k", "ListObjectsV2", "b", ""},
		{"GET", "/b?location=", "GetBucketLocation", "b", ""},
		{"GET", "/b?encryption=", "GetBucketEncryption", "b", ""},
		{"PUT", "/b/cdk/Stack/k.yml?x-id=PutObject", "PutObject", "b", "cdk/Stack/k.yml"},
		{"POST", "/b/k?uploads=", "CreateMultipartUpload", "b", "k"},
		{"PUT", "/b/k?partNumber=1&uploadId=u&x-id=UploadPart", "UploadPart", "b", "k"},
		{"POST", "/b/k?uploadId=u", "CompleteMultipartUpload", "b", "k"},
		{"DELETE", "/b/k?uploadId=u&x-id=AbortMultipartUpload", "AbortMultipartUpload", "b", "k"},
		{"GET", "/b/k?tagging=", "GetObjectTagging", "b", "k"},
		{"PUT", "/b/k?tagging=", "PutObjectTagging", "b", "k"},
		{"DELETE", "/b/k?tagging=", "DeleteObjectTagging", "b", "k"},
		{"GET", "/b?tagging=", "S3 GET", "b", ""},
		{"HEAD", "/b/k", "S3 HEAD", "b", "k"},
		{"GET", "/b/k?location=", "S3 GET", "b", "k"},
	} {
		op, params := s3Call(httptest.NewRequest(tc.method, tc.target, nil))
		if op != tc.op || params.Get("Bucket") != tc.bucket || params.Get("Key") != tc.key {
			t.Errorf("%s %s = %s, %v, want %s on %s/%s", tc.method, tc.target, op, params, tc.op, tc.bucket, tc.key)
		}
	}
}

func TestS3ThroughTheSDK(t *testing.T) {
	f := New(t)
	f.On("ListObjectsV2", ListObjectsV2Response(S3Object{Key: "k", Size: aws.Int64(7)}, S3Object{Key: "k2"}))
	f.OnError("GetBucketLocation", http.StatusNotFound, S3Error("NoSuchBucket", "The specified bucket does not exist"))
	c := s3.NewFromConfig(f.ConfigFor("eu-west-1"))

	out, err := c.ListObjectsV2(t.Context(), &s3.ListObjectsV2Input{Bucket: aws.String("b"), Prefix: aws.String("k")})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Contents) != 2 || aws.ToString(out.Contents[0].Key) != "k" || aws.ToInt64(out.Contents[0].Size) != 7 || out.Contents[1].Size != nil {
		t.Errorf("contents = %+v", out.Contents)
	}
	WantParams(t, f.CallsTo("ListObjectsV2")[0], map[string]string{"Bucket": "b", "prefix": "k"})

	_, err = c.GetBucketLocation(t.Context(), &s3.GetBucketLocationInput{Bucket: aws.String("b")})
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != "NoSuchBucket" || !strings.Contains(apiErr.ErrorMessage(), "does not exist") {
		t.Errorf("error = %v, want NoSuchBucket", err)
	}
}

func TestS3ListingPagesThroughTheSDK(t *testing.T) {
	f := New(t)
	modified := time.Date(2000, 1, 2, 3, 4, 5, 6_000_000, time.UTC)
	f.On("ListObjectsV2", ListObjectsV2Page("token", S3Object{Key: "k", LastModified: &modified}), ListObjectsV2Response())
	c := s3.NewFromConfig(f.ConfigFor("eu-west-1"))

	first, err := c.ListObjectsV2(t.Context(), &s3.ListObjectsV2Input{Bucket: aws.String("b")})
	if err != nil {
		t.Fatal(err)
	}
	if aws.ToString(first.NextContinuationToken) != "token" || !aws.ToBool(first.IsTruncated) || aws.ToInt32(first.KeyCount) != 1 || !first.Contents[0].LastModified.Equal(modified) {
		t.Errorf("first page = token %q, truncated %v, count %d, contents %+v", aws.ToString(first.NextContinuationToken), aws.ToBool(first.IsTruncated), aws.ToInt32(first.KeyCount), first.Contents)
	}
	last, err := c.ListObjectsV2(t.Context(), &s3.ListObjectsV2Input{Bucket: aws.String("b"), ContinuationToken: first.NextContinuationToken})
	if err != nil {
		t.Fatal(err)
	}
	if last.NextContinuationToken != nil || aws.ToBool(last.IsTruncated) || aws.ToInt32(last.KeyCount) != 0 || len(last.Contents) != 0 {
		t.Errorf("last page = %+v, want an empty final page", last)
	}
	WantParams(t, f.CallsTo("ListObjectsV2")[1], map[string]string{"continuation-token": "token"})
}

func TestS3TaggingThroughTheSDK(t *testing.T) {
	f := New(t)
	f.On("GetObjectTagging", GetObjectTaggingResponse(S3Tag{"a", "1"}, S3Tag{"b", ""}))
	f.On("PutObjectTagging", "<Tagging/>")
	f.On("DeleteObjectTagging", "")
	c := s3.NewFromConfig(f.ConfigFor("eu-west-1"))

	got, err := c.GetObjectTagging(t.Context(), &s3.GetObjectTaggingInput{Bucket: aws.String("b"), Key: aws.String("k.zip")})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.TagSet) != 2 || aws.ToString(got.TagSet[0].Key) != "a" || aws.ToString(got.TagSet[0].Value) != "1" || aws.ToString(got.TagSet[1].Key) != "b" || aws.ToString(got.TagSet[1].Value) != "" {
		t.Errorf("tag set = %+v", got.TagSet)
	}
	put := []types.Tag{{Key: aws.String("x:y"), Value: aws.String("1 2")}, {Key: aws.String("z"), Value: aws.String("")}}
	if _, err := c.PutObjectTagging(t.Context(), &s3.PutObjectTaggingInput{Bucket: aws.String("b"), Key: aws.String("k.zip"), Tagging: &types.Tagging{TagSet: put}}); err != nil {
		t.Fatal(err)
	}
	sent, err := S3TagSet(f.CallsTo("PutObjectTagging")[0].Body)
	if err != nil || len(sent) != 2 || sent[0] != (S3Tag{"x:y", "1 2"}) || sent[1] != (S3Tag{"z", ""}) {
		t.Errorf("S3TagSet = %+v, %v", sent, err)
	}
	if _, err := c.DeleteObjectTagging(t.Context(), &s3.DeleteObjectTaggingInput{Bucket: aws.String("b"), Key: aws.String("k.zip")}); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"GetObjectTagging", "PutObjectTagging", "DeleteObjectTagging"} {
		WantParams(t, f.CallsTo(op)[0], map[string]string{"Bucket": "b", "Key": "k.zip"})
	}
	if _, err := S3TagSet("not xml"); err == nil {
		t.Error("S3TagSet(not xml) error = nil, want one")
	}
}
