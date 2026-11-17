// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package iohost

import (
	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
)

// HotswapMode is how a hotswap deployment treats the changes it can't hotswap: upstream's hotswap mode, with its strings.
type HotswapMode string

// The hotswap modes.
const (
	// HotswapOnly skips the changes that can't be hotswapped, and hotswaps the rest: upstream's hotswap-only.
	HotswapOnly HotswapMode = "hotswap-only"

	// HotswapFallBack deploys the stack through CloudFormation instead when any change can't be hotswapped: upstream's fall-back.
	HotswapFallBack HotswapMode = "fall-back"
)

// HotswapDeploymentAttempt is the payload of the message that starts a hotswap deployment (CDK_TOOLKIT_I5400): upstream's HotswapDeploymentAttempt.
type HotswapDeploymentAttempt struct {
	// Stack is the stack being deployed.
	Stack *cloudassembly.Stack

	// Mode is the mode the hotswap deployment was started with.
	Mode HotswapMode
}

// HotswapDeploymentDetails is the payload of the message that reports a hotswap deployment's plan (CDK_TOOLKIT_I5401): upstream's HotswapDeploymentDetails.
type HotswapDeploymentDetails struct {
	// Stack is the stack being deployed.
	Stack *cloudassembly.Stack

	// Mode is the mode the hotswap deployment was started with.
	Mode HotswapMode

	// HotswappableChanges are the changes that can be hotswapped, nested stacks' first.
	HotswappableChanges []HotswappableChange

	// NonHotswappableChanges are the changes that can't, nested stacks' first.
	NonHotswappableChanges []NonHotswappableChange
}

// HotswapResult is the payload of the message that ends a hotswap deployment (CDK_TOOLKIT_I5410): upstream's HotswapResult.
type HotswapResult struct {
	SpanEnd
	HotswapDeploymentDetails

	// Hotswapped reports whether the changes were hotswapped: false when applying them failed, or when, in fall-back mode, some can't be and a full deployment may follow.
	Hotswapped bool

	// HotswapFallback reports that some changes can't be hotswapped in fall-back mode, so a full deployment is attempted instead.
	HotswapFallback bool

	// Err is the error applying the changes failed with, or nil; when it is set, Hotswapped is false.
	Err error
}

// HotswappableChange is a change that can be hotswapped, the payload of the messages that report applying it (CDK_TOOLKIT_I5402 and CDK_TOOLKIT_I5403): upstream's HotswappableChange.
type HotswappableChange struct {
	// Cause is the resource change the hotswap applies.
	Cause ResourceChange

	// Resources are the resources the hotswap updates.
	Resources []AffectedResource
}

// ResourceChange is a change to one resource of a stack's template: upstream's ResourceChange.
type ResourceChange struct {
	// LogicalID is the resource's logical ID.
	LogicalID string

	// OldValue and NewValue are the resource as deployed and as it will be.
	OldValue, NewValue *cfndiff.Object

	// PropertyUpdates are the properties that changed, in the template's order.
	PropertyUpdates *cfndiff.Collection[*cfndiff.Difference]

	// Metadata is the metadata of the construct that defines the resource, or nil when the cloud assembly has none for it.
	Metadata *cloudassembly.ResourceMetadata
}

// AffectedResource is a resource a hotswap updates: upstream's AffectedResource.
type AffectedResource struct {
	// LogicalID is the resource's logical ID.
	LogicalID string

	// ResourceType is the resource's CloudFormation type.
	ResourceType string

	// Description describes the resource for people; empty means none, so that messages name it by its type and physical name.
	Description string

	// PhysicalName is the resource's name as deployed, or empty when it isn't known.
	PhysicalName string

	// Metadata is the metadata of the construct that defines the resource, or nil when the cloud assembly has none for it.
	Metadata *cloudassembly.ResourceMetadata
}

// NonHotswappableReason is why a change can't be hotswapped: upstream's NonHotswappableReason, with its strings.
type NonHotswappableReason string

// The reasons a change can't be hotswapped.
const (
	// ReasonTags is a change to Tags only, which isn't hotswappable.
	ReasonTags NonHotswappableReason = "tags"

	// ReasonProperties is a change to properties that aren't hotswappable on the resource's type.
	ReasonProperties NonHotswappableReason = "properties"

	// ReasonOutput is a change to a stack output.
	ReasonOutput NonHotswappableReason = "output"

	// ReasonDependencyUnsupported is a change a resource depends on that isn't hotswappable.
	ReasonDependencyUnsupported NonHotswappableReason = "dependency-unsupported"

	// ReasonResourceUnsupported is a change to a resource whose type, or whose change, can't be hotswapped.
	ReasonResourceUnsupported NonHotswappableReason = "resource-unsupported"

	// ReasonResourceCreation is a resource the deployment creates.
	ReasonResourceCreation NonHotswappableReason = "resource-creation"

	// ReasonResourceDeletion is a resource the deployment deletes.
	ReasonResourceDeletion NonHotswappableReason = "resource-deletion"

	// ReasonResourceTypeChanged is a resource whose type changes.
	ReasonResourceTypeChanged NonHotswappableReason = "resource-type-changed"

	// ReasonNestedStackCreation is a nested stack the deployment creates.
	ReasonNestedStackCreation NonHotswappableReason = "nested-stack-creation"
)

// NonHotswappableChange is a change that can't be hotswapped: upstream's NonHotswappableChange.
type NonHotswappableChange struct {
	// Subject is what changed.
	Subject RejectionSubject

	// Reason is why the change can't be hotswapped.
	Reason NonHotswappableReason

	// Description says why for people, naming the change.
	Description string
}

// RejectionSubject is what a [NonHotswappableChange] changes: upstream's ResourceSubject or OutputSubject, told apart by Type.
type RejectionSubject struct {
	// Type is "Resource" or "Output".
	Type string

	// LogicalID is the resource's or output's logical ID.
	LogicalID string

	// ResourceType is the resource's CloudFormation type, and empty for an output.
	ResourceType string

	// RejectedProperties are the resource's properties whose changes are the cause, in the template's order, and nil for an output and for a resource created, deleted or whose type changed.
	RejectedProperties []string

	// Metadata is the metadata of the construct that defines the resource, or nil when the cloud assembly has none for it, as for a resource the deployment deletes.
	Metadata *cloudassembly.ResourceMetadata
}
