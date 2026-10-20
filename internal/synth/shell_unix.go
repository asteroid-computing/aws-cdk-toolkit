// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

//go:build unix

package synth

import (
	"context"
	"os/exec"
	"syscall"
)

// shellCommand returns a command that runs commandLine with /bin/sh, as Node's spawn with shell: true does.
// The app runs in a process group of its own, so that cancelling ctx kills everything it started, not only the shell.
func shellCommand(ctx context.Context, commandLine string, _ map[string]string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", commandLine)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return cmd
}
