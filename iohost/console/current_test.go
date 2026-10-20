// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package console

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// runCurrent feeds a sequence through a bar printer at the given terminal width and returns each frame's lines and the final output after stop.
func runCurrent(s sequence, width int, color bool) string {
	clock := &fakeClock{t: time.Date(2026, 9, 28, 14, 2, 11, 0, time.UTC)}
	var w bytes.Buffer
	p := newCurrentPrinter(&w, func() (int, int) { return width, 0 }, color, clock.now, time.UTC)

	var out strings.Builder
	for i, m := range s.messages() {
		if err := p.notify(m); err != nil {
			panic(err)
		}
		if i == 0 {
			continue // the start message draws nothing
		}
		fmt.Fprintf(&out, "--- frame %d\n", i)
		for _, l := range p.block.frame {
			out.WriteString(l + "\n")
		}
		clock.t = clock.t.Add(time.Second)
	}
	w.Reset()
	if err := p.notify(iohost.ToolkitI5503.Msg("", s.Start)); err != nil {
		panic(err)
	}
	// The stop output starts by clearing the view; show it readably.
	out.WriteString("--- stop\n" + strings.ReplaceAll(w.String(), "\x1b[", "ESC["))
	return out.String()
}

// TestCurrentGolden renders every sequence in testdata/history as bar frames at a width of 100 columns, against testdata/current.
// Run `go test ./iohost/console -update` to rewrite the golden files after an intended change, then review the diff.
func TestCurrentGolden(t *testing.T) {
	paths, err := filepath.Glob("testdata/history/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no sequences in testdata/history: %v", err)
	}
	for _, path := range paths {
		for _, color := range []bool{false, true} {
			base := strings.TrimSuffix(filepath.Base(path), ".json")
			name, golden := base, filepath.Join("testdata/current", base+".golden")
			if color {
				name, golden = base+"/color", filepath.Join("testdata/current", base+".color.golden")
			}
			t.Run(name, func(t *testing.T) {
				got := runCurrent(loadSequence(t, path), 100, color)
				if *update {
					if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
						t.Fatal(err)
					}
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

// TestCurrentExpressMode ports upstream's four Express Mode cases: a CREATE or UPDATE that completed while still stabilizing shows its reason; a DELETE or an in-progress resource doesn't.
func TestCurrentExpressMode(t *testing.T) {
	tests := []struct {
		status types.ResourceStatus
		reason string
		shown  bool
	}{
		{types.ResourceStatusCreateComplete, "Resource creation Initiated, stabilizing", true},
		{types.ResourceStatusUpdateComplete, "Resource update Initiated, stabilizing", true},
		{types.ResourceStatusDeleteComplete, "Resource deletion reason", false},
		{types.ResourceStatusCreateInProgress, "Resource creation Initiated", false},
	}
	for _, tt := range tests {
		t.Run(string(tt.status), func(t *testing.T) {
			ts := time.Date(2026, 9, 28, 14, 2, 11, 0, time.UTC)
			a := iohost.StackActivity{
				Deployment: "test",
				Event: types.StackEvent{
					LogicalResourceId: new("MyResource"), ResourceStatus: tt.status, ResourceStatusReason: new(tt.reason),
					Timestamp: &ts, ResourceType: new("AWS::S3::Bucket"), StackId: new("stack-id"), EventId: new("event-id"),
					StackName: new("stack-name"), PhysicalResourceId: new("physical-id"),
				},
				Progress: iohost.StackProgress{Completed: 1, Total: 2, Formatted: "1/2"},
			}
			clock := &fakeClock{t: ts}
			var w bytes.Buffer
			p := newCurrentPrinter(&w, func() (int, int) { return 200, 0 }, false, clock.now, time.UTC)
			if err := p.notify(iohost.ToolkitI5501.Msg("", iohost.StackMonitoringControlEvent{StackName: "stack-name"})); err != nil {
				t.Fatal(err)
			}
			if err := p.notify(iohost.ToolkitI5502.Msg("", a)); err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(w.String(), tt.reason); got != tt.shown {
				t.Errorf("reason shown = %v, want %v:\n%s", got, tt.shown, w.String())
			}
			if tt.shown {
				// The stabilizing row disappears on the first redraw after two seconds.
				clock.t = clock.t.Add(stabilizingDisplay + time.Millisecond)
				if strings.Contains(strings.Join(p.view(200), "\n"), tt.reason) {
					t.Error("stabilizing row still shown after two seconds")
				}
			}
		})
	}
}

func TestProgressBar(t *testing.T) {
	tests := []struct {
		completed, total int
		rollingBack      bool
		want             string
	}{
		{0, 0, false, ""},
		{0, 4, false, "[" + strings.Repeat("·", 18) + "] (0/4)"},
		{1, 3, false, "[██████" + strings.Repeat("·", 12) + "] (1/3)"},
		{1, 7, false, "[██▌" + strings.Repeat("·", 15) + "] (1/7)"},
		{9, 7, false, "[" + strings.Repeat("█", 18) + "] (9/7)"},
	}
	for _, tt := range tests {
		p := &currentPrinter{}
		p.progress = &iohost.StackProgress{Completed: tt.completed, Total: tt.total}
		if got := p.progressBar(20); got != tt.want {
			t.Errorf("progressBar(20) at %d/%d = %q, want %q", tt.completed, tt.total, got, tt.want)
		}
	}

	p := &currentPrinter{color: true}
	p.progress = &iohost.StackProgress{Completed: 1, Total: 2}
	if got := p.progressBar(12); !strings.HasPrefix(got, "[\x1b[32m█████\x1b[39m") {
		t.Errorf("progress bar = %q, want the filled part green", got)
	}
	p.rollingBack = true
	if got := p.progressBar(12); !strings.HasPrefix(got, "[\x1b[33m█████\x1b[39m") {
		t.Errorf("progress bar while rolling back = %q, want the filled part yellow", got)
	}
}

func TestShorten(t *testing.T) {
	path := "MyStack/SomeVeryLongConstructName/AnotherLongChild/Resource"
	if got, want := shorten(40, path), path[:18]+"..."+path[len(path)-18:]; got != want || len(got) != 39 {
		t.Errorf("shorten(40, %q) = %q", path, got)
	}
	if got := shorten(40, "Short/Path"); got != "Short/Path" {
		t.Errorf("shorten kept a short path as %q", got)
	}
}
