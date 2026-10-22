// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfnstack

import (
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
)

// StackStatus is a stack's status and the reason CloudFormation gives for it: upstream's StackStatus.
type StackStatus struct {
	// Name is the status, such as "UPDATE_COMPLETE", or "NOT_FOUND" for a stack that doesn't exist.
	Name string

	// Reason is CloudFormation's reason for the status, if any.
	Reason string
}

// StatusNotFound is the Name of the status of a stack that doesn't exist.
const StatusNotFound = "NOT_FOUND"

// IsCreationFailure reports whether the stack's creation failed and was rolled back, or failed to roll back.
func (s StackStatus) IsCreationFailure() bool {
	return s.Name == "ROLLBACK_COMPLETE" || s.Name == "ROLLBACK_FAILED"
}

// IsDeleted reports whether the stack is being, or has been, deleted, successfully or not.
func (s StackStatus) IsDeleted() bool {
	return strings.HasPrefix(s.Name, "DELETE_")
}

// IsFailure reports whether the stack's last operation failed.
func (s StackStatus) IsFailure() bool {
	return strings.HasSuffix(s.Name, "FAILED")
}

// IsInProgress reports whether an operation on the stack is in progress; REVIEW_IN_PROGRESS, a created change set not yet executed, isn't.
func (s StackStatus) IsInProgress() bool {
	return strings.HasSuffix(s.Name, "_IN_PROGRESS") && !s.IsReviewInProgress()
}

// IsReviewInProgress reports whether the stack is REVIEW_IN_PROGRESS: created by a change set that hasn't been executed.
func (s StackStatus) IsReviewInProgress() bool {
	return s.Name == "REVIEW_IN_PROGRESS"
}

// IsNotFound reports whether the stack doesn't exist.
func (s StackStatus) IsNotFound() bool {
	return s.Name == StatusNotFound
}

// IsDeploySuccess reports whether the stack's last create, update or import succeeded.
func (s StackStatus) IsDeploySuccess() bool {
	return s.Name == "CREATE_COMPLETE" || s.Name == "UPDATE_COMPLETE" || s.Name == "IMPORT_COMPLETE"
}

// IsRollbackSuccess reports whether the stack's last rollback succeeded.
func (s StackStatus) IsRollbackSuccess() bool {
	return s.Name == "ROLLBACK_COMPLETE" || s.Name == "UPDATE_ROLLBACK_COMPLETE"
}

// RollbackChoice returns how the stack can be rolled back from its status, as after a deployment with rollback disabled.
func (s StackStatus) RollbackChoice() RollbackChoice {
	switch s.Name {
	case "CREATE_FAILED", "UPDATE_FAILED":
		return RollbackStart
	case "UPDATE_ROLLBACK_FAILED":
		return RollbackContinueUpdate
	case "ROLLBACK_FAILED":
		return RollbackFailed
	}
	return RollbackNone
}

// IsRollbackable reports whether the stack can be rolled back from its status: whether its RollbackChoice is RollbackStart or RollbackContinueUpdate.
func (s StackStatus) IsRollbackable() bool {
	c := s.RollbackChoice()
	return c == RollbackStart || c == RollbackContinueUpdate
}

// String returns the status, followed by its reason in parentheses when there is one.
func (s StackStatus) String() string {
	if s.Reason == "" {
		return s.Name
	}
	return s.Name + " (" + s.Reason + ")"
}

// RollbackChoice is how a stack can be rolled back from its status: upstream's RollbackChoice.
type RollbackChoice int

const (
	// RollbackNone means the stack's status calls for no rollback.
	RollbackNone RollbackChoice = iota

	// RollbackStart means a rollback can be started, with RollbackStack.
	RollbackStart

	// RollbackContinueUpdate means a failed update rollback can be continued, with ContinueUpdateRollback.
	RollbackContinueUpdate

	// RollbackFailed means the stack's creation and its rollback both failed; it can't be recovered other than by recreating it.
	RollbackFailed
)

// Status returns the stack's status, or one named [StatusNotFound] when the stack doesn't exist.
func (s *Stack) Status() StackStatus {
	if !s.Exists() {
		return StackStatus{Name: StatusNotFound, Reason: "Stack not found during lookup"}
	}
	return StackStatus{Name: string(s.stack.StackStatus), Reason: aws.ToString(s.stack.StackStatusReason)}
}
