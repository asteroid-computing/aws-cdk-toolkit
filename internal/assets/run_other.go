// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

//go:build !unix && !windows

package assets

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// command returns the command for argv.
func command(ctx context.Context, argv []string) *exec.Cmd {
	return exec.CommandContext(ctx, argv[0], argv[1:]...)
}

// signalName describes how a process ended.
func signalName(s *os.ProcessState) string {
	return s.String()
}

// isEPERM reports whether err is the error Node calls EPERM.
func isEPERM(err error) bool {
	return errors.Is(err, syscall.EPERM)
}
