// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package iohelper_test

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

func TestNotifyStampsActionAndTime(t *testing.T) {
	h := &toolkittest.Recorder{}
	before := time.Now()
	if err := iohelper.New(h, iohost.ActionDeploy).Notify(t.Context(), iohost.Message{Code: "CDK_TOOLKIT_I5000", Text: "deploying"}); err != nil {
		t.Fatal(err)
	}

	got := h.Messages()[0]
	if got.Action != iohost.ActionDeploy {
		t.Errorf("Action = %q, want %q", got.Action, iohost.ActionDeploy)
	}
	if got.Time.Before(before) {
		t.Errorf("Time = %v, want the time of sending", got.Time)
	}
	if got.Code != "CDK_TOOLKIT_I5000" || got.Text != "deploying" {
		t.Errorf("message = %+v, want the code and text unchanged", got)
	}
}

func TestNotifyKeepsAnExplicitTime(t *testing.T) {
	h := &toolkittest.Recorder{}
	sent := time.Date(2026, 9, 28, 14, 2, 11, 0, time.UTC)
	if err := iohelper.New(h, iohost.ActionSynth).Notify(t.Context(), iohost.Message{Time: sent}); err != nil {
		t.Fatal(err)
	}
	if got := h.Messages()[0].Time; !got.Equal(sent) {
		t.Errorf("Time = %v, want %v", got, sent)
	}
}

func TestNotifyReturnsTheHostError(t *testing.T) {
	failure := errors.New("disk full")
	err := iohelper.New(&toolkittest.Recorder{Err: failure}, iohost.ActionSynth).Infof(t.Context(), "synthesizing")
	if !errors.Is(err, failure) {
		t.Errorf("Infof error = %v, want %v", err, failure)
	}
}

func TestTextHelpers(t *testing.T) {
	h := &toolkittest.Recorder{}
	helper := iohelper.New(h, iohost.ActionList)
	ctx := t.Context()
	sends := []struct {
		send  func() error
		level iohost.Level
		text  string
	}{
		{func() error { return helper.Tracef(ctx, "trace %d", 1) }, iohost.LevelTrace, "trace 1"},
		{func() error { return helper.Debugf(ctx, "debug %s", "two") }, iohost.LevelDebug, "debug two"},
		{func() error { return helper.Infof(ctx, "info") }, iohost.LevelInfo, "info"},
		{func() error { return helper.Warnf(ctx, "warn") }, iohost.LevelWarn, "warn"},
		{func() error { return helper.Errorf(ctx, "error %q", "x") }, iohost.LevelError, `error "x"`},
		{func() error { return helper.Resultf(ctx, "result") }, iohost.LevelResult, "result"},
	}
	for i, s := range sends {
		if err := s.send(); err != nil {
			t.Fatal(err)
		}
		got := h.Messages()[i]
		if got.Level != s.level || got.Text != s.text || got.Code != "" || got.Data != nil {
			t.Errorf("message %d = %+v, want a generic %v message %q", i, got, s.level, s.text)
		}
	}
}

func TestRequest(t *testing.T) {
	confirm := iohost.Request{Message: iohost.Message{Code: "CDK_TOOLKIT_I5060", Text: "deploy?"}, Default: true}
	tests := []struct {
		name     string
		response any
		want     any
		wantErr  string
	}{
		{"nil accepts the default", nil, true, ""},
		{"same type is returned", false, false, ""},
		{"other type is an error", "no", nil, "answered request CDK_TOOLKIT_I5060 with a string, want a bool"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &toolkittest.Recorder{Responses: map[string]any{}}
			if tt.response != nil {
				h.Responses[confirm.Code] = tt.response
			}
			got, err := iohelper.New(h, iohost.ActionDeploy).Request(t.Context(), confirm)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Request error = %v, want one containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("Request = %v, want %v", got, tt.want)
			}
			if h.Messages()[0].Action != iohost.ActionDeploy {
				t.Errorf("request Action = %q, want %q", h.Messages()[0].Action, iohost.ActionDeploy)
			}
		})
	}
}

func TestRequestReturnsTheHostError(t *testing.T) {
	failure := errors.New("prompt interrupted")
	h := &toolkittest.Recorder{Err: failure}
	if _, err := iohelper.New(h, iohost.ActionDestroy).Request(t.Context(), iohost.Request{Default: true}); !errors.Is(err, failure) {
		t.Errorf("Request error = %v, want %v", err, failure)
	}
}

// TestConcurrentSenders sends from many goroutines at once, as concurrent deployments do.
// Run with -race (./walle check does), it shows a Helper adds no data race of its own.
func TestConcurrentSenders(t *testing.T) {
	const senders, each = 64, 50
	h := &toolkittest.Recorder{}
	helper := iohelper.New(h, iohost.ActionDeploy)

	var wg sync.WaitGroup
	for i := range senders {
		wg.Go(func() {
			for j := range each {
				if err := helper.Infof(t.Context(), "sender %d message %d", i, j); err != nil {
					t.Error(err)
				}
				if _, err := helper.Request(t.Context(), iohost.Request{Message: iohost.Message{Text: fmt.Sprint(i)}, Default: true}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()

	if got, want := len(h.Messages()), senders*each*2; got != want {
		t.Errorf("host received %d messages, want %d", got, want)
	}
}
