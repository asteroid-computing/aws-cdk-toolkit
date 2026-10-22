// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package iohost

import (
	"context"
	"fmt"
	"time"
)

// Host receives the toolkit's messages and answers its requests.
//
// Implementations must be safe for concurrent use.
// The toolkit may call Notify and Request from several goroutines at once, for example while deploying stacks concurrently.
// Messages that belong to one operation, identified by their SpanID, arrive in the order they were sent; there is no ordering between operations.
//
// Messages sent while an action cleans up after its context was cancelled carry a context that isn't cancelled, so that a host that fails messages once their context is done still receives them.
// Request should return when its context is done, since the toolkit acts on no answer once its context is.
type Host interface {
	// Notify delivers a message.
	// A non-nil error fails the action that sent the message.
	Notify(ctx context.Context, msg Message) error

	// Request asks the Host to decide something and returns its response.
	// Returning a nil response accepts req.Default.
	// Otherwise the response must have the same dynamic type as req.Default, which today is always bool or string; any other type fails the action.
	// A non-nil error fails the action that sent the request.
	Request(ctx context.Context, req Request) (any, error)
}

// Message is one message from the toolkit.
type Message struct {
	// Time is when the message was sent.
	Time time.Time

	// Level is the message's recommended level.
	// It is indicative only and may change between releases: match messages on Code instead.
	Level Level

	// Action is the toolkit action that sent the message.
	Action Action

	// Code identifies the kind of message and the type of its Data, in the form CDK_<CATEGORY>_<E|W|I><4 digits>, for example "CDK_TOOLKIT_I5502".
	// The letter is E for errors, W for warnings and I for everything else.
	// A message without a code is generic and has no Data.
	Code string

	// Text is the message itself.
	// It is safe to show a person.
	Text string

	// SpanID groups the messages of one operation, such as the deployment of one stack.
	// It is otherwise meaningless, and empty for a message that belongs to no operation.
	SpanID string

	// Data is the message's payload, whose type is determined by Code.
	Data any
}

// Request is a message that asks the Host to decide something.
type Request struct {
	Message

	// Default is the response the toolkit uses when the Host returns none.
	// Its dynamic type is the type of response the request expects: bool for a yes/no confirmation, string for a question.
	Default any
}

// DefaultNote returns upstream's note for a request a host answers with its default without asking anyone: "(auto-confirmed)" or "(auto-denied)" for a yes/no request, otherwise "(auto-responded with default: <default>)".
// Non-interactive hosts append it to the request's text when they report the request.
func (r Request) DefaultNote() string {
	if b, ok := r.Default.(bool); ok {
		if b {
			return "(auto-confirmed)"
		}
		return "(auto-denied)"
	}
	return fmt.Sprintf("(auto-responded with default: %v)", r.Default)
}
