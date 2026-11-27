// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package iohost

import "time"

// CloudWatchLogMonitorControlEvent is the payload of the messages that start and stop the monitoring of CloudWatch Logs log groups (CDK_TOOLKIT_I5032 and CDK_TOOLKIT_I5034).
type CloudWatchLogMonitorControlEvent struct {
	// Monitor identifies the monitor, so that a host can tell apart the events of monitors that run at once.
	// It is empty when a monitor that was not running is stopped.
	Monitor string

	// LogGroupNames are the names of the log groups monitored.
	LogGroupNames []string
}

// CloudWatchLogEvent is the payload of a message reporting one CloudWatch Logs event (CDK_TOOLKIT_I5033).
type CloudWatchLogEvent struct {
	// Message is the event's message, as CloudWatch Logs returns it.
	Message string

	// LogGroupName is the name of the log group the event belongs to.
	LogGroupName string

	// Timestamp is when the event occurred.
	Timestamp time.Time
}
