// Package console provides hosts that write the toolkit's messages to a terminal or a log stream: a Go port of upstream's NonInteractiveIoHost.
//
// [Default] is the host the toolkit uses when its caller passes none.
// It is the one place in this module that reads the process environment (the standard streams, the CI and NO_COLOR variables, and whether stdout is a terminal), because it stands in for a caller who has not said how output should look.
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

	mu      sync.Mutex
	history *historyPrinter // created on the first stack-activity message
}

// Default returns the host the toolkit uses when its caller passes none: a NonInteractive at info level whose CI and Color settings come from the environment.
//
// CI is set when the CI environment variable is set to anything but "false" or "0", as upstream detects it.
// Color is set when stdout is a terminal and NO_COLOR is unset or empty.
func Default() *NonInteractive {
	ci, set := os.LookupEnv("CI")
	return &NonInteractive{
		CI:    set && ci != "false" && ci != "0",
		Color: term.IsTerminal(int(os.Stdout.Fd())) && os.Getenv("NO_COLOR") == "",
	}
}

// Notify writes msg, unless its level is below h.Level.
// It returns the writer's error.
//
// The stack-activity messages (CDK_TOOLKIT_I5501 to I5503) go to a history printer, which writes one line per CloudFormation event and a recap of failures at the end, whatever h.Level is.
func (h *NonInteractive) Notify(_ context.Context, msg iohost.Message) error {
	if iohost.ToolkitI5501.Is(msg) || iohost.ToolkitI5502.Is(msg) || iohost.ToolkitI5503.Is(msg) {
		h.mu.Lock()
		defer h.mu.Unlock()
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
	if msg.Level < h.Level {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := io.WriteString(h.writer(msg.Level), h.format(msg))
	return err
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
