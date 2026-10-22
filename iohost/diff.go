// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package iohost

import (
	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
)

// StackDiff is the payload of the message that reports one stack's diff (CDK_TOOLKIT_I4002), and an entry of the diff action's result: upstream's StackDiff, with its diffs as a tree rather than a map by name (J.6-D2).
type StackDiff struct {
	// StackDiffs are the stack's diff and its nested stacks', as shown.
	StackDiffs

	// Stack is the stack diffed.
	Stack *cloudassembly.Stack

	// NumStacksWithChanges is the number of stacks, the stack and its nested stacks, whose shown diff isn't empty.
	NumStacksWithChanges int

	// NumStacksWithSecurityChanges is the number of stacks, the stack and its nested stacks, whose diff changes permissions.
	NumStacksWithSecurityChanges int

	// PermissionChanges is what the diff does to permissions, the most severe of the stack's and its nested stacks'.
	// It comes from the diffs before they were filtered for display, as upstream computes it (J.6-D5), so a host that recomputes it from the diffs here may get another answer.
	PermissionChanges cfndiff.PermissionChange

	// FormattedDiff is the diff as text.
	FormattedDiff FormattedDiff
}

// StackDiffs are a stack's diff and its nested stacks', as they were shown: filtered for display unless the diff was strict, so without the AWS::CDK::Metadata resource, the CheckBootstrapVersion rule, or changes that are likely mangled characters (J.6-D4, J.6-D5).
//
// The diffs are Go values: cfndiff's collections have no JSON encoding yet, so a diff encoded as JSON holds no entries in its collections (#76).
type StackDiffs struct {
	// Diff is the stack's own diff.
	Diff *cfndiff.TemplateDiff

	// Nested are the diffs of the stack's nested stacks, in the order its template lists them.
	Nested []NestedStackDiff
}

// NestedStackDiff is a nested stack's diff, and its own nested stacks'.
type NestedStackDiff struct {
	// LogicalID is the nested stack's logical ID in its parent's template.
	LogicalID string

	// PhysicalName is the deployed nested stack's name, or empty when it isn't deployed.
	PhysicalName string

	// StackDiffs are the nested stack's diff and its own nested stacks'.
	StackDiffs
}

// FormattedDiff is a stack's diff as text, without colour (J.6-D11): upstream's FormattedDiff.
type FormattedDiff struct {
	// Diff is the stack's diff, and its nested stacks', as text.
	Diff string

	// Security is the stack's security diff, and its nested stacks', as text, or empty when the diff doesn't change permissions.
	// Upstream fills it with the stack's whole diff, which fixes an upstream defect (J.6-D10).
	Security string
}

// DiffResult is the payload of the message that ends the diff action (CDK_TOOLKIT_I4001): upstream's DiffResult, with the stacks' diffs as a tree (J.6-D2).
type DiffResult struct {
	SpanEnd

	// NumStacksWithChanges is the number of stacks, nested stacks included, whose shown diff isn't empty.
	NumStacksWithChanges int

	// NumStacksWithSecurityChanges is the number of stacks, nested stacks included, whose diff changes permissions.
	NumStacksWithSecurityChanges int

	// Stacks are the selected stacks' diffs, in the order they were selected.
	Stacks []StackDiff
}
