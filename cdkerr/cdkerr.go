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
