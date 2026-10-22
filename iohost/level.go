// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package iohost

import "strconv"

// Level is a message's recommended level.
//
// Levels are ordered from the most to the least verbose, and a host that shows messages at one level also shows every level above it: compare them with >=.
// The values line up with [log/slog]'s levels, so slog.Level(l) is the natural slog level for l, and the zero value is LevelInfo, the usual threshold.
type Level int

const (
	// LevelTrace is detail for debugging the toolkit itself.
	LevelTrace Level = -8

	// LevelDebug is detail for debugging a deployment.
	LevelDebug Level = -4

	// LevelInfo is ordinary progress.
	LevelInfo Level = 0

	// LevelWarn is a problem that doesn't stop the action.
	LevelWarn Level = 4

	// LevelResult is the output an action exists to produce, such as a synthesized template or a list of stacks.
	LevelResult Level = 6

	// LevelError is a failure.
	LevelError Level = 8
)

// String returns upstream's name for the level, such as "info", or "Level(n)" for a value that is not one of the constants.
func (l Level) String() string {
	switch l {
	case LevelTrace:
		return "trace"
	case LevelDebug:
		return "debug"
	case LevelInfo:
		return "info"
	case LevelWarn:
		return "warn"
	case LevelResult:
		return "result"
	case LevelError:
		return "error"
	}
	return "Level(" + strconv.Itoa(int(l)) + ")"
}
