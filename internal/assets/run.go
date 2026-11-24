// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package assets

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// run runs argv as a command, never through a shell, in the process's directory, and returns its standard output, as upstream's shell does; docker commands and container image executables run through [runWith], which adds a working directory, an environment, standard input and redaction.
// Each line of its output, standard output and error alike, goes to onLine as it comes, from the calling goroutine (Epic H's EH-2); an error from onLine stops the command and is returned.
//
// The command runs in a process group of its own, killed when ctx is done, and again until it is empty, with a grace period for its pipes to close, as a CDK app runs (G.10).
// A command that can't start fails with the system's error, as upstream rethrows it; one that fails fails with upstream's text, "<command> exited with error code <n>", followed by its standard error, trimmed, when it wrote any.
func run(ctx context.Context, argv []string, onLine func(stderr bool, line string) error) (string, error) {
	return runWith(ctx, argv, runOptions{}, onLine)
}

// runOptions are what [runWith] adds to [run]: upstream's ShellOptions.
type runOptions struct {
	dir   string   // the working directory; empty for the process's
	env   []string // the environment; nil for the process's
	stdin string   // written to the command's standard input, which is empty otherwise

	// redact names the flags whose following argument is masked wherever the command line is shown, its failure message included, as upstream's redactFlags; the command still gets the real value.
	redact []string
}

// runWith is [run] with o's working directory, environment, standard input and redaction.
func runWith(ctx context.Context, argv []string, o runOptions, onLine func(stderr bool, line string) error) (string, error) {
	if len(argv) == 0 || argv[0] == "" {
		return "", textError("run() requires a non-empty argv")
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := command(runCtx, argv)
	cmd.WaitDelay = 5 * time.Second
	cmd.Dir, cmd.Env = o.dir, o.env
	if o.stdin != "" {
		cmd.Stdin = strings.NewReader(o.stdin)
	}

	lines := make(chan outputLine)
	var stdout, stderr bytes.Buffer
	outW, errW := &lineWriter{ch: lines, all: &stdout}, &lineWriter{ch: lines, all: &stderr, stderr: true}
	cmd.Stdout, cmd.Stderr = outW, errW
	if err := cmd.Start(); err != nil {
		return "", err
	}
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		outW.flush()
		errW.flush()
		close(lines)
	}()
	var lineErr error
	for l := range lines {
		if lineErr == nil {
			if lineErr = onLine(l.stderr, l.text); lineErr != nil {
				cancel()
			}
		}
	}
	// The channel is closed after Wait returns, so waitErr is set.

	if lineErr != nil {
		return "", lineErr
	}
	display := renderForDisplay(redactArgs(argv, o.redact))
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("%s: %w", display, err)
	}
	if waitErr == nil || (errors.Is(waitErr, exec.ErrWaitDelay) && cmd.ProcessState.Success()) {
		return stdout.String(), nil
	}
	exitErr, ok := errors.AsType[*exec.ExitError](waitErr)
	if !ok {
		return "", waitErr
	}
	msg := fmt.Sprintf("%s exited with error code %d", display, exitErr.ExitCode())
	if exitErr.ExitCode() < 0 {
		msg = fmt.Sprintf("%s exited with signal %s", display, signalName(exitErr.ProcessState))
	}
	if s := strings.TrimSpace(stderr.String()); s != "" {
		msg += ": " + s
	}
	return "", &processFailed{exitCode: exitErr.ExitCode(), msg: msg}
}

// processFailed is a command's failure, with upstream's text: upstream's ProcessFailed.
type processFailed struct {
	exitCode int // -1 when a signal ended the command
	msg      string
}

func (e *processFailed) Error() string { return e.msg }

// outputLine is one line of a command's output.
type outputLine struct {
	text   string
	stderr bool
}

// lineWriter keeps everything written to it in all, and splits it into lines, without their line endings, which it sends to ch.
type lineWriter struct {
	ch     chan<- outputLine
	all    *bytes.Buffer
	stderr bool

	mu  sync.Mutex
	buf []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.all.Write(p)
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		w.send(bytes.TrimSuffix(w.buf[:i], []byte("\r")))
		w.buf = w.buf[i+1:]
	}
	return len(p), nil
}

// flush sends the last line, if it had no line ending.
func (w *lineWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.send(w.buf)
		w.buf = nil
	}
}

func (w *lineWriter) send(line []byte) {
	w.ch <- outputLine{text: strings.ToValidUTF8(string(line), "�"), stderr: w.stderr}
}

// redactArgs returns a copy of argv with the argument after each of flags masked, as upstream's redactSensitiveArgs does: the key of a key=value argument is kept, and everything after its first =, or the whole argument when it has none, is replaced with <redacted>.
func redactArgs(argv, flags []string) []string {
	out := slices.Clone(argv)
	for i := 0; i < len(out)-1; i++ {
		if slices.Contains(flags, out[i]) {
			i++
			if k, _, ok := strings.Cut(out[i], "="); ok {
				out[i] = k + "=<redacted>"
			} else {
				out[i] = "<redacted>"
			}
		}
	}
	return out
}

// displaySafe matches an argument that needs no quoting to be read back, on any platform: upstream's DISPLAY_SAFE.
var displaySafe = regexp.MustCompile(`^[A-Za-z0-9_%+=:,.@/-]+$`)

// renderForDisplay returns argv as the platform's shell would read it, for messages, as upstream's renderForDisplay does: an argument with anything but safe characters is single-quoted on POSIX systems, and double-quoted as MSVC reads arguments on Windows.
// It is never executed.
func renderForDisplay(argv []string) string {
	escape := posixDisplayEscape
	if runtime.GOOS == "windows" {
		escape = windowsDisplayEscape
	}
	out := make([]string, len(argv))
	for i, a := range argv {
		out[i] = escape(a)
	}
	return strings.Join(out, " ")
}

func posixDisplayEscape(a string) string {
	if displaySafe.MatchString(a) {
		return a
	}
	return "'" + strings.ReplaceAll(a, "'", `'"'"'`) + "'"
}

var (
	quotePrecededBy   = regexp.MustCompile(`(\\*)"`)
	trailingBackslash = regexp.MustCompile(`(\\+)$`)
)

func windowsDisplayEscape(a string) string {
	if displaySafe.MatchString(strings.ReplaceAll(a, `\`, "/")) && !strings.Contains(a, "%") {
		return a
	}
	// Backslashes are doubled only before a quote, and quotes are escaped.
	escaped := quotePrecededBy.ReplaceAllString(a, `$1$1\"`)
	escaped = trailingBackslash.ReplaceAllString(escaped, "$1$1")
	return `"` + escaped + `"`
}
