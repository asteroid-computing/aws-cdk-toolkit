// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

//go:build !unix && !windows

package lock

// processExists reports that every process exists, on platforms where this package cannot tell, so no lock is ever taken for stale.
func processExists(int) bool {
	return true
}
