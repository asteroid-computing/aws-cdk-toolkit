// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package assets

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"slices"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// emptyZipSize is the size of an empty zip file, the largest object the existence check counts as missing.
const emptyZipSize = 22

// objectExists reports whether bucket has key, as upstream's objectExists checks: with ListObjectsV2 and the key as the prefix, never HeadObject, whose negative cache made a GET after a PUT fail in CloudFormation (aws/aws-cdk#6430).
// The key, if it is there, is listed first, since S3 lists keys in binary order.
// An object of 22 bytes or less, the size of an empty zip, counts as missing, whatever the asset's packaging, as upstream counts it, so that an empty zip some tool made is replaced (H.2-D5).
func objectExists(ctx context.Context, client *s3.Client, bucket, key string) (bool, error) {
	out, err := client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String(key), MaxKeys: aws.Int32(1)})
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(out.Contents, func(o types.Object) bool {
		return aws.ToString(o.Key) == key && (o.Size == nil || *o.Size > emptyZipSize)
	}), nil
}

// ownership is whose a bucket is, as far as the publishing credentials can tell: upstream's BucketOwnership.
type ownership int

const (
	ownershipDoesNotExist ownership = iota
	ownershipMine
	ownershipNoAccess
	ownershipSomeoneElses // someone else's, and the publishing credentials can reach it
)

// bucketOwnership returns whose bucket is, as upstream's BucketInformation.bucketOwnership finds out, cached per bucket and expected account.
// expectedAccount is the account the bucket must belong to, or empty for any.
// A bucket reachable without an expected owner but not with one is someone else's.
func (p *Publisher) bucketOwnership(ctx context.Context, client *s3.Client, bucket, expectedAccount string) (ownership, error) {
	return p.ownerships.get(bucket+":"+expectedAccount, func() (ownership, error) {
		anyAccount, err := bucketOwner(ctx, client, bucket, "")
		if err != nil || anyAccount != ownershipMine || expectedAccount == "" {
			return anyAccount, err
		}
		expected, err := bucketOwner(ctx, client, bucket, expectedAccount)
		if err != nil {
			return 0, err
		}
		if expected == ownershipNoAccess {
			return ownershipSomeoneElses, nil
		}
		return ownershipMine, nil
	})
}

// bucketOwner asks S3 for bucket's location, with account as the expected owner unless it is empty, and reports what the answer says about its owner.
func bucketOwner(ctx context.Context, client *s3.Client, bucket, account string) (ownership, error) {
	in := &s3.GetBucketLocationInput{Bucket: aws.String(bucket)}
	if account != "" {
		in.ExpectedBucketOwner = aws.String(account)
	}
	_, err := client.GetBucketLocation(ctx, in)
	switch errorCode(err) {
	case "":
		if err != nil {
			return 0, err
		}
		return ownershipMine, nil
	case "NoSuchBucket":
		return ownershipDoesNotExist, nil
	case "AccessDenied", "AllAccessDisabled":
		return ownershipNoAccess, nil
	}
	return 0, err
}

// errorCode returns err's AWS error code, or "" when it has none.
func errorCode(err error) string {
	if e, ok := errors.AsType[smithy.APIError](err); ok {
		return e.ErrorCode()
	}
	return ""
}

// encryptionKind is a bucket's default encryption, as far as uploads must declare it: upstream's BucketEncryption.
type encryptionKind int

const (
	encryptionNone encryptionKind = iota
	encryptionAES256
	encryptionKMS
	encryptionKMSDSSE
	encryptionAccessDenied
	encryptionDoesNotExist
)

type bucketEncryption struct {
	kind     encryptionKind
	kmsKeyID string // for encryptionKMS and encryptionKMSDSSE, which may be empty for the account's default key
}

// bucketEncryption returns bucket's default encryption, read once per bucket, as upstream's BucketInformation.bucketEncryption reads it: the first rule only, and no encryption when the read fails for any reason but those upstream tells apart.
func (p *Publisher) bucketEncryption(ctx context.Context, client *s3.Client, bucket string) (bucketEncryption, error) {
	return p.encryptions.get(bucket, func() (bucketEncryption, error) {
		out, err := client.GetBucketEncryption(ctx, &s3.GetBucketEncryptionInput{Bucket: aws.String(bucket)})
		if err != nil {
			// A done context isn't the bucket's answer, and isn't cached as one.
			if ctx.Err() != nil {
				return bucketEncryption{}, ctx.Err()
			}
			switch errorCode(err) {
			case "NoSuchBucket":
				return bucketEncryption{kind: encryptionDoesNotExist}, nil
			case "AccessDenied", "AllAccessDisabled":
				return bucketEncryption{kind: encryptionAccessDenied}, nil
			}
			return bucketEncryption{kind: encryptionNone}, nil
		}
		if c := out.ServerSideEncryptionConfiguration; c != nil && len(c.Rules) > 0 {
			if d := c.Rules[0].ApplyServerSideEncryptionByDefault; d != nil {
				return encryptionFor(d.SSEAlgorithm, aws.ToString(d.KMSMasterKeyID)), nil
			}
		}
		return bucketEncryption{kind: encryptionNone}, nil
	})
}

// encryptionFor returns the encryption uploads must declare for a bucket whose default rule applies algorithm, with keyID.
//
// A bucket whose default is aws:kms:dsse gets aws:kms:dsse with its key ID, which fixes an upstream defect (H.2-D6, #63): upstream recognizes only AES256 and aws:kms, so such a bucket gets no header, and an SCP that denies uploads without one denies the upload.
func encryptionFor(algorithm types.ServerSideEncryption, keyID string) bucketEncryption {
	switch algorithm {
	case types.ServerSideEncryptionAes256:
		return bucketEncryption{kind: encryptionAES256}
	case types.ServerSideEncryptionAwsKms:
		return bucketEncryption{kind: encryptionKMS, kmsKeyID: keyID}
	case types.ServerSideEncryptionAwsKmsDsse:
		return bucketEncryption{kind: encryptionKMSDSSE, kmsKeyID: keyID}
	}
	return bucketEncryption{kind: encryptionNone}
}

// headers returns the server-side encryption parameters an upload declares for e; the key ID is sent only for aws:kms and aws:kms:dsse, without which S3 would use the account's default key.
func (e bucketEncryption) headers() (types.ServerSideEncryption, *string) {
	var key *string
	if e.kmsKeyID != "" {
		key = aws.String(e.kmsKeyID)
	}
	switch e.kind {
	case encryptionAES256:
		return types.ServerSideEncryptionAes256, nil
	case encryptionKMS:
		return types.ServerSideEncryptionAwsKms, key
	case encryptionKMSDSSE:
		return types.ServerSideEncryptionAwsKmsDsse, key
	}
	return "", nil
}

// The upload's numbers, which are the port's own: lib-storage's, which upstream uploads with, weren't read, and change only the form of the object's ETag (H.2-D2).
const (
	minPartSize     = 5 << 20 // S3's smallest part, and the largest file sent with one PutObject
	maxParts        = 10000   // S3's most parts
	partConcurrency = 4
)

// uploadInput is what upload sends.
type uploadInput struct {
	bucket, key string
	path        string
	contentType string
	encryption  bucketEncryption
}

// upload uploads the file at in.path to in.bucket and in.key, with its content type, a SHA-256 checksum and the bucket's encryption headers, as upstream's upload through lib-storage does (H.2-D2).
// A file of up to 5 MiB is sent with one PutObject; a larger one in parts, at most 4 at a time.
// A failed multipart upload is aborted, even when ctx is done, as cleanup (G.10).
// An upload's error is returned as it is, as upstream's is, whose S3UploadFailed wrapper never sees one.
func upload(ctx context.Context, client *s3.Client, in uploadInput) error {
	f, err := os.Open(in.path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	sse, keyID := in.encryption.headers()
	size := info.Size()
	if size <= minPartSize {
		_, err := client.PutObject(ctx, &s3.PutObjectInput{
			Bucket:               aws.String(in.bucket),
			Key:                  aws.String(in.key),
			Body:                 f,
			ContentType:          aws.String(in.contentType),
			ChecksumAlgorithm:    types.ChecksumAlgorithmSha256,
			ServerSideEncryption: sse,
			SSEKMSKeyId:          keyID,
		})
		return err
	}

	created, err := client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket:               aws.String(in.bucket),
		Key:                  aws.String(in.key),
		ContentType:          aws.String(in.contentType),
		ChecksumAlgorithm:    types.ChecksumAlgorithmSha256,
		ServerSideEncryption: sse,
		SSEKMSKeyId:          keyID,
	})
	if err != nil {
		return err
	}
	parts, err := uploadParts(ctx, client, f, size, in.bucket, in.key, created.UploadId)
	if err == nil {
		_, err = client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
			Bucket:          aws.String(in.bucket),
			Key:             aws.String(in.key),
			UploadId:        created.UploadId,
			MultipartUpload: &types.CompletedMultipartUpload{Parts: parts},
		})
	}
	if err != nil {
		// The parts of an upload whose abort fails too are deleted by the staging bucket's lifecycle rule after a day.
		_, _ = client.AbortMultipartUpload(context.WithoutCancel(ctx), &s3.AbortMultipartUploadInput{Bucket: aws.String(in.bucket), Key: aws.String(in.key), UploadId: created.UploadId})
		return err
	}
	return nil
}

// partSize returns the size of each part of a file of size bytes: 5 MiB, or more when that would take more than 10,000 parts.
func partSize(size int64) int64 {
	return max(minPartSize, (size+maxParts-1)/maxParts)
}

// uploadParts uploads f, of size bytes, in parts, at most [partConcurrency] at a time, and returns the parts in order; after a failure no new part starts.
func uploadParts(ctx context.Context, client *s3.Client, f *os.File, size int64, bucket, key string, uploadID *string) ([]types.CompletedPart, error) {
	n := partSize(size)
	count := int((size + n - 1) / n)
	parts := make([]types.CompletedPart, count)
	var (
		mu    sync.Mutex
		first error
		wg    sync.WaitGroup
		sem   = make(chan struct{}, partConcurrency)
	)
	failed := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return first != nil
	}
	for i := range count {
		sem <- struct{}{}
		if failed() {
			<-sem
			break
		}
		wg.Go(func() {
			defer func() { <-sem }()
			part, err := uploadPart(ctx, client, f, int64(i)*n, min(n, size-int64(i)*n), int32(i+1), bucket, key, uploadID)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if first == nil {
					first = err
				}
				return
			}
			parts[i] = part
		})
	}
	wg.Wait()
	return parts, first
}

// uploadPart uploads the length bytes of f at offset as part number, with its SHA-256 checksum, which the completion repeats.
func uploadPart(ctx context.Context, client *s3.Client, f *os.File, offset, length int64, number int32, bucket, key string, uploadID *string) (types.CompletedPart, error) {
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(f, offset, length)); err != nil {
		return types.CompletedPart{}, err
	}
	sum := aws.String(base64.StdEncoding.EncodeToString(h.Sum(nil)))
	out, err := client.UploadPart(ctx, &s3.UploadPartInput{
		Bucket:            aws.String(bucket),
		Key:               aws.String(key),
		UploadId:          uploadID,
		PartNumber:        aws.Int32(number),
		Body:              io.NewSectionReader(f, offset, length),
		ChecksumAlgorithm: types.ChecksumAlgorithmSha256,
		ChecksumSHA256:    sum,
	})
	if err != nil {
		return types.CompletedPart{}, err
	}
	return types.CompletedPart{ETag: out.ETag, PartNumber: aws.Int32(number), ChecksumSHA256: sum}, nil
}
