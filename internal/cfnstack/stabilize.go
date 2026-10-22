// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfnstack

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
)

// DefaultPollingInterval is how long [Stabilize] waits between reads of a stack's status when its options don't say.
const DefaultPollingInterval = 5 * time.Second

// staleReviewReads is how many times [Stabilize] reads REVIEW_IN_PROGRESS again, after a change set was executed and before any other status has been seen, before it believes it.
const staleReviewReads = 3

// StabilizeOptions are the options for [Stabilize].
type StabilizeOptions struct {
	// PollingInterval is how long to wait between reads of the stack's status; zero means DefaultPollingInterval.
	PollingInterval time.Duration

	// ChangeSetExecuted says a change set has been executed against the stack.
	// REVIEW_IN_PROGRESS is a status the stack should then have left, so reading it back means DescribeStacks served a status from before the execution, and Stabilize keeps waiting rather than fail a deployment that is still running.
	ChangeSetExecuted bool

	// LeftStatus is the status the stack had when an operation was started on it, such as UPDATE_FAILED for a rollback (G.7-D2).
	// Read back before any operation has been seen in progress, it may be a status from before the operation, so it is believed only after three more reads.
	// Read after an operation was in progress, it is the operation's outcome, as when a continued rollback fails again, and is believed at once.
	LeftStatus string
}

// Stabilize waits until no operation is in progress on the named stack, and returns it, or nil when the stack doesn't exist or has been deleted: upstream's stabilizeStack.
//
// After its first read it asks for the stack by its ARN, so that a stack another operation creates under the same name isn't mistaken for it.
// A stack that is REVIEW_IN_PROGRESS is stable, unless opts.ChangeSetExecuted says it should have left that status: then the read is stale once an operation has been seen in progress, and before that it is believed after three more reads, because nothing moves an unexecuted change set on its own.
//
// It waits as long as CloudFormation takes, as upstream does; ctx bounds the wait, and when ctx is done it returns an error that wraps ctx's error and names the stack and the last status read, since the operation goes on in CloudFormation (G.10-D1).
func Stabilize(ctx context.Context, io *iohelper.Helper, cfn CloudFormation, nameOrARN string, opts StabilizeOptions) (*Stack, error) {
	interval := opts.PollingInterval
	if interval == 0 {
		interval = DefaultPollingInterval
	}
	name := nameFromStackARN(nameOrARN)
	if err := io.Debugf(ctx, "Waiting for stack %s to finish creating or updating...", name); err != nil {
		return nil, err
	}
	target := nameOrARN
	sawInProgress := false
	leadingReviewReads, leadingLeftReads := 0, 0
	lastSeen := ""
	for {
		s, err := Lookup(ctx, cfn, target, false)
		if err != nil {
			if ctx.Err() != nil {
				return nil, cancelled(ctx, name, lastSeen)
			}
			return nil, err
		}
		if !s.Exists() {
			return nil, io.Debugf(ctx, "Stack %s does not exist", name)
		}
		// DescribeStacks keeps answering for a deleted stack when asked by its ARN, as it is from the second read on, so a deleted stack is reported as gone rather than as stable.
		status := s.Status()
		lastSeen = status.Name
		if status.Name == "DELETE_COMPLETE" {
			return nil, io.Debugf(ctx, "Stack %s has been deleted", name)
		}
		target, _ = s.StackID()

		stable := true
		switch {
		case status.IsInProgress():
			sawInProgress = true
			stable = false
			err = io.Debugf(ctx, "Stack %s has an ongoing operation in progress and is not stable (%s)", name, status)
		case status.IsReviewInProgress() && opts.ChangeSetExecuted && sawInProgress:
			// CloudFormation never moves a stack back into REVIEW_IN_PROGRESS, so after an operation was seen in progress this read is stale.
			stable = false
			err = io.Debugf(ctx, "Stack %s reported REVIEW_IN_PROGRESS after an operation was in progress; treating as a stale read and polling again (%s)", name, status)
		case status.IsReviewInProgress() && opts.ChangeSetExecuted && leadingReviewReads < staleReviewReads:
			// Before any other status has been seen, this is either the same stale read or an execution that never started.
			leadingReviewReads++
			stable = false
			err = io.Debugf(ctx, "Stack %s reported REVIEW_IN_PROGRESS, which may be a stale read; polling again (%s)", name, status)
		case opts.LeftStatus != "" && status.Name == opts.LeftStatus && !sawInProgress && leadingLeftReads < staleReviewReads:
			leadingLeftReads++
			stable = false
			err = io.Debugf(ctx, "Stack %s reported %s, the status it had before the operation, which may be a stale read; polling again", name, status)
		case status.IsReviewInProgress():
			// A creation interrupted before its change set was executed; waiting would never end, so the stack is treated as stable.
			err = io.Debugf(ctx, "Stack %s is in REVIEW_IN_PROGRESS state. Considering this is a stable status (%s)", name, status)
		}
		if err != nil {
			return nil, err
		}
		if stable {
			return s, nil
		}

		t := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, cancelled(ctx, name, lastSeen)
		case <-t.C:
		}
	}
}

// cancelled returns the error for a wait on the named stack that ctx cut short, saying the status last read, or that none was.
func cancelled(ctx context.Context, name, lastSeen string) error {
	if lastSeen == "" {
		lastSeen = "not yet read"
	} else {
		lastSeen = "last seen " + lastSeen
	}
	return fmt.Errorf("stopped waiting for stack %s, %s; any operation in progress continues in CloudFormation: %w", name, lastSeen, ctx.Err())
}

// WaitForDeploy waits for the named stack after a change set or a create or update was executed, and returns it, or nil when it doesn't exist or has been deleted: upstream's waitForStackDeploy.
//
// It fails with a [cdkerr.Error] of Kind [cdkerr.KindDeployment] when the deployment didn't succeed: DeploymentCode "StackCreationFailed" when the stack's creation failed, and "StackDeployFailed" otherwise.
// The error names the stack, not its ARN.
func WaitForDeploy(ctx context.Context, io *iohelper.Helper, cfn CloudFormation, nameOrARN string, interval time.Duration) (*Stack, error) {
	s, err := Stabilize(ctx, io, cfn, nameOrARN, StabilizeOptions{PollingInterval: interval, ChangeSetExecuted: true})
	if err != nil || s == nil {
		return nil, err
	}
	name := nameFromStackARN(nameOrARN)
	status := s.Status()
	switch {
	case status.IsCreationFailure():
		return nil, deploymentError(fmt.Sprintf("The stack named %s failed creation, it may need to be manually deleted from the AWS console: %s", name, status), "StackCreationFailed")
	case !status.IsDeploySuccess():
		return nil, deploymentError(fmt.Sprintf("The stack named %s failed to deploy: %s", name, status), "StackDeployFailed")
	}
	return s, nil
}

// WaitForDelete waits for the named stack after its deletion was requested, and returns nil once it is deleted or doesn't exist, or the stack when it stabilized without being deleted: upstream's waitForStackDelete.
//
// It fails with a [cdkerr.Error] of Code "StackDeleteFailed" when the stack is in a failed state.
func WaitForDelete(ctx context.Context, io *iohelper.Helper, cfn CloudFormation, nameOrARN string, interval time.Duration) (*Stack, error) {
	s, err := Stabilize(ctx, io, cfn, nameOrARN, StabilizeOptions{PollingInterval: interval})
	if err != nil || s == nil {
		return nil, err
	}
	status := s.Status()
	switch {
	case status.IsFailure():
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "StackDeleteFailed", Msg: fmt.Sprintf("The stack named %s is in a failed state. You may need to delete it from the AWS console : %s", nameFromStackARN(nameOrARN), status)}
	case status.IsDeleted():
		return nil, nil
	}
	return s, nil
}

func deploymentError(msg, code string) error {
	return &cdkerr.Error{Kind: cdkerr.KindDeployment, Code: "DeploymentError", Msg: msg, DeploymentCode: code}
}

// nameFromStackARN returns the stack name in a stack's ARN, or nameOrARN itself when it isn't an ARN: upstream's stackNameFromArn.
func nameFromStackARN(nameOrARN string) string {
	if !strings.HasPrefix(nameOrARN, "arn:") {
		return nameOrARN
	}
	return nameFromARN(nameOrARN)
}
