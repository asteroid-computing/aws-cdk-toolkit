package iohost

import (
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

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
	Metadata *ResourceMetadata

	// Progress is how far the deployment has got.
	Progress StackProgress
}

// ResourceMetadata describes the construct that defines a resource.
//
// Upstream's also carries the whole cloud assembly metadata entry, whose types will arrive with package cloudassembly; only the construct trace is ported now.
type ResourceMetadata struct {
	// ConstructPath is the construct's path in the construct tree, such as "MyStack/MyBucket/Resource".
	ConstructPath string

	// Trace is the stack trace of the code that created the construct, when synthesis recorded one.
	Trace []string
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
