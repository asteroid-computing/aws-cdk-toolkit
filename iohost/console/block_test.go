// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package console

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

func newBlock(width, height int) (*block, *bytes.Buffer) {
	var buf bytes.Buffer
	return &block{w: &buf, size: func() (int, int) { return width, height }}, &buf
}

func TestBlockRedrawsInPlace(t *testing.T) {
	b, buf := newBlock(80, 0)
	if err := b.display([]string{"one", "two", "three"}); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "\x1b[Kone\n\x1b[Ktwo\n\x1b[Kthree\n"; got != want {
		t.Errorf("first frame = %q, want %q", got, want)
	}

	buf.Reset()
	if err := b.display([]string{"four"}); err != nil {
		t.Fatal(err)
	}
	// Up over the three lines drawn, one line of text, then the two left over blanked.
	if got, want := buf.String(), "\x1b[3A\x1b[Kfour\n\x1b[K\n\x1b[K\n"; got != want {
		t.Errorf("shorter frame = %q, want %q", got, want)
	}

	buf.Reset()
	if err := b.display([]string{"five"}); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "\x1b[3A\x1b[Kfive\n\x1b[K\n\x1b[K\n"; got != want {
		t.Errorf("the block only grows: frame = %q, want %q", got, want)
	}
}

func TestBlockSplitsLinesAndCapsHeight(t *testing.T) {
	b, buf := newBlock(80, 3)
	if err := b.display([]string{"a\nb", "c", "d"}); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "\x1b[Ka\n\x1b[Kb\n"; got != want {
		t.Errorf("frame in a 3-line terminal = %q, want the first two lines", got)
	}
}

func TestBlockCutsLinesToTheWidth(t *testing.T) {
	b, buf := newBlock(10, 0)
	if err := b.display([]string{"0123456789ABCDEF", "\x1b[31mred text that is long\x1b[39m", "short"}); err != nil {
		t.Fatal(err)
	}
	want := "\x1b[K012345678\n\x1b[K\x1b[31mred text \x1b[0m\n\x1b[Kshort\n"
	if got := buf.String(); got != want {
		t.Errorf("frame = %q, want %q", got, want)
	}
}

func TestTruncate(t *testing.T) {
	tests := []struct {
		s    string
		n    int
		want string
	}{
		{"hello", 10, "hello"},
		{"hello", 3, "hel"},
		{"héllo", 2, "hé"},
		{"\x1b[1mbold\x1b[22m", 4, "\x1b[1mbold\x1b[22m"},
		{"\x1b[1mbold\x1b[22m", 2, "\x1b[1mbo\x1b[0m"},
		{"any", 0, "any"},
	}
	for _, tt := range tests {
		if got := truncate(tt.s, tt.n); got != tt.want {
			t.Errorf("truncate(%q, %d) = %q, want %q", tt.s, tt.n, got, tt.want)
		}
	}
}

func TestBlockPrintAbove(t *testing.T) {
	b, buf := newBlock(80, 0)
	if err := b.display([]string{"[██··] (1/2)", "", "resource"}); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	err := b.printAbove(func() error {
		buf.WriteString("warning: something\n")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "\x1b[3A\x1b[J" + "warning: something\n" + "\x1b[K[██··] (1/2)\n\x1b[K\n\x1b[Kresource\n"
	if got := buf.String(); got != want {
		t.Errorf("print above = %q, want %q", got, want)
	}

	failure := errors.New("closed")
	if err := b.printAbove(func() error { return failure }); !errors.Is(err, failure) {
		t.Errorf("printAbove error = %v, want the write's error", err)
	}
}

func TestBlockClearWhenEmpty(t *testing.T) {
	b, buf := newBlock(80, 0)
	if err := b.clear(); err != nil || buf.Len() != 0 {
		t.Errorf("clearing an empty block wrote %q, err %v; want nothing", buf.String(), err)
	}
	ran := false
	if err := b.printAbove(func() error { ran = true; return nil }); err != nil || !ran || buf.Len() != 0 {
		t.Errorf("printing above an empty block: ran %v, wrote %q, err %v; want the write alone", ran, buf.String(), err)
	}
}

// TestConsoleBar checks how the host uses the bar: never on a non-terminal, and switching to a line per event when deployments overlap.
func TestConsoleBar(t *testing.T) {
	t.Run("not a terminal", func(t *testing.T) {
		var stderr bytes.Buffer
		h := &NonInteractive{Stderr: &stderr, Bar: true}
		for _, m := range loadSequence(t, "testdata/history/failed.json").messages() {
			if err := h.Notify(t.Context(), m); err != nil {
				t.Fatal(err)
			}
		}
		if h.bar != nil || !strings.Contains(stderr.String(), "stack-name | 0/2 |") {
			t.Errorf("with Bar on a buffer: bar %v, output %q; want history lines", h.bar != nil, stderr.String())
		}
	})

	t.Run("overlap falls back", func(t *testing.T) {
		var stderr, term bytes.Buffer
		h := &NonInteractive{Stderr: &stderr, Bar: true}
		// Stand in for a terminal: install the bar as newBar would.
		h.barReady = true
		h.bar = newCurrentPrinter(&term, func() (int, int) { return 100, 0 }, false, (&fakeClock{}).now, time.UTC)

		msgs := loadSequence(t, "testdata/history/failed.json").messages()
		if err := h.Notify(t.Context(), msgs[0]); err != nil { // first deployment starts on the bar
			t.Fatal(err)
		}
		if err := h.Notify(t.Context(), msgs[1]); err != nil {
			t.Fatal(err)
		}
		if err := h.Notify(t.Context(), iohost.Message{Level: iohost.LevelWarn, Text: "a warning"}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(term.String(), "\x1b[J") || !strings.Contains(stderr.String(), "a warning\n") {
			t.Errorf("warning during a live bar: terminal %q, stderr %q; want the bar cleared and the warning printed", term.String(), stderr.String())
		}

		if err := h.Notify(t.Context(), msgs[0]); err != nil { // a second deployment starts while the first is live
			t.Fatal(err)
		}
		if err := h.Notify(t.Context(), msgs[2]); err != nil {
			t.Fatal(err)
		}
		if !h.overlap || !strings.Contains(stderr.String(), "UPDATE_FAILED") {
			t.Errorf("after overlapping deployments: overlap %v, stderr %q; want history lines", h.overlap, stderr.String())
		}
	})
}
