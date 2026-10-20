// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

//go:build windows

package synth

import (
	"context"
	"os/exec"
	"strconv"
	"syscall"
)

// shellCommand returns a command that runs commandLine with cmd.exe, as Node's spawn with shell: true does: %ComSpec% /d /s /c "commandLine".
// Cancelling ctx kills the whole process tree, not only the shell.
func shellCommand(ctx context.Context, commandLine string, env map[string]string) *exec.Cmd {
	shell := env["ComSpec"]
	if shell == "" {
		shell = "cmd.exe"
	}
	cmd := exec.CommandContext(ctx, shell)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine:    syscall.EscapeArg(shell) + ` /d /s /c "` + commandLine + `"`,
		HideWindow: true,
	}
	cmd.Cancel = func() error {
		if err := exec.Command("taskkill", "/t", "/f", "/pid", strconv.Itoa(cmd.Process.Pid)).Run(); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	return cmd
}
