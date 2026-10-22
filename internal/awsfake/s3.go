// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package awsfake

import (
	"encoding/xml"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// The fake recognizes S3's REST-XML calls, path style, as the SDK sends them, by method and query (Epic H's EH-4).
// A call's Params are its query parameters, with Bucket and Key from the path; its headers, such as x-amz-expected-bucket-owner or x-amz-checksum-sha256, are in Header, and an upload's content is its Body.
// Answers are canned, as for every other service: S3 bodies are XML, and errors are [S3Error] bodies.

// s3Call returns the operation and parameters of an S3 call.
// The SDK names most operations in the x-id parameter; the others are told apart by their method and query.
// A call the fake doesn't know is named "S3 <method>", so that the test fails on it as on any unexpected call.
func s3Call(r *http.Request) (string, url.Values) {
	q := r.URL.Query()
	params := url.Values{}
	for k, v := range q {
		params[k] = v
	}
	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	params.Set("Bucket", bucket)
	if key != "" {
		params.Set("Key", key)
	}
	op := q.Get("x-id")
	switch {
	case op != "":
	case r.Method == http.MethodGet && key == "" && q.Get("list-type") == "2":
		op = "ListObjectsV2"
	case r.Method == http.MethodGet && key == "" && q.Has("location"):
		op = "GetBucketLocation"
	case r.Method == http.MethodGet && key == "" && q.Has("encryption"):
		op = "GetBucketEncryption"
	case r.Method == http.MethodPost && q.Has("uploads"):
		op = "CreateMultipartUpload"
	case r.Method == http.MethodPost && q.Has("uploadId"):
		op = "CompleteMultipartUpload"
	case r.Method == http.MethodGet && key != "" && q.Has("tagging"):
		op = "GetObjectTagging"
	case r.Method == http.MethodPut && key != "" && q.Has("tagging"):
		op = "PutObjectTagging"
	case r.Method == http.MethodDelete && key != "" && q.Has("tagging"):
		op = "DeleteObjectTagging"
	default:
		op = "S3 " + r.Method
	}
	return op, params
}

// S3Error returns the body of an S3 error, which the SDK reads as an API error with code and message.
// Pass it to [Server.OnError] or [Server.Then] with the status S3 gives the error, such as 404 for NoSuchBucket or 403 for AccessDenied.
func S3Error(code, message string) string {
	b, err := xml.Marshal(struct {
		XMLName xml.Name `xml:"Error"`
		Code    string
		Message string
	}{Code: code, Message: message})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// S3Object is an object in a [ListObjectsV2Response].
type S3Object struct {
	Key string

	// Size is the object's size; nil leaves it out, as upstream's tests sometimes do.
	Size *int64

	// LastModified is when the object was last written; nil leaves it out.
	LastModified *time.Time
}

// ListObjectsV2Response returns the body of a ListObjectsV2 answer listing objects.
func ListObjectsV2Response(objects ...S3Object) string {
	return ListObjectsV2Page("", objects...)
}

// ListObjectsV2Page returns the body of a ListObjectsV2 answer listing objects as one page of several when next, the next page's continuation token, isn't empty.
func ListObjectsV2Page(next string, objects ...S3Object) string {
	type content struct {
		Key          string
		Size         *int64 `xml:",omitempty"`
		LastModified string `xml:",omitempty"`
	}
	out := struct {
		XMLName               xml.Name `xml:"ListBucketResult"`
		KeyCount              int
		IsTruncated           bool
		NextContinuationToken string `xml:",omitempty"`
		Contents              []content
	}{KeyCount: len(objects), IsTruncated: next != "", NextContinuationToken: next}
	for _, o := range objects {
		c := content{Key: o.Key, Size: o.Size}
		if o.LastModified != nil {
			c.LastModified = o.LastModified.UTC().Format("2006-01-02T15:04:05.000Z")
		}
		out.Contents = append(out.Contents, c)
	}
	return XMLBody(out)
}

// S3Tag is one of an object's tags.
type S3Tag struct {
	Key   string
	Value string
}

// s3Tagging is an object's tag set as XML, in a GetObjectTagging answer and a PutObjectTagging request alike.
type s3Tagging struct {
	XMLName xml.Name `xml:"Tagging"`
	TagSet  struct {
		Tag []S3Tag
	}
}

// GetObjectTaggingResponse returns the body of a GetObjectTagging answer giving an object's tags.
func GetObjectTaggingResponse(tags ...S3Tag) string {
	var out s3Tagging
	out.TagSet.Tag = tags
	return XMLBody(out)
}

// S3TagSet returns the tag set a PutObjectTagging call's body holds, in its order.
func S3TagSet(body string) ([]S3Tag, error) {
	var in s3Tagging
	if err := xml.Unmarshal([]byte(body), &in); err != nil {
		return nil, err
	}
	return in.TagSet.Tag, nil
}
