// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package cdkerr defines the error type every package in this module returns for toolkit failures: a Go port of upstream's ToolkitError and its subclasses.
//
// Upstream has one class per category (AuthenticationError, BootstrapError, ...), each recognised by an isXError function.
// Here there is a single type, [Error], whose [Kind] names the category.
// Test for a category with [errors.Is] and one of the sentinels, such as [ErrBootstrap], and reach the details with [errors.As]:
//
//	if errors.Is(err, cdkerr.ErrBootstrap) {
//		var e *cdkerr.Error
//		errors.As(err, &e)
//		fmt.Println("run cdk bootstrap for", e.Environment.Account, e.Environment.Region)
//	}
//
// An Error also carries a Code, upstream's error code for the specific failure, such as "BootstrapStackNotFound", when upstream has one.
// Some failures have none upstream, such as a malformed cloud assembly, and their Code is empty.
// Codes are byte-for-byte upstream and stable, but most are not exported as constants: compare [Error.Code] after [errors.As] when a finer distinction than the Kind is needed.
// Constants and sentinels exist only for the codes a caller is expected to act on.
//
// The Error of a failed deployment carries, as [Error.Diagnosis], what a diagnosis found to be the problem: the failed resources, traced to the constructs that define them, where upstream's error carries only the diagnosis as text.
//
// Functions in this module return these errors as the error interface, never as *Error, and document the kinds and codes they can return.
//
// Messages follow Go's convention for error strings: lowercase unless they begin with a proper noun or acronym, and no trailing punctuation.
// A program that shows an error to a person capitalises it when displaying it.
//
// Upstream's AssemblyError also carries the stacks whose annotations failed synthesis.
// They cannot be a field here, because package cloudassembly imports this package, so they are a [github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly.StacksError], wrapped as the cause and reached with errors.As.
package cdkerr

// Kind is the category of an [Error].
// The values are upstream's error type strings.
type Kind string

const (
	// KindToolkit is a failure inside the toolkit, or one no more specific kind covers.
	// It is upstream's plain ToolkitError.
	KindToolkit Kind = "toolkit"

	// KindAuthentication is a failure to obtain or use AWS credentials.
	KindAuthentication Kind = "authentication"

	// KindAborted means the user declined a confirmation, so the action stopped without failing.
	// The Code names the action, for example "DeployAborted".
	KindAborted Kind = "abort"

	// KindLock is a failure to take the read or write lock on a cloud assembly directory, because another process holds it.
	KindLock Kind = "lock"

	// KindBootstrap is a missing or outdated bootstrap stack.
	// [Error.Environment] says which account and region need bootstrapping.
	KindBootstrap Kind = "bootstrap"

	// KindAssembly is a failure to synthesize the cloud assembly, including a failing annotation.
	KindAssembly Kind = "assembly"

	// KindDeployment is a failed deployment.
	// The Code is always "DeploymentError"; [Error.DeploymentCode] says what went wrong.
	KindDeployment Kind = "deployment"

	// KindContextProvider is a failure in a context provider lookup.
	KindContextProvider Kind = "context-provider"
)

// Codes a caller is expected to act on.
const (
	// CodeNoResultsFound is a context provider lookup that matched nothing.
	CodeNoResultsFound = "NoResultsFound"

	// CodeContextLookupsDisabled means synthesis needs context values that are not cached, and lookups are disabled.
	// Running a synthesis once with lookups enabled and AWS credentials writes the values to cdk.context.json.
	CodeContextLookupsDisabled = "ContextLookupsDisabled"

	// CodeAssemblyVersionMismatch means a cloud assembly was written with a newer schema version than this module reads: the app uses a newer aws-cdk-lib than this module supports.
	// Upgrading this module fixes it.
	CodeAssemblyVersionMismatch = "AssemblyVersionMismatch"
)

// Values of, and within, [Error.DeploymentCode] that upstream names.
const (
	// DeploymentStackDisappeared means the stack was deleted while it was being deployed.
	DeploymentStackDisappeared = "StackDisappeared"

	// DeploymentPrivateResourceError is a failed resource whose type is not an AWS type, such as a third-party registry type, so no finer code is available.
	DeploymentPrivateResourceError = "PrivateResourceError"

	// DeploymentUnknownError is the handler part of a resource code when CloudFormation reported no handler error code, as in "S3Bucket:UnknownError".
	DeploymentUnknownError = "UnknownError"
)

// Sentinels for [errors.Is].
// Each matches any [Error] of its Kind; those that also set a Code match only that Code.
var (
	ErrAuthentication          = &Error{Kind: KindAuthentication}
	ErrAborted                 = &Error{Kind: KindAborted}
	ErrLock                    = &Error{Kind: KindLock}
	ErrBootstrap               = &Error{Kind: KindBootstrap}
	ErrAssembly                = &Error{Kind: KindAssembly}
	ErrDeployment              = &Error{Kind: KindDeployment}
	ErrContextProvider         = &Error{Kind: KindContextProvider}
	ErrNoResultsFound          = &Error{Kind: KindContextProvider, Code: CodeNoResultsFound}
	ErrContextLookupsDisabled  = &Error{Kind: KindToolkit, Code: CodeContextLookupsDisabled}
	ErrAssemblyVersionMismatch = &Error{Kind: KindToolkit, Code: CodeAssemblyVersionMismatch}
)

// Environment is an AWS account and region.
type Environment struct {
	Account string
	Region  string
}

// Error is a toolkit failure.
type Error struct {
	// Kind is the category of the failure.
	Kind Kind

	// Code is upstream's error code for the specific failure, such as "BootstrapStackNotFound", or empty when upstream has none.
	Code string

	// Msg describes the failure.
	Msg string

	// Err is the underlying cause, if any.
	Err error

	// Environment is the account and region that need bootstrapping.
	// It is set for KindBootstrap only.
	Environment *Environment

	// DeploymentCode says what went wrong in a failed deployment.
	// It is either a code for the operation, such as "StackDeployFailed" or "ChangeSetTimeout", or, when a resource failed, the resource type without its "AWS" prefix and the handler error code, such as "S3Bucket:AlreadyExists".
	// Upstream names some values; see the Deployment constants.
	// It is set for KindDeployment only.
	DeploymentCode string

	// SynthesisCode is the error code a CDK app wrote when its synthesis failed, such as one naming a failed validation: upstream's synthErrorCode.
	// It is set for KindAssembly only, and only when the app wrote one.
	SynthesisCode string

	// Diagnosis is what a diagnosis of a failed deployment found to be the problem.
	// It is set for KindDeployment only, when a diagnosis found the problem; Msg is then the diagnosis formatted for people to read.
	// Upstream's error carries only that text (G.9-D2).
	Diagnosis *Diagnosis
}

// Diagnosis is what a diagnosis of a failed deployment, or of a change set that failed to be created, found: upstream's StackDiagnosis of type "problem".
type Diagnosis struct {
	// Source is what found the problem.
	Source ProblemSource

	// Problems are the failures that explain it, oldest first, which can be none when CloudFormation names no resource.
	Problems []ResourceProblem
}

// ProblemSourceKind is what found a problem.
type ProblemSourceKind string

// The kinds of [ProblemSource], with upstream's names.
const (
	// ProblemSourceDeployment is a deployment that failed; StackStatus and StatusReason are set.
	ProblemSourceDeployment ProblemSourceKind = "deployment"

	// ProblemSourceChangeSet is a change set that failed to be created; ChangeSetName, ChangeSetStatus and StatusReason are set.
	ProblemSourceChangeSet ProblemSourceKind = "change-set"

	// ProblemSourceChangeSetNotReady is a change set that can't be executed, though it didn't fail; ChangeSetName, ChangeSetStatus and StatusReason are set.
	ProblemSourceChangeSetNotReady ProblemSourceKind = "change-set-not-ready"

	// ProblemSourceEarlyValidation is a change set that failed CloudFormation's early validation; ChangeSetName is set.
	ProblemSourceEarlyValidation ProblemSourceKind = "early-validation"
)

// ProblemSource is what found a problem: upstream's StackProblemSource.
type ProblemSource struct {
	Kind ProblemSourceKind

	StackStatus     string
	ChangeSetName   string
	ChangeSetStatus string
	StatusReason    string
}

// ResourceProblem is a failure that explains a problem, traced to the code that defines it where that is known: upstream's TracedResourceError.
type ResourceProblem struct {
	// StackARN is the ID of the stack the failure is in.
	StackARN string

	// TopLevelStackHierarchicalID is the hierarchical ID of the top-level stack the failure was found in.
	TopLevelStackHierarchicalID string

	// ParentStackLogicalIDs are the logical IDs of the nested stacks the failure's stack is in, outermost first.
	ParentStackLogicalIDs []string

	// LogicalID is the failed resource's logical ID, or empty when the failure is the stack's own.
	LogicalID    string
	ResourceType string
	PhysicalID   string

	// Message is the failure's reason.
	Message string

	// ErrorCode is the failure's code, if it has one, such as "S3Bucket:AlreadyExists" or "HookFailed".
	ErrorCode string

	// SourceTrace locates the construct that defines the resource, or is nil when it couldn't be found.
	SourceTrace *SourceTrace

	// AdditionalContext is more information about the failure, such as the details of the hooks that caused it.
	AdditionalContext []DiagnosticContext
}

// SourceTrace locates a resource in a CDK app: upstream's SourceTrace.
// Upstream's mutationStackTraces is left out, because nothing sets it (G.9-D3).
type SourceTrace struct {
	// ConstructPath is the path of the construct that defines the resource.
	ConstructPath string

	// CreationStackTrace is the stack trace of the code that created it, when synthesis recorded one.
	CreationStackTrace []string
}

// DiagnosticContext is more information about a failure, from somewhere other than its event: upstream's AdditionalDiagnosticContext.
type DiagnosticContext struct {
	// Source says where it came from, such as "CloudFormation Hook (Private::Guard::TestHook)".
	Source string

	// Messages are the lines of information.
	Messages []string

	// Link is a console link for investigating further, and LinkLabel a word written before it.
	Link      string
	LinkLabel string
}

// Error returns the message, followed by the cause's message when there is a cause.
func (e *Error) Error() string {
	switch {
	case e.Err == nil:
		return e.Msg
	case e.Msg == "":
		return e.Err.Error()
	default:
		return e.Msg + ": " + e.Err.Error()
	}
}

// Unwrap returns the cause, so that [errors.Is] and [errors.As] see through to it.
func (e *Error) Unwrap() error {
	return e.Err
}

// Is reports whether target is an *Error that e matches: the same Kind when target sets one, and the same Code when target sets one.
// A target that sets neither matches every Error.
// Is is what makes the sentinels work with [errors.Is].
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	if !ok {
		return false
	}
	return (t.Kind == "" || t.Kind == e.Kind) && (t.Code == "" || t.Code == e.Code)
}
