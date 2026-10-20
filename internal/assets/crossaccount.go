// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package assets

import (
	"regexp"
)

// ToolkitStack is the toolkit stack of an environment, which [AllowCrossAccount] reads; *bootstrap.ToolkitInfo satisfies it.
type ToolkitStack interface {
	// Found reports whether the environment has a toolkit stack.
	Found() bool

	// BucketName returns the name of the stack's staging bucket, from its BucketName output.
	BucketName() (string, error)

	// Version returns the stack's bootstrap version, from its BootstrapVersion output, or 0 when it has none.
	Version() (int, error)
}

// crossAccountVersion is the first bootstrap version whose file-publishing role refuses other accounts' buckets itself (aws/aws-cdk#30823).
const crossAccountVersion = 21

// bucketStart and bucketEnd match the start and end of a staging bucket's name, a lower-case letter or a digit, unlike the placeholders, such as "-", that a customized template leaves in the output.
var (
	bucketStart = regexp.MustCompile(`^[a-z0-9]`)
	bucketEnd   = regexp.MustCompile(`[a-z0-9]$`)
)

// AllowCrossAccount reports whether assets may be published to a bucket another account owns, in the environment whose toolkit stack t is: upstream's determineAllowCrossAccountAssetPublishing.
// The caller reads the toolkit stack, so that this package needn't import bootstrap, and caches the answer per environment, as upstream does.
//
// Publishing to another account's bucket is forbidden only when the toolkit stack has a staging bucket and a bootstrap version below 21, from which the file-publishing role refuses it itself.
// It is allowed when there is no staging bucket, an intentionally cross-account setup, and when the toolkit stack, its version or its bucket can't be read, as upstream fails open: organizations that make their own bootstrap resources leave nothing to check.
// A version of 0, which bootstrap.ToolkitInfo reads for a stack with no BootstrapVersion output, and which no real bootstrap version is, counts as unreadable, as upstream's missing output does.
//
// Upstream sends two debug messages when it fails open; this sends none.
func AllowCrossAccount(t ToolkitStack) bool {
	if !t.Found() {
		return true
	}
	version, err := t.Version()
	if err != nil || version == 0 {
		return true
	}
	bucket, err := t.BucketName()
	if err != nil || !hasStagingBucket(bucket) {
		return true
	}
	return version >= crossAccountVersion
}

// hasStagingBucket reports whether bucket, the BucketName output, looks like a bucket's name: it starts and ends with a lower-case letter or a digit.
func hasStagingBucket(bucket string) bool {
	return bucketStart.MatchString(bucket) && bucketEnd.MatchString(bucket)
}
