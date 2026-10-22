// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package toolkittest

import (
	"context"
	"slices"
	"sync"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// Recorder is an [iohost.Host] that records every message and request it receives, for tests to inspect.
// It is safe for concurrent use.
//
// A request is answered from Responses by its code, or with its default when Responses has no entry for the code.
type Recorder struct {
	// Responses holds canned answers to requests, keyed by code.
	// Set it before the Recorder is used; it is only read afterwards.
	Responses map[string]any

	// Err, when set, is returned by every Notify and Request, to test how the toolkit handles a failing host.
	Err error

	mu       sync.Mutex
	messages []iohost.Message
	requests []iohost.Request
}

// Notify records msg.
func (r *Recorder) Notify(_ context.Context, msg iohost.Message) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.messages = append(r.messages, msg)
	return r.Err
}

// Request records req, and returns the canned response for its code, or nil to accept the default.
func (r *Recorder) Request(_ context.Context, req iohost.Request) (any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.messages = append(r.messages, req.Message)
	r.requests = append(r.requests, req)
	if r.Err != nil {
		return nil, r.Err
	}
	return r.Responses[req.Code], nil
}

// Messages returns every message received so far, requests included, in the order they arrived.
func (r *Recorder) Messages() []iohost.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.messages)
}

// Requests returns every request received so far, in the order they arrived.
func (r *Recorder) Requests() []iohost.Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.requests)
}

// WithCode returns the messages received so far that have the given code, requests included.
func (r *Recorder) WithCode(code string) []iohost.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []iohost.Message
	for _, m := range r.messages {
		if m.Code == code {
			out = append(out, m)
		}
	}
	return out
}
