// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package stackevents reads a stack's CloudFormation events while an operation runs on it, as upstream's api/stack-events does: a [Poller] that reads them, nested stacks' included, a [Monitor] that sends them to the host as they arrive, and the resource errors that explain a failure.
//
// Deploy, destroy and rollback monitor stacks with it, and diagnosis reads its errors, which is why it isn't part of a deploy package (EG-2).
//
// The monitor polls in a goroutine of its own, waiting its polling interval after each poll so that polls never overlap, as upstream's setTimeout chain does (G.4-D2).
// [Monitor.Stop] waits for a poll in flight, then polls once more, under [context.WithoutCancel], so that the events that explain a failure are read even when the operation was cancelled (EG-5).
//
// Three of upstream's defects are fixed:
//
//   - the monitor fetches a hook's result with GetHookResult only when the hook failed, as upstream's comment intends, where upstream fetches it for every hook event (G.4-D4);
//   - the monitor's errors are returned by [Monitor.Stop], after its final poll, so that no caller diagnoses a failure from a list the final poll would have completed, as upstream's deploy, destroy and rollback do (G.4-D5);
//   - a poll that fails part way returns the events it read before the failure, with the error, where upstream drops them yet counts them as seen, so that they are never reported (G.4-D6).
//
// The CloudFormation client is an interface of the operations used, which *cloudformation.Client satisfies, so tests run real SDK clients against internal/awsfake.
package stackevents

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/smithy-go"
)

// CloudFormation is the part of the CloudFormation API the package uses.
type CloudFormation interface {
	DescribeStackEvents(ctx context.Context, in *cloudformation.DescribeStackEventsInput, opts ...func(*cloudformation.Options)) (*cloudformation.DescribeStackEventsOutput, error)
	GetHookResult(ctx context.Context, in *cloudformation.GetHookResultInput, opts ...func(*cloudformation.Options)) (*cloudformation.GetHookResultOutput, error)
}

// ResourceEvent is a stack event, and where it came from.
type ResourceEvent struct {
	// Event is the event, as CloudFormation reports it.
	Event types.StackEvent

	// ParentStackLogicalIDs are the logical IDs of the nested stacks the event's stack is in, outermost first, or nil for an event of the stack being polled.
	ParentStackLogicalIDs []string

	// IsRootStackEvent reports whether the event is about the polled stack itself, rather than one of its resources.
	IsRootStackEvent bool
}

// The resource type of a stack, and so of a nested stack's resource.
const stackType = "AWS::CloudFormation::Stack"

// isRootStackEvent reports whether e is about its stack itself: upstream's isRootStackEvent.
func isRootStackEvent(e types.StackEvent) bool {
	return aws.ToString(e.ResourceType) == stackType && aws.ToString(e.PhysicalResourceId) == aws.ToString(e.StackId)
}

// isErrorEvent reports whether e is a failure, or the start of a rollback: upstream's isErrorEvent.
func isErrorEvent(e types.StackEvent) bool {
	s := string(e.ResourceStatus)
	return strings.HasSuffix(s, "_FAILED") || s == "ROLLBACK_IN_PROGRESS" || s == "UPDATE_ROLLBACK_IN_PROGRESS"
}

// isCancellationEvent reports whether e is a resource that CloudFormation stopped waiting for because another failed: upstream's isCancellationEvent.
func isCancellationEvent(e types.StackEvent) bool {
	return strings.Contains(aws.ToString(e.ResourceStatusReason), "cancelled")
}

// isRegularResourceEvent reports whether e is about a resource that is not a stack: upstream's isRegularResourceEvent.
func isRegularResourceEvent(e types.StackEvent) bool {
	return aws.ToString(e.ResourceType) != stackType
}

// isStabilizingResourceEvent reports whether e is a resource that Express Mode reports complete while it is still settling: upstream's isStabilizingResourceEvent.
func isStabilizingResourceEvent(e types.StackEvent) bool {
	t := aws.ToString(e.ResourceType)
	return strings.HasSuffix(string(e.ResourceStatus), "_COMPLETE") && t != stackType && t != "AWS::CDK::Metadata" && e.ResourceStatusReason != nil && e.LogicalResourceId != nil
}

// timestamp returns e's time, or the zero time when it has none.
func timestamp(e types.StackEvent) time.Time {
	if e.Timestamp == nil {
		return time.Time{}
	}
	return *e.Timestamp
}

// stackName returns the stack name in a stack's ARN, or nameOrARN itself when it isn't an ARN: upstream's stackNameFromArn, which slices out what lies between the first and the last slash.
func stackName(nameOrARN string) string {
	if !strings.HasPrefix(nameOrARN, "arn:") {
		return nameOrARN
	}
	start := strings.Index(nameOrARN, "/") + 1
	end := strings.LastIndex(nameOrARN, "/")
	if end < 0 {
		end = len(nameOrARN) - 1 // JavaScript's slice counts a negative end from the end
	}
	if end < start {
		return ""
	}
	return nameOrARN[start:end]
}

// errorName returns the name JavaScript would give err: an AWS error's code, or "Error".
func errorName(err error) string {
	if e, ok := errors.AsType[smithy.APIError](err); ok {
		return e.ErrorCode()
	}
	return "Error"
}

// errorMessage returns err's message without its name: an AWS error's message, or err's text.
func errorMessage(err error) string {
	if e, ok := errors.AsType[smithy.APIError](err); ok {
		return e.ErrorMessage()
	}
	return err.Error()
}

// errorString returns err as JavaScript writes an error: its name, a colon and its message.
func errorString(err error) string {
	if e, ok := errors.AsType[smithy.APIError](err); ok {
		return e.ErrorCode() + ": " + e.ErrorMessage()
	}
	return err.Error()
}
