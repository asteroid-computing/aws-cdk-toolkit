// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package console_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/term"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost/console"
)

func newHost(ci, color bool) (*console.NonInteractive, *bytes.Buffer, *bytes.Buffer) {
	var stdout, stderr bytes.Buffer
	return &console.NonInteractive{Stdout: &stdout, Stderr: &stderr, CI: ci, Color: color}, &stdout, &stderr
}

func TestStreamPolicy(t *testing.T) {
	levels := []iohost.Level{iohost.LevelInfo, iohost.LevelWarn, iohost.LevelResult, iohost.LevelError}
	tests := []struct {
		name       string
		ci         bool
		wantStdout string
		wantStderr string
	}{
		{"terminal", false, "result\n", "info\nwarn\nerror\n"},
		{"CI", true, "info\nwarn\nresult\n", "error\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, stdout, stderr := newHost(tt.ci, false)
			for _, l := range levels {
				if err := h.Notify(t.Context(), iohost.Message{Level: l, Text: l.String()}); err != nil {
					t.Fatal(err)
				}
			}
			if stdout.String() != tt.wantStdout {
				t.Errorf("stdout = %q, want %q", stdout, tt.wantStdout)
			}
			if stderr.String() != tt.wantStderr {
				t.Errorf("stderr = %q, want %q", stderr, tt.wantStderr)
			}
		})
	}
}

func TestLevelFilter(t *testing.T) {
	h, _, stderr := newHost(false, false)
	h.Level = iohost.LevelWarn
	for _, l := range []iohost.Level{iohost.LevelTrace, iohost.LevelDebug, iohost.LevelInfo, iohost.LevelWarn} {
		if err := h.Notify(t.Context(), iohost.Message{Level: l, Text: l.String()}); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := stderr.String(), "warn\n"; got != want {
		t.Errorf("output at warn threshold = %q, want %q", got, want)
	}
}

func TestDebugAndTraceTimestamps(t *testing.T) {
	h, _, stderr := newHost(false, false)
	h.Level = iohost.LevelTrace
	sent := time.Date(2026, 9, 28, 14, 2, 11, 0, time.Local)
	for _, l := range []iohost.Level{iohost.LevelTrace, iohost.LevelDebug, iohost.LevelInfo} {
		if err := h.Notify(t.Context(), iohost.Message{Time: sent, Level: l, Text: l.String()}); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := stderr.String(), "[14:02:11] trace\n[14:02:11] debug\ninfo\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

func TestColor(t *testing.T) {
	h, stdout, stderr := newHost(false, true)
	h.Level = iohost.LevelDebug
	sent := time.Date(2026, 9, 28, 14, 2, 11, 0, time.Local)
	for _, l := range []iohost.Level{iohost.LevelDebug, iohost.LevelInfo, iohost.LevelWarn, iohost.LevelResult, iohost.LevelError} {
		if err := h.Notify(t.Context(), iohost.Message{Time: sent, Level: l, Text: l.String()}); err != nil {
			t.Fatal(err)
		}
	}
	wantStderr := "[14:02:11] \x1b[90mdebug\x1b[39m\ninfo\n\x1b[33mwarn\x1b[39m\n\x1b[31merror\x1b[39m\n"
	if stderr.String() != wantStderr {
		t.Errorf("stderr = %q, want %q", stderr, wantStderr)
	}
	if stdout.String() != "result\n" {
		t.Errorf("stdout = %q, want an uncoloured result", stdout)
	}
}

func TestRequestsTakeTheDefault(t *testing.T) {
	tests := []struct {
		req  iohost.Request
		want string
	}{
		{iohost.ToolkitI5060.Req("Do you wish to deploy these changes?", iohost.DeployConfirmationRequest{}), "Do you wish to deploy these changes? (auto-confirmed)\n"},
		{iohost.Request{Message: iohost.Message{Text: "Roll back?"}, Default: false}, "Roll back? (auto-denied)\n"},
		{iohost.SDKI1100.Req("MFA token:", iohost.MFATokenRequest{}, "123456"), "MFA token: (auto-responded with default: 123456)\n"},
	}
	for _, tt := range tests {
		h, _, stderr := newHost(false, false)
		resp, err := h.Request(t.Context(), tt.req)
		if err != nil || resp != nil {
			t.Errorf("Request = %v, %v, want nil (the default) and no error", resp, err)
		}
		if stderr.String() != tt.want {
			t.Errorf("output = %q, want %q", stderr, tt.want)
		}
	}
}

// failingWriter fails every write.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestNotifyReturnsWriteErrors(t *testing.T) {
	h := &console.NonInteractive{Stderr: failingWriter{}}
	if err := h.Notify(t.Context(), iohost.Message{Text: "x"}); err == nil || err.Error() != "broken pipe" {
		t.Errorf("Notify error = %v, want the writer's error", err)
	}
}

// TestConcurrentMessagesKeepTheirLines writes from many goroutines under -race and checks no line was split by another.
func TestConcurrentMessagesKeepTheirLines(t *testing.T) {
	h, _, stderr := newHost(false, false)
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			for range 20 {
				if err := h.Notify(context.Background(), iohost.Message{Text: "stack | CREATE_IN_PROGRESS | AWS::S3::Bucket"}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	lines := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n")
	if len(lines) != 32*20 {
		t.Fatalf("%d lines, want %d", len(lines), 32*20)
	}
	for _, l := range lines {
		if l != "stack | CREATE_IN_PROGRESS | AWS::S3::Bucket" {
			t.Fatalf("interleaved line %q", l)
		}
	}
}

func TestDefault(t *testing.T) {
	// The variables of the CI systems are cleared first, so that the test runs the same in CI as outside it.
	for _, v := range []string{"TF_BUILD", "TEAMCITY_VERSION", "GITHUB_ACTION", "CODEBUILD_BUILD_ID", "CIRCLECI", "EXECUTOR_NUMBER", "bamboo_buildKey", "BUILDKITE", "TRAVIS", "HEROKU_TEST_RUN_ID"} {
		t.Setenv(v, "")
		unsetenv(t, v)
	}
	tests := []struct {
		ci     string
		set    bool
		system string // a CI system's variable to set to "1", if any
		wantCI bool
	}{
		{"", false, "", false},
		{"true", true, "", true},
		{"1", true, "", true},
		{"", true, "", true},
		{"false", true, "", false},
		{"0", true, "", false},
		{"", false, "GITHUB_ACTION", true},
		{"", false, "bamboo_buildKey", true},
		{"", false, "HEROKU_TEST_RUN_ID", true},
		{"false", true, "GITHUB_ACTION", false},
	}
	for _, tt := range tests {
		if tt.set {
			t.Setenv("CI", tt.ci)
		} else {
			t.Setenv("CI", "")
			unsetenv(t, "CI")
		}
		if tt.system != "" {
			t.Setenv(tt.system, "1")
		}
		if got := console.Default().CI; got != tt.wantCI {
			t.Errorf("CI=%q (set %v), %s set: Default().CI = %v, want %v", tt.ci, tt.set, tt.system, got, tt.wantCI)
		}
		if tt.system != "" {
			unsetenv(t, tt.system)
		}
	}
	t.Setenv("BUILDKITE", "")
	if console.Default().CI {
		t.Error("BUILDKITE empty, CI unset: Default().CI = true, want false")
	}
	unsetenv(t, "BUILDKITE")

	terminal := term.IsTerminal(int(os.Stdout.Fd()))
	t.Setenv("NO_COLOR", "")
	if got := console.Default().Color; got != terminal {
		t.Errorf("NO_COLOR empty: Default().Color = %v, want %v (whether stdout is a terminal)", got, terminal)
	}
	t.Setenv("NO_COLOR", "1")
	if console.Default().Color {
		t.Error("NO_COLOR=1: Default().Color = true, want false")
	}
}

// unsetenv removes key for the rest of the test; call t.Setenv first so the old value is restored afterwards.
func unsetenv(t *testing.T, key string) {
	t.Helper()
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
}
