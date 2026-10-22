// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package iohost_test

import (
	"log/slog"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

func TestLevelString(t *testing.T) {
	tests := []struct {
		level iohost.Level
		want  string
	}{
		{iohost.LevelTrace, "trace"},
		{iohost.LevelDebug, "debug"},
		{iohost.LevelInfo, "info"},
		{iohost.LevelWarn, "warn"},
		{iohost.LevelResult, "result"},
		{iohost.LevelError, "error"},
		{iohost.Level(3), "Level(3)"},
	}
	for _, tt := range tests {
		if got := tt.level.String(); got != tt.want {
			t.Errorf("Level(%d).String() = %q, want %q", int(tt.level), got, tt.want)
		}
	}
}

// TestLevelOrder checks upstream's order, from the most to the least verbose.
func TestLevelOrder(t *testing.T) {
	order := []iohost.Level{iohost.LevelTrace, iohost.LevelDebug, iohost.LevelInfo, iohost.LevelWarn, iohost.LevelResult, iohost.LevelError}
	for i := 1; i < len(order); i++ {
		if order[i-1] >= order[i] {
			t.Errorf("%v >= %v, want it lower", order[i-1], order[i])
		}
	}
}

func TestLevelLinesUpWithSlog(t *testing.T) {
	tests := []struct {
		level iohost.Level
		want  slog.Level
	}{
		{iohost.LevelDebug, slog.LevelDebug},
		{iohost.LevelInfo, slog.LevelInfo},
		{iohost.LevelWarn, slog.LevelWarn},
		{iohost.LevelError, slog.LevelError},
	}
	for _, tt := range tests {
		if got := slog.Level(tt.level); got != tt.want {
			t.Errorf("slog.Level(%v) = %v, want %v", tt.level, got, tt.want)
		}
	}
	var zero iohost.Level
	if zero != iohost.LevelInfo {
		t.Errorf("zero Level = %v, want info", zero)
	}
}
