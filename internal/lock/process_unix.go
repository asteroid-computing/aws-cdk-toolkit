// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

//go:build unix

package lock

import (
	"errors"
	"syscall"
)

// processExists reports whether a process with the given PID exists.
// Signal 0 checks without signalling: ESRCH means there is no such process, and EPERM means there is one we may not signal, such as another user's.
func processExists(pid int) bool {
	err := syscall.Kill(pid, 0)
	return !errors.Is(err, syscall.ESRCH)
}
