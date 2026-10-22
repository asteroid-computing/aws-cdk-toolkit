// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package console_test

import (
	"context"
	"os"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost/console"
)

// A NonInteractive answers every request with its default and says so.
func ExampleNonInteractive() {
	h := &console.NonInteractive{Stdout: os.Stdout, Stderr: os.Stdout}
	ctx := context.Background()
	h.Notify(ctx, iohost.Message{Level: iohost.LevelInfo, Text: "MyStack: deploying... [1/1]"})
	h.Request(ctx, iohost.ToolkitI5060.Req("Do you wish to deploy these changes?", iohost.DeployConfirmationRequest{}))
	// Output:
	// MyStack: deploying... [1/1]
	// Do you wish to deploy these changes? (auto-confirmed)
}

// gated refuses security-sensitive deployments that nobody approved, and otherwise behaves like the NonInteractive it wraps.
type gated struct {
	*console.NonInteractive
}

func (g gated) Request(ctx context.Context, req iohost.Request) (any, error) {
	if iohost.ToolkitI5060.Is(req.Message) {
		req.Text += " (denied: approval required)"
		return false, g.Notify(ctx, req.Message)
	}
	return g.NonInteractive.Request(ctx, req)
}

// A program that must not approve security-sensitive changes unattended answers that request itself, here by wrapping NonInteractive.
func ExampleNonInteractive_gatingApprovals() {
	h := gated{&console.NonInteractive{Stdout: os.Stdout, Stderr: os.Stdout}}
	h.Request(context.Background(), iohost.ToolkitI5060.Req("Do you wish to deploy these changes?", iohost.DeployConfirmationRequest{}))
	// Output:
	// Do you wish to deploy these changes? (denied: approval required)
}
