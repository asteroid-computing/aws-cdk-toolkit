// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

//go:build !windows

package console

import "os"

// enableVT reports whether f's terminal processes ANSI escapes, which terminals outside Windows always do.
func enableVT(*os.File) bool {
	return true
}
