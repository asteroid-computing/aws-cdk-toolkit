package iohost

import "time"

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
