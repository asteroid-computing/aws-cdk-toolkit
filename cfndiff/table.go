// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

import (
	"strings"
	"unicode/utf8"
)

// formatTable lays out rows as a table with Unicode borders, the first row the header, as upstream's formatTable does with the table package, with no final newline (J.5-D5).
// Each column is as wide as its widest line, counted in runes without colour codes, with a space either side; a cell with line breaks takes several lines.
// A rule is drawn under the header and between two rows whose second cells differ (see ruleBetween).
// Upstream shrinks the columns to fit the terminal's width, which it reads from the process; here the table is as wide as its content.
// With color, the borders are grey.
func formatTable(rows [][]string, color bool) string {
	widths := make([]int, len(rows[0]))
	for _, row := range rows {
		for i, cell := range row {
			for _, line := range strings.Split(cell, "\n") {
				widths[i] = max(widths[i], visibleWidth(line))
			}
		}
	}
	rule := func(left, join, right string) string {
		segments := make([]string, len(widths))
		for i, w := range widths {
			segments[i] = strings.Repeat("─", w+2)
		}
		return paint(color, left+strings.Join(segments, join)+right, grey)
	}
	bar := paint(color, "│", grey)

	lines := []string{rule("┌", "┬", "┐")}
	for r, row := range rows {
		if r > 0 && (r == 1 || ruleBetween(rows[r-1], row)) {
			lines = append(lines, rule("├", "┼", "┤"))
		}
		cells := make([][]string, len(row))
		height := 1
		for i, cell := range row {
			cells[i] = strings.Split(cell, "\n")
			height = max(height, len(cells[i]))
		}
		for l := range height {
			var b strings.Builder
			b.WriteString(bar)
			for i, w := range widths {
				text := ""
				if l < len(cells[i]) {
					text = cells[i][l]
				}
				b.WriteString(" " + text + strings.Repeat(" ", w-visibleWidth(text)) + " " + bar)
			}
			lines = append(lines, b.String())
		}
	}
	lines = append(lines, rule("└", "┴", "┘"))
	return strings.Join(lines, "\n")
}

// ruleBetween reports whether a rule goes between two rows, as upstream's lineBetween decides: when their second cells, the resource or group, differ, compared as plain text, so the rules are the same with colour on or off.
//
// J.5-D9 fixes an upstream defect (#75): upstream compares the cells as it holds them, coloured when colour is on, so with colour on a row marked "+" and one marked "-" for the same resource always have a rule between them, and with colour off they don't.
func ruleBetween(a, b []string) bool {
	return plainText(a[1]) != plainText(b[1])
}

// visibleWidth returns the number of runes in s, not counting the SGR colour codes paint writes.
func visibleWidth(s string) int {
	return utf8.RuneCountInString(plainText(s))
}

// plainText returns s without the SGR colour codes paint writes.
func plainText(s string) string {
	var b strings.Builder
	for len(s) > 0 {
		if strings.HasPrefix(s, "\x1b[") {
			if end := strings.IndexByte(s, 'm'); end >= 0 {
				s = s[end+1:]
				continue
			}
		}
		_, size := utf8.DecodeRuneInString(s)
		b.WriteString(s[:size])
		s = s[size:]
	}
	return b.String()
}
