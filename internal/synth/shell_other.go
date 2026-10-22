// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

//go:build !unix && !windows

package synth

import (
	"context"
	"os/exec"
)

// shellCommand returns a command that runs commandLine with /bin/sh.
func shellCommand(ctx context.Context, commandLine string, _ map[string]string) *exec.Cmd {
	return exec.CommandContext(ctx, "/bin/sh", "-c", commandLine)
}
