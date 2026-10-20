// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package iohost_test

import (
	"bytes"
	"encoding/json/v2"
	"log/slog"
	"testing"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// logRecords runs send against a SlogHost logging JSON at debug level, and returns the decoded records.
func logRecords(t *testing.T, withData bool, send func(h *iohost.SlogHost)) []map[string]any {
	t.Helper()
	var buf bytes.Buffer
	h := iohost.NewSlogHost(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	h.WithData = withData
	send(h)

	var records []map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var r map[string]any
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatalf("decoding %s: %v", line, err)
		}
		records = append(records, r)
	}
	return records
}

func TestSlogHostNotify(t *testing.T) {
	sent := time.Date(2026, 9, 28, 14, 2, 11, 0, time.UTC)
	records := logRecords(t, false, func(h *iohost.SlogHost) {
		msg := iohost.Message{Time: sent, Level: iohost.LevelWarn, Action: iohost.ActionDeploy, Code: "CDK_TOOLKIT_W5021", Text: "stack is empty", SpanID: "SPAN1", Data: "payload"}
		if err := h.Notify(t.Context(), msg); err != nil {
			t.Fatal(err)
		}
		if err := h.Notify(t.Context(), iohost.Message{Time: sent, Level: iohost.LevelTrace, Text: "below the handler's level"}); err != nil {
			t.Fatal(err)
		}
	})
	if len(records) != 1 {
		t.Fatalf("%d records, want 1 (trace is below debug)", len(records))
	}
	r := records[0]
	want := map[string]any{"time": "2026-09-28T14:02:11Z", "level": "WARN", "msg": "stack is empty", "action": "deploy", "code": "CDK_TOOLKIT_W5021", "span": "SPAN1"}
	for k, v := range want {
		if r[k] != v {
			t.Errorf("record[%q] = %v, want %v", k, r[k], v)
		}
	}
	if _, ok := r["data"]; ok {
		t.Error("record has data, want it left out by default")
	}
}

func TestSlogHostLevels(t *testing.T) {
	records := logRecords(t, false, func(h *iohost.SlogHost) {
		for _, l := range []iohost.Level{iohost.LevelDebug, iohost.LevelInfo, iohost.LevelResult, iohost.LevelError} {
			if err := h.Notify(t.Context(), iohost.Message{Level: l, Text: l.String()}); err != nil {
				t.Fatal(err)
			}
		}
	})
	want := []string{"DEBUG", "INFO", "WARN+2", "ERROR"}
	for i, r := range records {
		if r["level"] != want[i] {
			t.Errorf("%s logged at %v, want %s", r["msg"], r["level"], want[i])
		}
	}
}

func TestSlogHostWithData(t *testing.T) {
	records := logRecords(t, true, func(h *iohost.SlogHost) {
		if err := h.Notify(t.Context(), iohost.Message{Text: "synthesized", Data: map[string]int{"stacks": 2}}); err != nil {
			t.Fatal(err)
		}
	})
	data, ok := records[0]["data"].(map[string]any)
	if !ok || data["stacks"] != float64(2) {
		t.Errorf("record data = %v, want the payload", records[0]["data"])
	}
}

func TestSlogHostRequest(t *testing.T) {
	var resp any
	records := logRecords(t, false, func(h *iohost.SlogHost) {
		var err error
		resp, err = h.Request(t.Context(), iohost.ToolkitI5060.Req("Do you wish to deploy these changes?", iohost.DeployConfirmationRequest{}))
		if err != nil {
			t.Fatal(err)
		}
	})
	if resp != nil {
		t.Errorf("Request = %v, want nil (the default)", resp)
	}
	if got, want := records[0]["msg"], "Do you wish to deploy these changes? (auto-confirmed)"; got != want {
		t.Errorf("logged %q, want %q", got, want)
	}
}

func TestDefaultNote(t *testing.T) {
	tests := []struct {
		def  any
		want string
	}{
		{true, "(auto-confirmed)"},
		{false, "(auto-denied)"},
		{"eu-west-2", "(auto-responded with default: eu-west-2)"},
	}
	for _, tt := range tests {
		if got := (iohost.Request{Default: tt.def}).DefaultNote(); got != tt.want {
			t.Errorf("DefaultNote with default %v = %q, want %q", tt.def, got, tt.want)
		}
	}
}
