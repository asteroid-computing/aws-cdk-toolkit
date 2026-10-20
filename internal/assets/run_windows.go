// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

//go:build windows

package assets

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// command returns the command for argv; cancelling ctx kills its whole process tree, not only the process itself.
func command(ctx context.Context, argv []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Cancel = func() error {
		if err := exec.Command("taskkill", "/t", "/f", "/pid", strconv.Itoa(cmd.Process.Pid)).Run(); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	return cmd
}

// signalName describes how a process ended; Windows has no signals.
func signalName(s *os.ProcessState) string {
	return s.String()
}

// isEPERM reports whether err is the error Node calls EPERM, which libuv makes of ERROR_ACCESS_DENIED.
func isEPERM(err error) bool {
	return errors.Is(err, syscall.ERROR_ACCESS_DENIED)
}
