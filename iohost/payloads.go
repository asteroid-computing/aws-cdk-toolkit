// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package iohost

import (
	"encoding/json/jsontext"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
)

// SpanEnd is the payload of a message that reports how long something took, most often the message that ends an operation.
// It is upstream's Duration payload, together with the counters upstream adds to it at the end of an operation.
// Payloads of other messages that end an operation embed it.
type SpanEnd struct {
	// Duration is how long the operation took.
	Duration time.Duration

	// Counters are the counts the operation kept, such as the number of stacks it synthesized, keyed by upstream's names.
	// It is nil when the operation counted nothing.
	Counters map[string]int
}

// SetSpanEnd replaces e with v.
// The toolkit calls it, through the payload types that embed SpanEnd, to fill in the duration and counters when an operation ends.
func (e *SpanEnd) SetSpanEnd(v SpanEnd) {
	*e = v
}

// Operation is the payload of a message that reports an operation that took time and may have failed, such as synthesis.
type Operation struct {
	SpanEnd

	// Err is the failure, or nil if the operation succeeded.
	Err error
}

// MissingContext is the payload of the messages that report a round of context lookups (CDK_ASSEMBLY_I0240 and CDK_ASSEMBLY_I0241).
type MissingContext struct {
	// MissingKeys are the keys of the context the app is missing.
	MissingKeys []string
}

// UpdatedContext is the payload of the message that reports the context lookups found (CDK_ASSEMBLY_I0042).
type UpdatedContext struct {
	// Context holds the values found, by key; a lookup that failed holds a transient error value.
	Context map[string]jsontext.Value
}

// ContextProviderMessageSource is the payload of a message a context provider sends (CDK_ASSEMBLY_I0300 and CDK_ASSEMBLY_I0301).
type ContextProviderMessageSource struct {
	// Provider names the context provider, such as "vpc-provider", or "plugin:<name>" for a plugin.
	Provider string
}

// ErrorPayload is the payload of a message that reports an error the toolkit is about to return, such as an incompatible cloud assembly (CDK_ASSEMBLY_E1111).
type ErrorPayload struct {
	// Err is the error.
	Err error
}

// ConfirmationRequest is the payload of a request to confirm an action, such as destroying stacks (CDK_TOOLKIT_I7010) or rolling back during a deployment (CDK_TOOLKIT_I5050).
type ConfirmationRequest struct {
	// Motivation is why the action needs confirming, which a host may show the person it asks.
	Motivation string

	// Concurrency is the number of operations in progress, when there is more than one, in which case a host may decide that asking is too confusing; zero means there are none.
	Concurrency int
}

// StackDestroy is the payload of the message that starts destroying stacks (CDK_TOOLKIT_I7101).
type StackDestroy struct {
	// Stacks are the stacks to destroy.
	Stacks []*cloudassembly.Stack
}

// StackDestroyProgress is the payload of the message that starts destroying one stack (CDK_TOOLKIT_I7100).
type StackDestroyProgress struct {
	// Total is the number of stacks being destroyed, and Current this one's place among them, from 1, counted as each starts.
	Total   int
	Current int

	// Stack is the stack being destroyed.
	Stack *cloudassembly.Stack
}

// StackDeployProgress is the payload of the message that starts deploying one stack (CDK_TOOLKIT_I5100): upstream's StackDeployProgress.
type StackDeployProgress struct {
	// Total is the number of stacks selected, and Current this one's place among them, from 1, in the order they were selected.
	Total   int
	Current int

	// Stack is the stack being deployed.
	Stack *cloudassembly.Stack
}

// DeployConfirmationRequest is the payload of the request to confirm a stack's deployment (CDK_TOOLKIT_I5060): upstream's DeployConfirmationRequest, with its diffs as a tree rather than a map by name, and the change set.
type DeployConfirmationRequest struct {
	ConfirmationRequest

	// PermissionChangeType is what the deployment does to permissions, the most severe of the stack's and its nested stacks'.
	PermissionChangeType cfndiff.PermissionChange

	// TemplateDiffs are the stack's diff and its nested stacks', as the question shows them.
	TemplateDiffs StackDiffs

	// DestructiveChanges are the changes in TemplateDiffs that replace, delete or orphan an existing resource, the stack's own then its nested stacks', as [StackDiff]'s are; it is nil when there are none.
	DestructiveChanges []DestructiveChange

	// ChangeSet is the change set the deployment will execute, as CloudFormation described it, with every page of its changes; it is nil for a direct deployment, which has none.
	// Upstream's payload has no such field.
	ChangeSet *cloudformation.DescribeChangeSetOutput
}

// DeployStackResult is the payload of the message that reports a stack deployed, or left as it was (CDK_TOOLKIT_I5900): upstream's SuccessfulDeployStackResult.
type DeployStackResult struct {
	// NoOp says the deployment changed nothing.
	NoOp bool

	// StackARN is the stack's ARN.
	StackARN string

	// Outputs are the stack's outputs, by key.
	Outputs map[string]string

	// ChangeSet is the change set, when it was prepared and not executed.
	ChangeSet *cloudformation.DescribeChangeSetOutput

	// DeleteFailures are the resources CloudFormation failed to delete during an update, and skipped.
	DeleteFailures []ResourceDeleteFailure

	// StabilizingResources are the resources that express mode reported complete while they were still settling.
	StabilizingResources []StabilizingResource
}

// ResourceDeleteFailure is a resource CloudFormation failed to delete during a stack update, and skipped: upstream's ResourceDeleteFailure.
type ResourceDeleteFailure struct {
	LogicalResourceID string

	// PhysicalResourceID is empty when CloudFormation didn't report one.
	PhysicalResourceID string

	ResourceType string
	Reason       string
}

// StabilizingResource is a resource that express mode reported complete while it was still settling, with the reason CloudFormation gave: upstream's StabilizingResource.
type StabilizingResource struct {
	LogicalResourceID string
	ResourceType      string
	Reason            string
}

// StackRollbackProgress is the payload of the message that starts rolling back one stack (CDK_TOOLKIT_I6100): upstream's StackRollbackProgress.
type StackRollbackProgress struct {
	// Total is the number of stacks selected, and Current this one's place among them, from 1.
	Total   int
	Current int

	// Stack is the stack being rolled back.
	Stack *cloudassembly.Stack
}

// StackArtifact is the payload of a message about one stack, such as the result of destroying it (CDK_TOOLKIT_I7900): the stack's cloud assembly artifact.
type StackArtifact = *cloudassembly.Stack

// BootstrapEnvironmentProgress is the payload of the message that starts bootstrapping one environment (CDK_TOOLKIT_I9100).
type BootstrapEnvironmentProgress struct {
	// Total is the number of environments being bootstrapped, and Current this one's place among them, from 1.
	Total   int
	Current int

	// Environment is the environment being bootstrapped.
	Environment cloudassembly.Environment
}

// EnvironmentPayload is the payload of a message about one environment, such as the result of bootstrapping it (CDK_TOOLKIT_I9900).
type EnvironmentPayload struct {
	Environment cloudassembly.Environment
}

// StackMonitoringControlEvent is the payload of the messages that start and stop the monitoring of one stack's deployment events (CDK_TOOLKIT_I5501 and CDK_TOOLKIT_I5503).
type StackMonitoringControlEvent struct {
	// Deployment identifies the deployment being monitored.
	Deployment string

	// Stack is the stack's cloud assembly artifact.
	// Activity printers size their resource-type column from its template, and use their minimum width when it is nil.
	Stack *cloudassembly.Stack

	// StackName is the name of the stack being deployed.
	StackName string

	// ResourcesTotal is the number of resources the deployment will touch, or 0 when that isn't known.
	ResourcesTotal int

	// IsStackUpdate reports whether the deployment updates an existing stack rather than creating one.
	// During an update CloudFormation skips resources it fails to delete, so printers treat those failures as provisional.
	IsStackUpdate bool
}

// StackActivity is the payload of a message reporting one CloudFormation stack event during a deployment (CDK_TOOLKIT_I5502).
type StackActivity struct {
	// Deployment identifies the deployment the event belongs to.
	Deployment string

	// Event is the stack event, as the CloudFormation API returns it.
	Event types.StackEvent

	// Metadata describes the construct that defines the resource, when the toolkit can find it.
	Metadata *cloudassembly.ResourceMetadata

	// Progress is how far the deployment has got.
	Progress StackProgress
}

// StackProgress is how far a deployment has got.
type StackProgress struct {
	// Total is the number of resources the deployment will touch, or 0 when that isn't known.
	Total int

	// Completed is the number of resources the deployment has finished with.
	Completed int

	// Formatted is the progress as upstream prints it, such as "34/42", or just "34" when the total isn't known.
	Formatted string
}

// SDKTrace is the payload of a trace from the AWS SDK (CDK_SDK_I0100): one line per API call, and the SDK's own warnings.
//
// Upstream's content is the JavaScript SDK's raw log arguments, which include each call's input and output.
// This port's is the line as text, and never includes a call's input, which may hold secrets the Go SDK cannot redact.
type SDKTrace struct {
	// SDKLevel is the level the SDK reported at: "info" for a call that succeeded, "error" for one that failed, and "warn" for a warning.
	SDKLevel string

	// Content is the trace, such as "SSM.GetParameter -> OK".
	Content string
}

// MFATokenRequest is the payload of the request for an MFA token (CDK_SDK_I1100): upstream's MfaTokenRequest.
// The answer is the token, as text.
type MFATokenRequest struct {
	// DeviceARN is the ARN, or serial number, of the MFA device a token is needed for.
	DeviceARN string
}

// StackSelectionDetails is the payload of the message that starts synthesis (CDK_TOOLKIT_I1001).
type StackSelectionDetails struct {
	// Stacks is the selection the action will make from the assembly.
	Stacks cloudassembly.Selector
}

// AssemblyData is the payload of the message that reports a synthesis that selected several stacks (CDK_TOOLKIT_I1902).
type AssemblyData struct {
	// AssemblyDirectory is the cloud assembly's directory.
	AssemblyDirectory string

	// StacksCount is the number of stacks selected.
	StacksCount int

	// StackIDs are the hierarchical IDs of the stacks selected.
	StackIDs []string
}

// StackAndAssemblyData is the payload of the message that reports a synthesis that selected one stack (CDK_TOOLKIT_I1901).
type StackAndAssemblyData struct {
	AssemblyData

	// Stack is the stack selected.
	Stack StackData
}

// StackData is a stack and its template.
type StackData struct {
	// StackName is the name of the stack in CloudFormation.
	StackName string

	// HierarchicalID is the stack's hierarchical ID, such as "Prod/Service".
	HierarchicalID string

	// Template is the stack's template, as decoded JSON, without the CheckBootstrapVersion rule the toolkit hides from people.
	Template map[string]any

	// StringifiedJSON is Template as JSON, indented by two spaces, as JavaScript's JSON.stringify writes it.
	StringifiedJSON string

	// StringifiedYAML is Template as YAML, as the CDK CLI writes it.
	StringifiedYAML string
}

// StackDetailsPayload is the payload of the message that lists stacks (CDK_TOOLKIT_I2901).
type StackDetailsPayload struct {
	// Stacks are the stacks listed.
	Stacks []StackDetails
}

// StackDetails describes a stack and the stacks it depends on.
type StackDetails struct {
	// ID is the stack's display name, such as "Prod/Service (prod-service)".
	ID string

	// Name is the name of the stack in CloudFormation.
	Name string

	// Environment is the account and region the stack deploys to.
	Environment cloudassembly.Environment

	// Metadata are the metadata entries of the stack's constructs, keyed by construct path.
	Metadata cloudassembly.OrderedMap[[]cloudassembly.MetadataEntry]

	// Dependencies are the stacks this one depends on, each with its own dependencies.
	Dependencies []StackDependency
}

// StackDependency is a stack another depends on, with the stacks it depends on in turn.
type StackDependency struct {
	// ID is the stack's display name.
	ID string

	// Dependencies are the stacks this one depends on.
	Dependencies []StackDependency
}

// ValidateResult is the payload of the messages that report the assembly's validation report (CDK_TOOLKIT_E9600 and CDK_TOOLKIT_I9600).
type ValidateResult struct {
	// Conclusion is [cloudassembly.ConclusionFailure] when any plugin report failed, and [cloudassembly.ConclusionSuccess] otherwise.
	Conclusion string

	// Title is the report's title, if it has one.
	Title string

	// PluginReports are the plugin reports for the stacks validated: the app's own, filtered to those stacks, and the stacks' annotations as a plugin report of their own.
	PluginReports []cloudassembly.PluginReport
}

// BuildAsset is the payload of the message that starts building one asset (CDK_TOOLKIT_I5210): upstream's BuildAsset.
type BuildAsset struct {
	// Asset is the asset being built, with the destination of the entry that asked for the build.
	Asset cloudassembly.AssetEntry
}

// PublishAsset is the payload of the message that starts publishing one asset to one destination (CDK_TOOLKIT_I5220): upstream's PublishAsset.
type PublishAsset struct {
	// Asset is the asset and the destination it is being published to.
	Asset cloudassembly.AssetEntry
}

// AssetEventType is the kind of a [PublishAssetEvent]: upstream's cdk-assets EventType, with its strings.
type AssetEventType string

// The asset event types.
const (
	// AssetEventStart is sent when building or publishing an asset starts (CDK_ASSETS_I5270).
	AssetEventStart AssetEventType = "start"

	// AssetEventSuccess is sent when building or publishing an asset succeeds (CDK_ASSETS_I5275).
	AssetEventSuccess AssetEventType = "success"

	// AssetEventFail is sent when building or publishing an asset fails (CDK_ASSETS_E5279).
	AssetEventFail AssetEventType = "fail"

	// The rest are details, sent as CDK_ASSETS_I5271.
	AssetEventCheck     AssetEventType = "check"      // checking whether the asset is published already
	AssetEventFound     AssetEventType = "found"      // the asset is published already
	AssetEventCached    AssetEventType = "cached"     // the asset is packaged already, from an earlier run
	AssetEventBuild     AssetEventType = "build"      // the asset is being packaged
	AssetEventUpload    AssetEventType = "upload"     // the asset is being uploaded
	AssetEventDebug     AssetEventType = "debug"      // any other detail
	AssetEventShellOpen AssetEventType = "shell_open" // a command the asset is built with starts

	// AssetEventShellStdout and AssetEventShellStderr carry a line of a command's output, sent as CDK_ASSETS_I5271, where upstream drops them (Epic H's EH-2).
	AssetEventShellStdout AssetEventType = "shell_stdout"
	AssetEventShellStderr AssetEventType = "shell_stderr"

	// AssetEventShellClose is a command ending, which is never sent, as upstream drops it.
	AssetEventShellClose AssetEventType = "shell_close"
)

// PublishAssetEvent is the payload of the messages that report building and publishing assets (CDK_ASSETS_I5270, CDK_ASSETS_I5271, CDK_ASSETS_I5275 and CDK_ASSETS_E5279): upstream's PublishAssetEvent.
type PublishAssetEvent struct {
	// Type is the kind of event.
	Type AssetEventType

	// Message is the message's text: the stack name, when there is one, the type and the event's own text, as "Stack: upload: Upload s3://bucket/key".
	Message string

	// ProgressPercentage is how far the asset's build or publish has got: 0 until it finishes, and 100 once it has succeeded or failed.
	// Upstream counts builds and publishes over the entries of the asset's manifest, so that its figure passes 100 (H.2-D8).
	ProgressPercentage int

	// Asset is the asset the event is about, with the destination it is being published to, which upstream documents but never sets (H.2-D8).
	Asset cloudassembly.AssetEntry
}

// StackDrift is the drift of one stack: upstream's DriftResult, with what it was computed from (K.5-D3).
// It is an entry of the drift action's result, and part of the payload of CDK_TOOLKIT_I4590.
type StackDrift struct {
	// StackName is the name the stack is deployed as.
	StackName string

	// DisplayName is the stack's display name, upstream's key for the stack's result.
	DisplayName string

	// Environment is the stack's environment, resolved, so that an environment-agnostic stack's names the account and region it was checked in (G.8-D6).
	Environment cloudassembly.Environment

	// NumResourcesWithDrift is the number of resources CloudFormation found modified or deleted, not counting the CDK's metadata resource.
	NumResourcesWithDrift int

	// NumResourcesUnchecked is the number of the template's resources, not counting the CDK's metadata resource, that have no drift record, or one with status UNKNOWN.
	NumResourcesUnchecked int

	// ResourceDrifts are the stack's resource drift records, as CloudFormation returned them: every page, as upstream's are since toolkit-lib 1.44.0 (K.5-D1).
	ResourceDrifts []types.StackResourceDrift

	// Formatted is the drift as upstream's formatter writes it, without colour (K.5-D4).
	Formatted FormattedDrift
}

// FormattedDrift is the drift of one stack as text, by kind: upstream's FormattedDrift, without colour (K.5-D4).
// A section is empty when it is absent: when no resource is of its kind, when nothing drifted, for every section but Unchecked, or when CloudFormation returned no records, for every section.
type FormattedDrift struct {
	// Unchanged lists the resources in sync, under "Resources In Sync".
	Unchanged string

	// Unchecked lists the resources not checked, or whose status is UNKNOWN, under "Unchecked Resources".
	Unchecked string

	// Modified lists the resources modified, each with its property differences, under "Modified Resources".
	Modified string

	// Deleted lists the resources deleted, under "Deleted Resources".
	Deleted string
}

// DriftResultPayload is the payload of the message that reports one stack's drift (CDK_TOOLKIT_I4590): upstream's DriftResultPayload.
type DriftResultPayload struct {
	// Stack is the stack checked for drift.
	Stack *cloudassembly.Stack

	// Drift is the stack's drift.
	Drift StackDrift
}

// SingleStack is the payload of a message about one stack, such as the warning that no drift results are available for it (CDK_TOOLKIT_W4591): upstream's SingleStack.
type SingleStack struct {
	// Stack is the stack.
	Stack *cloudassembly.Stack
}

// AssetsPayload is the payload of the messages that start and report publishing assets (CDK_TOOLKIT_I9401 and CDK_TOOLKIT_I9402): upstream's AssetsPayload.
type AssetsPayload struct {
	// Assets are the assets, one entry per asset and destination, in the order the work graph has them.
	Assets []cloudassembly.AssetEntry
}

// ResourceImportRequest is the payload of the request to confirm importing a resource with an identifier its template gives (CDK_TOOLKIT_I3100): upstream's ResourceImportRequest.
type ResourceImportRequest struct {
	// Resource is the resource to import.
	Resource ImportCandidate
}

// ImportCandidate is a resource an import proposes to bring in, and how it identifies it.
type ImportCandidate struct {
	// Type is the resource's CloudFormation type.
	Type string

	// Props are the identifier's properties, with their values from the template.
	Props map[string]string

	// StringifiedProps is Props as the request's text shows them, such as "BucketName=my-bucket".
	StringifiedProps string
}

// ResourceIdentificationRequest is the payload of the request for a property of a resource's identifier, which an import needs to find the resource (CDK_TOOLKIT_I3110): upstream's ResourceIdentificationRequest.
type ResourceIdentificationRequest struct {
	// Resource is the resource and the property asked for.
	Resource ResourceToIdentify

	// ResponseDescription describes the answer the request expects, such as "empty to skip"; empty when the request's default answer is the template's value.
	ResponseDescription string
}

// ResourceToIdentify is a resource an import needs a property of its identifier for.
type ResourceToIdentify struct {
	// Name is the resource's construct path, or its logical ID when it has none.
	Name string

	// Type is the resource's CloudFormation type.
	Type string

	// IDProp is the property asked for.
	IDProp string
}

// RefactorResult is the payload of the message that reports the refactor found in one environment (CDK_TOOLKIT_I8900): upstream's RefactorResult.
type RefactorResult struct {
	// TypedMappings are the resources that moved or were renamed.
	TypedMappings []cfndiff.TypedMapping

	// AmbiguousPaths are the moves that can't be told apart, which keep the refactor from being executed; it is nil when there are none.
	AmbiguousPaths []cfndiff.AmbiguousMove
}
