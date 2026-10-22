// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package console

import (
	"bytes"
	"encoding/json/v2"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

var update = flag.Bool("update", false, "rewrite the golden files from the current output")

// sequence is one recorded deployment: a start message, its stack events, and a stop message.
type sequence struct {
	Start      iohost.StackMonitoringControlEvent
	Activities []iohost.StackActivity

	// QuietSecondsBeforeStop is how long the deployment waits after its last event before it stops.
	QuietSecondsBeforeStop int
}

func loadSequence(t *testing.T, path string) sequence {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var s sequence
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return s
}

// messages turns a sequence into the host messages that carry it.
func (s sequence) messages() []iohost.Message {
	msgs := []iohost.Message{iohost.ToolkitI5501.Msg("", s.Start)}
	for _, a := range s.Activities {
		msgs = append(msgs, iohost.ToolkitI5502.Msg("", a))
	}
	return msgs
}

// fakeClock starts at the first event's time and moves only when told.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

// runHistory feeds a sequence through a history printer and returns what it printed.
func runHistory(s sequence, color bool) string {
	clock := &fakeClock{t: time.Date(2026, 9, 28, 14, 2, 11, 0, time.UTC)}
	p := newHistoryPrinter(color, clock.now, time.UTC)
	var out strings.Builder
	for _, m := range s.messages() {
		out.WriteString(p.notify(m))
	}
	clock.t = clock.t.Add(time.Duration(s.QuietSecondsBeforeStop) * time.Second)
	out.WriteString(p.notify(iohost.ToolkitI5503.Msg("", s.Start)))
	return out.String()
}

// TestHistoryGolden runs every sequence in testdata/history, plain and in colour, against its golden output.
// Run `go test ./iohost/console -update` to rewrite the golden files after an intended change, then review the diff.
func TestHistoryGolden(t *testing.T) {
	paths, err := filepath.Glob("testdata/history/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no sequences in testdata/history: %v", err)
	}
	for _, path := range paths {
		for _, color := range []bool{false, true} {
			name := strings.TrimSuffix(filepath.Base(path), ".json")
			golden := strings.TrimSuffix(path, ".json") + ".golden"
			if color {
				name += "/color"
				golden = strings.TrimSuffix(path, ".json") + ".color.golden"
			}
			t.Run(name, func(t *testing.T) {
				got := runHistory(loadSequence(t, path), color)
				if *update {
					if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
						t.Fatal(err)
					}
					return
				}
				want, err := os.ReadFile(golden)
				if err != nil {
					t.Fatalf("%v (run with -update to create it)", err)
				}
				if got != string(want) {
					t.Errorf("output differs from %s\ngot:\n%s\nwant:\n%s", golden, got, want)
				}
			})
		}
	}
}

// TestHistoryUpstreamCases checks the facts upstream's own tests assert, so the golden files can't quietly drift from them.
func TestHistoryUpstreamCases(t *testing.T) {
	run := func(name string) string {
		return runHistory(loadSequence(t, "testdata/history/"+name+".json"), false)
	}

	if got, want := run("in-progress"), "stack-name | 0/4 | 14:02:11 | CREATE_IN_PROGRESS      | AWS::CloudFormation::Stack | stack1 \n"; got != want {
		t.Errorf("in-progress:\ngot  %q\nwant %q", got, want)
	}

	failed := run("failed")
	for _, want := range []string{
		"stack-name | 0/2 | 14:02:11 | UPDATE_FAILED           | AWS::CloudFormation::Stack | stack1 \n",
		"\nFailed resources:\nstack-name | 14:02:11 | UPDATE_FAILED           | AWS::CloudFormation::Stack | stack1 \n",
	} {
		if !strings.Contains(failed, want) {
			t.Errorf("failed: output lacks %q:\n%s", want, failed)
		}
	}

	update := run("delete-failed-during-update")
	for _, want := range []string{"DELETE_FAILED (skipped)", "(this will take a few minutes to recover)", "failed to delete but were skipped"} {
		if !strings.Contains(update, want) {
			t.Errorf("delete-failed-during-update: output lacks %q", want)
		}
	}
	for _, unwanted := range []string{"Resource cannot be deleted", "line1", "line2", "Failed resources:"} {
		if strings.Contains(update, unwanted) {
			t.Errorf("delete-failed-during-update: output contains %q", unwanted)
		}
	}

	create := run("delete-failed-during-create")
	for _, want := range []string{"Resource cannot be deleted", "line1", "Failed resources:"} {
		if !strings.Contains(create, want) {
			t.Errorf("delete-failed-during-create: output lacks %q", want)
		}
	}
	if strings.Contains(create, "(skipped)") {
		t.Error("delete-failed-during-create: output contains (skipped)")
	}

	hook := run("hook-failure")
	if want := "stack1 The following hook(s) failed: hook1 : stack1 must obey certain rules\n"; strings.Count(hook, want) != 2 {
		t.Errorf("hook-failure: want the combined reason on the event line and in the recap:\n%s", hook)
	}
}

// TestHistoryDoesNotModifyEvents checks the printer leaves payloads alone, where upstream appends hook reasons to the event in place.
func TestHistoryDoesNotModifyEvents(t *testing.T) {
	s := loadSequence(t, "testdata/history/hook-failure.json")
	runHistory(s, false)
	if got := *s.Activities[1].Event.ResourceStatusReason; got != "The following hook(s) failed: hook1" {
		t.Errorf("event reason = %q after printing, want it unchanged", got)
	}
}

func TestTrackerInProgressOrder(t *testing.T) {
	var tr tracker
	tr.start(iohost.StackMonitoringControlEvent{})
	for _, step := range []struct{ id, status string }{
		{"A", "CREATE_IN_PROGRESS"},
		{"B", "CREATE_IN_PROGRESS"},
		{"C", "CREATE_IN_PROGRESS"},
		{"A", "CREATE_COMPLETE"},
		{"B", "UPDATE_IN_PROGRESS"}, // already present: keeps its place
		{"A", "UPDATE_IN_PROGRESS"}, // re-added after deletion: moves to the end
	} {
		var a iohost.StackActivity
		if err := json.Unmarshal([]byte(`{"Event":{"LogicalResourceId":"`+step.id+`","ResourceStatus":"`+step.status+`"}}`), &a); err != nil {
			t.Fatal(err)
		}
		tr.add(a)
	}
	if got := strings.Join(tr.inProgressKeys, ","); got != "B,C,A" {
		t.Errorf("in-progress order = %s, want B,C,A (upstream's object key order)", got)
	}
}

// TestConsoleRoutesStackActivity checks the host sends stack activity to the history printer whatever its level, on the info stream.
func TestConsoleRoutesStackActivity(t *testing.T) {
	var stdout, stderr bytes.Buffer
	h := &NonInteractive{Stdout: &stdout, Stderr: &stderr, Level: iohost.LevelError}
	for _, m := range loadSequence(t, "testdata/history/failed.json").messages() {
		if err := h.Notify(t.Context(), m); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.Notify(t.Context(), iohost.ToolkitI5503.Msg("", iohost.StackMonitoringControlEvent{})); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr.String(), "UPDATE_FAILED") || !strings.Contains(stderr.String(), "Failed resources:") {
		t.Errorf("stderr = %q, want the history printer's lines despite the error threshold", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want nothing outside CI", stdout.String())
	}
}
