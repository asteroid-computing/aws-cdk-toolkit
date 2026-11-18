// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package assets

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

type line struct {
	stderr bool
	text   string
}

func runLines(t *testing.T, ctx context.Context, argv []string) (string, []line, error) {
	t.Helper()
	var lines []line
	out, err := run(ctx, argv, func(stderr bool, text string) error {
		lines = append(lines, line{stderr, text})
		return nil
	})
	return out, lines, err
}

func TestRun(t *testing.T) {
	tool := script(t, t.TempDir(), "tool", "echo one\necho two >&2\nprintf 'three\\r\\nfour'\n")
	out, lines, err := runLines(t, t.Context(), []string{tool})
	if err != nil {
		t.Fatal(err)
	}
	if out != "one\nthree\r\nfour" {
		t.Errorf("output = %q", out)
	}
	slices.SortStableFunc(lines, func(a, b line) int {
		switch {
		case a.stderr == b.stderr:
			return 0
		case a.stderr:
			return 1
		}
		return -1
	})
	if want := []line{{false, "one"}, {false, "three"}, {false, "four"}, {true, "two"}}; !slices.Equal(lines, want) {
		t.Errorf("lines = %v, want %v", lines, want)
	}
}

func TestRunFailure(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		body, want string
	}{
		{"echo '  bad thing  ' >&2\nexit 2\n", " exited with error code 2: bad thing"},
		{"exit 1\n", " exited with error code 1"},
		{"kill -9 $$\n", " exited with signal SIGKILL"},
	} {
		tool := script(t, dir, "tool", tc.body)
		_, _, err := runLines(t, t.Context(), []string{tool, "an arg"})
		if want := tool + " 'an arg'" + tc.want; err == nil || err.Error() != want {
			t.Errorf("error = %v, want %q", err, want)
		}
	}
}

func TestRunCannotStart(t *testing.T) {
	_, _, err := runLines(t, t.Context(), []string{filepath.Join(t.TempDir(), "missing")})
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("error = %v, want the system's", err)
	}
	if _, _, err := runLines(t, t.Context(), []string{"no-such-command-anywhere"}); !errors.Is(err, exec.ErrNotFound) {
		t.Errorf("error = %v, want the system's", err)
	}
}

func TestRunLineErrorStops(t *testing.T) {
	tool := script(t, t.TempDir(), "tool", "echo one\nsleep 30\n")
	stop := errors.New("stop")
	start := time.Now()
	_, err := run(t.Context(), []string{tool}, func(bool, string) error { return stop })
	if err != stop {
		t.Errorf("error = %v, want the line handler's", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("run took %v after the handler failed", d)
	}
}

// Cancelling kills the command's whole process group, and nothing it started runs on (G.10).
func TestRunCancelled(t *testing.T) {
	dir := t.TempDir()
	late := filepath.Join(dir, "late")
	// The background subshell prints "started" only after its last fork, so the cancellation never lands while a process is being forked.
	// A process forked while the group is being killed can escape the kill and hold the output open until it exits, which made this test flaky when the main script printed "started" as the subshell forked sleep.
	tool := script(t, dir, "tool", "(sleep 2 & echo started; wait; echo late > '"+late+"') &\nwait\n")
	ctx, cancel := context.WithCancel(t.Context())
	var cancelled time.Time
	_, err := run(ctx, []string{tool}, func(_ bool, text string) error {
		if text == "started" {
			cancelled = time.Now()
			cancel()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want the cancellation", err)
	}
	// A run that waited for the background processes would take the 2s of their sleep.
	if d := time.Since(cancelled); d > time.Second {
		t.Errorf("run took %v to return after cancellation", d)
	}
	// The sleep started before "started" was printed, so the subshell, had it lived, would have written by now.
	time.Sleep(2500 * time.Millisecond)
	if _, err := os.Stat(late); err == nil {
		t.Error("a process the command started ran on after cancellation")
	}
}

func TestRunEmptyArgv(t *testing.T) {
	for _, argv := range [][]string{nil, {}, {""}} {
		if _, _, err := runLines(t, t.Context(), argv); err == nil || err.Error() != "run() requires a non-empty argv" {
			t.Errorf("run(%q) = %v", argv, err)
		}
	}
}

func TestDisplayEscape(t *testing.T) {
	for _, tc := range []struct{ arg, posix, windows string }{
		{"plain-arg_1.0:a@b/c=d,e+f%g", "plain-arg_1.0:a@b/c=d,e+f%g", `"plain-arg_1.0:a@b/c=d,e+f%g"`},
		{"two words", "'two words'", `"two words"`},
		{"it's", `'it'"'"'s'`, `"it's"`},
		{`C:\dir\x.exe`, `'C:\dir\x.exe'`, `C:\dir\x.exe`},
		{`say "hi"`, `'say "hi"'`, `"say \"hi\""`},
		{`back\"slash`, `'back\"slash'`, `"back\\\"slash"`},
		{`trail\`, `'trail\'`, `trail\`},
		{`two trail\`, `'two trail\'`, `"two trail\\"`},
		{"", "''", `""`},
	} {
		if got := posixDisplayEscape(tc.arg); got != tc.posix {
			t.Errorf("posixDisplayEscape(%q) = %q, want %q", tc.arg, got, tc.posix)
		}
		if got := windowsDisplayEscape(tc.arg); got != tc.windows {
			t.Errorf("windowsDisplayEscape(%q) = %q, want %q", tc.arg, got, tc.windows)
		}
	}
}
