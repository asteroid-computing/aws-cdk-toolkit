// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package iohelper is how the toolkit's own code sends messages to an [iohost.Host]: a port of upstream's IoHelper.
//
// A [Helper] binds a Host to the action being performed, so the code that sends a message never has to name the action.
// It also checks that the Host's responses to requests have the expected type.
//
// A [Span] groups the messages of one operation, such as the deployment of one stack, between a start message and an end message that reports how long it took.
// The span definitions are generated from upstream's registry, in spans_gen.go.
package iohelper

import (
	"context"
	"fmt"
	"reflect"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// Helper sends messages for one action to a Host.
// It is safe for concurrent use if the Host is.
type Helper struct {
	host   iohost.Host
	action iohost.Action
	spanID string // stamped onto every message when set; see Span.Helper
}

// New returns a Helper that sends messages for action to host.
func New(host iohost.Host, action iohost.Action) *Helper {
	return &Helper{host: host, action: action}
}

// WithHost returns a Helper with h's action and span that sends to wrap(h's Host), such as a Host that marks its errors.
func (h *Helper) WithHost(wrap func(iohost.Host) iohost.Host) *Helper {
	c := *h
	c.host = wrap(h.host)
	return &c
}

// Notify sends msg with the Helper's action and span, and with the current time if msg has none.
// It returns the Host's error, which fails the action.
func (h *Helper) Notify(ctx context.Context, msg iohost.Message) error {
	return h.host.Notify(ctx, h.stamp(msg))
}

// Request sends req with the Helper's action and span, and with the current time if req has none, and returns the response.
// The response is req.Default when the Host returns nil.
// It is an error for the Host to return a response of a different dynamic type from req.Default.
func (h *Helper) Request(ctx context.Context, req iohost.Request) (any, error) {
	req.Message = h.stamp(req.Message)
	resp, err := h.host.Request(ctx, req)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return req.Default, nil
	}
	if got, want := reflect.TypeOf(resp), reflect.TypeOf(req.Default); got != want {
		return nil, fmt.Errorf("io host answered request %s with a %v, want a %v", req.Code, got, want)
	}
	return resp, nil
}

// Tracef, Debugf, Infof, Warnf, Errorf and Resultf send a generic message, one without a code or data, at their level.
// The text is formatted with [fmt.Sprintf] when there are args, and used as it is when there are none.
func (h *Helper) Tracef(ctx context.Context, format string, args ...any) error {
	return h.notifyText(ctx, iohost.LevelTrace, format, args)
}

func (h *Helper) Debugf(ctx context.Context, format string, args ...any) error {
	return h.notifyText(ctx, iohost.LevelDebug, format, args)
}

func (h *Helper) Infof(ctx context.Context, format string, args ...any) error {
	return h.notifyText(ctx, iohost.LevelInfo, format, args)
}

func (h *Helper) Warnf(ctx context.Context, format string, args ...any) error {
	return h.notifyText(ctx, iohost.LevelWarn, format, args)
}

func (h *Helper) Errorf(ctx context.Context, format string, args ...any) error {
	return h.notifyText(ctx, iohost.LevelError, format, args)
}

func (h *Helper) Resultf(ctx context.Context, format string, args ...any) error {
	return h.notifyText(ctx, iohost.LevelResult, format, args)
}

func (h *Helper) notifyText(ctx context.Context, level iohost.Level, format string, args []any) error {
	text := format
	if len(args) > 0 {
		text = fmt.Sprintf(format, args...)
	}
	return h.Notify(ctx, iohost.Message{Level: level, Text: text})
}

func (h *Helper) stamp(msg iohost.Message) iohost.Message {
	msg.Action = h.action
	if h.spanID != "" {
		msg.SpanID = h.spanID
	}
	if msg.Time.IsZero() {
		msg.Time = time.Now()
	}
	return msg
}
