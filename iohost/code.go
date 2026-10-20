// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package iohost

// Code is a kind of message, with its payload type T.
// The toolkit's codes are the package-level variables generated from upstream's registry, such as [ToolkitI5502].
//
// Match a message with Is and read its payload with Data:
//
//	if activity, ok := iohost.ToolkitI5502.Data(msg); ok {
//		// use activity
//	}
//
// A code whose payload has not been ported yet has T = any, and a code without a payload is also a Code[any] whose messages have nil Data; each code's documentation says which.
type Code[T any] struct {
	// ID is the code as it appears in [Message.Code], such as "CDK_TOOLKIT_I5502".
	ID string

	// Level is the level messages with this code are sent at.
	Level Level

	// Description is upstream's description of the code.
	Description string
}

// Is reports whether msg has this code.
func (c Code[T]) Is(msg Message) bool {
	return msg.Code == c.ID
}

// Data returns msg's payload, and whether msg has this code and a payload of type T.
func (c Code[T]) Data(msg Message) (T, bool) {
	return data[T](c.ID, msg)
}

// Msg returns a message with this code, its level, the given text and payload.
// The time and action are left for the sender to set.
func (c Code[T]) Msg(text string, payload T) Message {
	return Message{Level: c.Level, Code: c.ID, Text: text, Data: payload}
}

// ConfirmCode is a kind of yes/no request, with its payload type T.
// Its default response is always yes (true).
type ConfirmCode[T any] struct {
	ID          string
	Level       Level
	Description string
}

// Is reports whether msg has this code.
func (c ConfirmCode[T]) Is(msg Message) bool {
	return msg.Code == c.ID
}

// Data returns msg's payload, and whether msg has this code and a payload of type T.
func (c ConfirmCode[T]) Data(msg Message) (T, bool) {
	return data[T](c.ID, msg)
}

// Req returns a request with this code, the given text and payload, and a default response of yes.
func (c ConfirmCode[T]) Req(text string, payload T) Request {
	return Request{Message: Message{Level: c.Level, Code: c.ID, Text: text, Data: payload}, Default: true}
}

// QuestionCode is a kind of request with a free-text answer, with its payload type T.
// Each request carries its own default answer.
type QuestionCode[T any] struct {
	ID          string
	Level       Level
	Description string
}

// Is reports whether msg has this code.
func (c QuestionCode[T]) Is(msg Message) bool {
	return msg.Code == c.ID
}

// Data returns msg's payload, and whether msg has this code and a payload of type T.
func (c QuestionCode[T]) Data(msg Message) (T, bool) {
	return data[T](c.ID, msg)
}

// Req returns a request with this code, the given text and payload, and the given default answer.
func (c QuestionCode[T]) Req(text string, payload T, answer string) Request {
	return Request{Message: Message{Level: c.Level, Code: c.ID, Text: text, Data: payload}, Default: answer}
}

func data[T any](id string, msg Message) (T, bool) {
	if msg.Code != id {
		var zero T
		return zero, false
	}
	d, ok := msg.Data.(T)
	return d, ok
}
