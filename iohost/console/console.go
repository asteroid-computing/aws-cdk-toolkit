// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package console provides hosts that write the toolkit's messages to a terminal or a log stream: a Go port of upstream's NonInteractiveIoHost.
//
// [Default] is the host the toolkit uses when its caller passes none.
// It is the one place in this module that reads the process environment (the standard streams, the CI and NO_COLOR variables and those that CI systems set, and whether stdout is a terminal), because it stands in for a caller who has not said how output should look.
// Everything it decides can be overridden by building a [NonInteractive] directly.
package console

import (
	"context"
	"io"
	"os"
	"sync"
	"time"

	"golang.org/x/term"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// NonInteractive is a Host that writes messages as lines of text and answers every request with its default, as upstream's NonInteractiveIoHost does.
//
// Messages below Level are dropped.
// Results go to Stdout and errors to Stderr; every other level goes to Stderr, or to Stdout when CI is set.
// Debug and trace lines are prefixed with the time the message was sent, as [15:04:05] in the local time zone.
//
// Every request is answered with its default, and reported as a message with [iohost.Request.DefaultNote] appended.
// That includes confirming security-sensitive changes before a deployment: a program that must not approve those unattended answers the request itself, for example by wrapping the host.
//
// The zero value writes to os.Stdout and os.Stderr at info level, without colour.
// A NonInteractive is safe for concurrent use, and each message is written in a single Write, so concurrent messages never interleave within a line.
// It must not be copied after first use.
type NonInteractive struct {
	// Stdout and Stderr receive the output; nil means os.Stdout and os.Stderr.
	Stdout io.Writer
	Stderr io.Writer

	// Level is the least severe level written.
	Level iohost.Level

	// CI sends everything but errors to Stdout, as CI systems expect.
	CI bool

	// Color colours lines by level: errors red, warnings yellow, debug and trace grey.
	Color bool

	// Bar shows each deployment as a live view redrawn in place, with a progress bar and the resources in progress, instead of a line per CloudFormation event.
	// It takes effect only where the view can work, as upstream's CLI decides: the info stream is a terminal that processes ANSI escapes, CI is not set, and Level is above debug.
	// Otherwise, and for the rest of the host's life once two deployments overlap, deployments are shown a line per event.
	Bar bool

	mu       sync.Mutex
	history  *historyPrinter // created on the first stack-activity message that doesn't go to the bar
	bar      *currentPrinter // created on the first stack-activity message when Bar can take effect
	barReady bool            // whether the bar has been decided on
	barLive  bool            // a deployment is on the bar now
	overlap  bool            // two deployments overlapped, so the bar is no longer used
}

// Default returns the host the toolkit uses when its caller passes none: a NonInteractive at info level whose CI and Color settings come from the environment.
//
// CI is set, as upstream's isCI detects it, when the CI environment variable is set to anything but "false" or "0", or, when CI is unset, when a variable that one of the CI systems upstream knows sets is set and not empty, such as GITHUB_ACTION or CODEBUILD_BUILD_ID.
// Color is set when stdout is a terminal and NO_COLOR is unset or empty.
func Default() *NonInteractive {
	return &NonInteractive{
		CI:    isCI(),
		Color: term.IsTerminal(int(os.Stdout.Fd())) && os.Getenv("NO_COLOR") == "",
	}
}

// ciSystemVariables are the environment variables that tell the CI systems upstream knows apart, those of its CI_SYSTEMS: Azure DevOps, TeamCity, GitHub Actions, CodeBuild, CircleCI, Jenkins, Atlassian Bamboo, BuildKite, Travis CI and Heroku CI.
var ciSystemVariables = []string{"TF_BUILD", "TEAMCITY_VERSION", "GITHUB_ACTION", "CODEBUILD_BUILD_ID", "CIRCLECI", "EXECUTOR_NUMBER", "bamboo_buildKey", "BUILDKITE", "TRAVIS", "HEROKU_TEST_RUN_ID"}

// isCI reports whether the process runs in CI: upstream's isCI.
func isCI() bool {
	if ci, set := os.LookupEnv("CI"); set {
		return ci != "false" && ci != "0"
	}
	for _, v := range ciSystemVariables {
		if os.Getenv(v) != "" {
			return true
		}
	}
	return false
}

// Notify writes msg, unless its level is below h.Level.
// It returns the writer's error.
//
// The stack-activity messages (CDK_TOOLKIT_I5501 to I5503) go to a history printer, which writes one line per CloudFormation event and a recap of failures at the end, whatever h.Level is.
func (h *NonInteractive) Notify(_ context.Context, msg iohost.Message) error {
	if iohost.ToolkitI5501.Is(msg) || iohost.ToolkitI5502.Is(msg) || iohost.ToolkitI5503.Is(msg) {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.activity(msg)
	}
	if msg.Level < h.Level {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	write := func() error {
		_, err := io.WriteString(h.writer(msg.Level), h.format(msg))
		return err
	}
	if h.barLive {
		// Print above the live view, so the message doesn't land inside it.
		return h.bar.block.printAbove(write)
	}
	return write()
}

// activity sends a stack-activity message to the bar or the history printer; h.mu is held.
func (h *NonInteractive) activity(msg iohost.Message) error {
	if !h.barReady {
		h.barReady = true
		h.bar = h.newBar()
	}
	if h.bar != nil && !h.overlap {
		if iohost.ToolkitI5501.Is(msg) && h.barLive {
			// A second deployment while one is live: one view can't show both, so switch to a line per event, as upstream's CLI does under concurrency.
			h.overlap, h.barLive = true, false
			if err := h.bar.block.clear(); err != nil {
				return err
			}
		} else {
			h.barLive = !iohost.ToolkitI5503.Is(msg)
			return h.bar.notify(msg)
		}
	}
	if h.history == nil {
		h.history = newHistoryPrinter(h.Color, time.Now, time.Local)
	}
	out := h.history.notify(msg)
	if out == "" {
		return nil
	}
	_, err := io.WriteString(h.writer(iohost.LevelInfo), out)
	return err
}

// newBar returns the bar printer, or nil when Bar is off or the bar can't work on this output.
func (h *NonInteractive) newBar() *currentPrinter {
	if !h.Bar || h.CI || h.Level <= iohost.LevelDebug {
		return nil
	}
	f, ok := h.writer(iohost.LevelInfo).(*os.File)
	if !ok || !term.IsTerminal(int(f.Fd())) || !enableVT(f) {
		return nil
	}
	size := func() (int, int) {
		w, ht, err := term.GetSize(int(f.Fd()))
		if err != nil {
			return 0, 0
		}
		return w, ht
	}
	return newCurrentPrinter(f, size, h.Color, time.Now, time.Local)
}

// Request reports req with its default-response note, and answers with the default.
func (h *NonInteractive) Request(ctx context.Context, req iohost.Request) (any, error) {
	msg := req.Message
	msg.Text += " " + req.DefaultNote()
	return nil, h.Notify(ctx, msg)
}

// writer applies upstream's stream policy.
func (h *NonInteractive) writer(level iohost.Level) io.Writer {
	stdout, stderr := h.Stdout, h.Stderr
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	switch {
	case level == iohost.LevelError:
		return stderr
	case level == iohost.LevelResult, h.CI:
		return stdout
	default:
		return stderr
	}
}

func (h *NonInteractive) format(msg iohost.Message) string {
	text := msg.Text
	switch msg.Level {
	case iohost.LevelError:
		text = paint(h.Color, red, text)
	case iohost.LevelWarn:
		text = paint(h.Color, yellow, text)
	case iohost.LevelDebug, iohost.LevelTrace:
		text = paint(h.Color, grey, text)
	}
	if msg.Level == iohost.LevelDebug || msg.Level == iohost.LevelTrace {
		text = "[" + msg.Time.Local().Format("15:04:05") + "] " + text
	}
	return text + "\n"
}
