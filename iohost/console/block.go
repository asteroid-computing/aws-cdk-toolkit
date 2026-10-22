// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package console

import (
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

// block is a region at the bottom of a terminal that is redrawn in place: a port of upstream's RewritableBlock.
//
// Each frame moves the cursor up over the previous frame, rewrites every line, and blanks any lines left over, so the block never leaves stale text.
// Every line is cut to the terminal width, so one line of the frame is always one line on screen and moving the cursor up by the frame's height is exact.
// Nothing reads the terminal and the cursor is never hidden: every frame ends with a newline, so an interrupted program leaves a usable terminal.
type block struct {
	w io.Writer

	// size returns the terminal's width and height, or zero for a dimension it doesn't know.
	// It is called for every frame, so the block follows a resized terminal.
	size func() (width, height int)

	height int      // the lines the block occupies on screen; it only grows, as upstream's does
	frame  []string // the last frame drawn, for redrawing after printing above the block
}

// display draws lines as the block's new frame.
func (b *block) display(lines []string) error {
	width, height := b.size()
	var fitted []string
	for _, l := range lines {
		for _, part := range strings.Split(l, "\n") {
			fitted = append(fitted, truncate(part, width-1))
		}
	}
	if height > 0 && len(fitted) >= height {
		fitted = fitted[:height-1]
	}

	var out strings.Builder
	out.WriteString(cursorUp(b.height))
	for _, l := range fitted {
		out.WriteString(eraseLine + l + "\n")
	}
	for range b.height - len(fitted) {
		out.WriteString(eraseLine + "\n")
	}
	b.height = max(b.height, len(fitted))
	b.frame = fitted
	_, err := io.WriteString(b.w, out.String())
	return err
}

// clear erases the block and leaves the cursor where it started, so ordinary output continues from there.
func (b *block) clear() error {
	if b.height == 0 {
		return nil
	}
	_, err := io.WriteString(b.w, cursorUp(b.height)+eraseBelow)
	b.height = 0
	return err
}

// printAbove clears the block, runs write to print ordinary output, and redraws the block's last frame below it.
func (b *block) printAbove(write func() error) error {
	if b.height == 0 {
		return write()
	}
	frame := b.frame
	if err := b.clear(); err != nil {
		return err
	}
	if err := write(); err != nil {
		return err
	}
	return b.display(frame)
}

const (
	eraseLine  = "\x1b[K" // erase from the cursor to the end of the line
	eraseBelow = "\x1b[J" // erase from the cursor to the end of the screen
)

func cursorUp(n int) string {
	if n <= 0 {
		return ""
	}
	return "\x1b[" + strconv.Itoa(n) + "A"
}

// truncate cuts s to at most n visible characters, keeping its ANSI escape sequences intact, and resets the style if it cut a styled line.
// Characters are counted as runes, so a line of double-width characters can still wrap; CloudFormation names and statuses are ASCII.
// A non-positive n leaves s as it is.
func truncate(s string, n int) string {
	if n <= 0 {
		return s
	}
	visible, styled := 0, false
	for i := 0; i < len(s); {
		if s[i] == '\x1b' && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
				j++
			}
			i, styled = j+1, true
			continue
		}
		if visible == n {
			if styled {
				return s[:i] + "\x1b[0m"
			}
			return s[:i]
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
		visible++
	}
	return s
}
