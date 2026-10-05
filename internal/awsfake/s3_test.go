package awsfake

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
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
