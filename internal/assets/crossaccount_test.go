// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package assets

import (
	"errors"
	"testing"
)

// toolkitStack is a fake [ToolkitStack]; an empty bucket means no BucketName output.
type toolkitStack struct {
	found      bool
	version    int
	versionErr error
	bucket     string
}

func (s toolkitStack) Found() bool { return s.found }

func (s toolkitStack) BucketName() (string, error) {
	if s.bucket == "" {
		return "", errors.New("no BucketName output")
	}
	return s.bucket, nil
}

func (s toolkitStack) Version() (int, error) { return s.version, s.versionErr }

// The tests of upstream's checks.test.ts for determineAllowCrossAccountAssetPublishing, and the cases its getBootstrapStackInfo tests reach.
func TestAllowCrossAccount(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stack toolkitStack
		want  bool
	}{
		{"no staging bucket", toolkitStack{found: true, version: 1}, true},
		{"bucket output that is a dash", toolkitStack{found: true, version: 1, bucket: "-"}, true},
		{"bucket output that is a star", toolkitStack{found: true, version: 1, bucket: "*"}, true},
		{"bucket output that is dashes", toolkitStack{found: true, version: 1, bucket: "---"}, true},
		{"bucket output that ends badly", toolkitStack{found: true, version: 1, bucket: "bucket-"}, true},
		{"bucket output that starts badly", toolkitStack{found: true, version: 1, bucket: "Bucket"}, true},
		{"version 21", toolkitStack{found: true, version: 21, bucket: "some-bucket"}, true},
		{"version 22", toolkitStack{found: true, version: 22, bucket: "some-bucket"}, true},
		{"no toolkit stack", toolkitStack{}, true},
		{"no version output", toolkitStack{found: true, bucket: "some-bucket"}, true},
		{"unreadable version", toolkitStack{found: true, versionErr: errors.New("Invalid BootstrapVersion value: x"), bucket: "some-bucket"}, true},
		{"version 20", toolkitStack{found: true, version: 20, bucket: "some-bucket"}, false},
		{"version 1 with a one-letter bucket", toolkitStack{found: true, version: 1, bucket: "b"}, false},
	} {
		if got := AllowCrossAccount(tc.stack); got != tc.want {
			t.Errorf("%s: AllowCrossAccount = %v, want %v", tc.name, got, tc.want)
		}
	}
}
