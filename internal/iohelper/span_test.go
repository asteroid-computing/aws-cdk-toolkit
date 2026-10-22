// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package iohelper_test

import (
	"errors"
	"maps"
	"testing"
	"testing/synctest"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// TestSpanMessages runs a whole synthesis span on synctest's fake clock, so durations are exact.
func TestSpanMessages(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &toolkittest.Recorder{}
		ctx := t.Context()
		span, err := iohelper.Begin(ctx, iohelper.New(h, iohost.ActionSynth), iohelper.SpanSynthAssembly, iohost.StackSelectionDetails{})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(250 * time.Millisecond)
		if err := span.Helper().Infof(ctx, "synthesizing %d stacks", 2); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1250 * time.Millisecond)
		elapsed, err := span.End(ctx, iohost.Operation{})
		if err != nil {
			t.Fatal(err)
		}
		if elapsed != 1500*time.Millisecond {
			t.Errorf("End returned %v, want 1.5s", elapsed)
		}

		if len(h.Messages()) != 3 {
			t.Fatalf("host received %d messages, want 3", len(h.Messages()))
		}
		start, info, end := h.Messages()[0], h.Messages()[1], h.Messages()[2]

		if !iohost.ToolkitI1001.Is(start) || start.Text != "Starting Synthesis ..." {
			t.Errorf("start message = %+v, want CDK_TOOLKIT_I1001 %q", start, "Starting Synthesis ...")
		}
		if start.SpanID == "" {
			t.Fatal("start message has no span ID")
		}
		for _, m := range []iohost.Message{info, end} {
			if m.SpanID != start.SpanID {
				t.Errorf("message %q has span ID %q, want the span's %q", m.Text, m.SpanID, start.SpanID)
			}
		}
		if info.Text != "synthesizing 2 stacks" {
			t.Errorf("helper message text = %q", info.Text)
		}

		if want := "\n✨  Synthesis time: 1.5s\n"; end.Text != want {
			t.Errorf("end message text = %q, want %q", end.Text, want)
		}
		op, ok := iohost.ToolkitI1000.Data(end)
		if !ok {
			t.Fatalf("end message = %+v, want CDK_TOOLKIT_I1000 with an Operation payload", end)
		}
		if op.Duration != 1500*time.Millisecond {
			t.Errorf("end payload Duration = %v, want 1.5s", op.Duration)
		}
		if op.Counters != nil {
			t.Errorf("end payload Counters = %v, want nil when nothing was counted", op.Counters)
		}
	})
}

func TestSpanCountersAndTimers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &toolkittest.Recorder{}
		span, err := iohelper.Begin(t.Context(), iohelper.New(h, iohost.ActionDeploy), iohelper.SpanDeployStack, iohost.StackDeployProgress{})
		if err != nil {
			t.Fatal(err)
		}
		span.IncCounter("resources", 3)
		span.IncCounter("resources", 2)

		stop := span.StartTimer("build")
		time.Sleep(120 * time.Millisecond)
		stop()
		stop() // a second stop records nothing

		span.AddTimer("build", 30*time.Millisecond)
		_ = span.StartTimer("publish") // left running: End stops it
		time.Sleep(time.Second)

		if _, err := span.End(t.Context(), iohost.SpanEnd{}); err != nil {
			t.Fatal(err)
		}
		end, ok := iohost.ToolkitI5001.Data(h.Messages()[len(h.Messages())-1])
		if !ok {
			t.Fatal("last message is not the deployment's end message")
		}
		want := map[string]int{
			"resources":   5,
			"build_ms":    150,
			"build_cnt":   2,
			"publish_ms":  1000,
			"publish_cnt": 1,
		}
		if !maps.Equal(end.Counters, want) {
			t.Errorf("end payload Counters = %v, want %v", end.Counters, want)
		}
	})
}

func TestSpanTiming(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &toolkittest.Recorder{}
		span, err := iohelper.BeginText(t.Context(), iohelper.New(h, iohost.ActionDeploy), iohelper.SpanDeployStack, "MyStack: deploying... [1/1]", iohost.StackDeployProgress{})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Second)
		if _, err := span.Timing(t.Context(), iohost.ToolkitI5000, ""); err != nil {
			t.Fatal(err)
		}

		if h.Messages()[0].Text != "MyStack: deploying... [1/1]" {
			t.Errorf("start text = %q, want the given text", h.Messages()[0].Text)
		}
		timing := h.Messages()[1]
		d, ok := iohost.ToolkitI5000.Data(timing)
		if !ok || d.Duration != 2*time.Second || d.Counters != nil {
			t.Errorf("timing payload = %+v, %v, want a 2s duration and no counters", d, ok)
		}
		if want := "\n✨  Deployment time: 2s\n"; timing.Text != want {
			t.Errorf("timing text = %q, want %q", timing.Text, want)
		}
		if timing.SpanID != h.Messages()[0].SpanID {
			t.Error("timing message is not part of the span")
		}
	})
}

func TestSpansHaveDistinctIDs(t *testing.T) {
	h := &toolkittest.Recorder{}
	helper := iohelper.New(h, iohost.ActionDeploy)
	for range 2 {
		if _, err := iohelper.Begin(t.Context(), helper, iohelper.SpanDeployStack, iohost.StackDeployProgress{}); err != nil {
			t.Fatal(err)
		}
	}
	if h.Messages()[0].SpanID == h.Messages()[1].SpanID {
		t.Errorf("two spans share the ID %q", h.Messages()[0].SpanID)
	}
}

func TestBeginReturnsTheHostError(t *testing.T) {
	failure := errors.New("disk full")
	span, err := iohelper.Begin(t.Context(), iohelper.New(&toolkittest.Recorder{Err: failure}, iohost.ActionSynth), iohelper.SpanSynthAssembly, iohost.StackSelectionDetails{})
	if !errors.Is(err, failure) || span != nil {
		t.Errorf("Begin = %v, %v, want nil and the host's error", span, err)
	}
}

// TestDriftSpanStartsLikeDiff records the upstream defect the generated spans mirror (A.3-D2).
func TestDriftSpanStartsLikeDiff(t *testing.T) {
	if iohelper.SpanDriftApp.Start != iohelper.SpanDiffStack.Start {
		t.Error("the drift span no longer starts with the diff span's code; upstream may have fixed it")
	}
	if iohelper.SpanDriftApp.End.ID != "CDK_TOOLKIT_I4592" {
		t.Errorf("drift span ends with %s, want CDK_TOOLKIT_I4592", iohelper.SpanDriftApp.End.ID)
	}
}
