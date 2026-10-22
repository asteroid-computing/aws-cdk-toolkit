// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package iohost

import (
	"context"
	"log/slog"
)

// SlogHost is a Host that logs every message to a [slog.Logger] and answers every request with its default.
//
// Each message becomes one record at slog.Level(msg.Level), with msg.Time as the record's time and msg.Text as its message.
// The record's attributes are "action", and "code" and "span" when the message has them.
type SlogHost struct {
	// Logger receives the records.
	Logger *slog.Logger

	// WithData adds each message's payload as a "data" attribute.
	// It is off by default because some payloads are large, such as whole templates.
	WithData bool
}

// NewSlogHost returns a SlogHost that logs to logger.
func NewSlogHost(logger *slog.Logger) *SlogHost {
	return &SlogHost{Logger: logger}
}

// Notify logs msg, and returns the handler's error.
func (h *SlogHost) Notify(ctx context.Context, msg Message) error {
	return h.log(ctx, msg, msg.Text)
}

// Request logs req with [Request.DefaultNote] appended to its text, and answers with the default.
func (h *SlogHost) Request(ctx context.Context, req Request) (any, error) {
	return nil, h.log(ctx, req.Message, req.Text+" "+req.DefaultNote())
}

func (h *SlogHost) log(ctx context.Context, msg Message, text string) error {
	handler := h.Logger.Handler()
	level := slog.Level(msg.Level)
	if !handler.Enabled(ctx, level) {
		return nil
	}
	r := slog.NewRecord(msg.Time, level, text, 0)
	r.AddAttrs(slog.String("action", string(msg.Action)))
	if msg.Code != "" {
		r.AddAttrs(slog.String("code", msg.Code))
	}
	if msg.SpanID != "" {
		r.AddAttrs(slog.String("span", msg.SpanID))
	}
	if h.WithData && msg.Data != nil {
		r.AddAttrs(slog.Any("data", msg.Data))
	}
	return handler.Handle(ctx, r)
}
