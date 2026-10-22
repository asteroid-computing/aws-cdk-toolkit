// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

import "slices"

// diffPart is a run of lines a line diff keeps, removes or adds, as jsdiff's change objects are.
type diffPart struct {
	op    byte // ' ' for lines both sides have, '-' for removed lines and '+' for added ones
	lines []string
}

// diffLines returns the shortest edit script from a to b, by Myers' algorithm, as runs of lines kept, removed and added (J.5-D4).
// Where two moves are equally good it removes before it adds, as jsdiff does, and within each run of changes between kept lines the removals come first.
// Where two shortest scripts exist, it may in principle choose a different one from jsdiff's, which ADR 0001 allows; on 20,000 random pairs of short sequences, checked against jsdiff 9's diffArrays, it chose the same every time.
func diffLines(a, b []string) []diffPart {
	n, m := len(a), len(b)
	offset := n + m + 1
	v := make([]int, 2*offset+1) // v[offset+k] is the furthest x reached on diagonal k = x-y, and -1 on a diagonal not yet reached
	for i := range v {
		v[i] = -1
	}
	var trace [][]int // trace[d] is v after d edits
	snake := func(x, y int) int {
		for x < n && y < m && a[x] == b[y] {
			x++
			y++
		}
		return x
	}
	v[offset] = snake(0, 0)
	trace = append(trace, slices.Clone(v))
	for d := 1; v[offset+n-m] != n; d++ {
		prev := trace[d-1]
		for k := -d; k <= d; k += 2 {
			x, _ := edit(prev, offset, k)
			v[offset+k] = snake(x, x-k)
		}
		trace = append(trace, slices.Clone(v))
	}

	// Walk back from the end, collecting each edit and the kept lines after it.
	var ops []byte // in reverse
	x, y := n, m
	for d := len(trace) - 1; d > 0; d-- {
		k := x - y
		px, insert := edit(trace[d-1], offset, k)
		for ; x > px; x-- {
			ops = append(ops, ' ')
			y--
		}
		if insert {
			ops = append(ops, '+')
			y--
		} else {
			ops = append(ops, '-')
			x--
		}
	}
	for ; x > 0; x-- {
		ops = append(ops, ' ')
	}
	slices.Reverse(ops)

	var parts []diffPart
	var removed, added []string
	flush := func() {
		if len(removed) > 0 {
			parts = append(parts, diffPart{'-', removed})
		}
		if len(added) > 0 {
			parts = append(parts, diffPart{'+', added})
		}
		removed, added = nil, nil
	}
	x, y = 0, 0
	for _, op := range ops {
		switch op {
		case '-':
			removed = append(removed, a[x])
			x++
		case '+':
			added = append(added, b[y])
			y++
		default:
			flush()
			if len(parts) > 0 && parts[len(parts)-1].op == ' ' {
				parts[len(parts)-1].lines = append(parts[len(parts)-1].lines, a[x])
			} else {
				parts = append(parts, diffPart{' ', []string{a[x]}})
			}
			x++
			y++
		}
	}
	flush()
	return parts
}

// edit returns the best edit onto diagonal k, given prev, the furthest points reached with one edit fewer: the x it lands on, before any kept lines, and whether it is an insertion from diagonal k+1 rather than a removal from diagonal k-1.
// It inserts when that reaches further, so a tie removes, as jsdiff decides; on the outermost diagonals, where one neighbour hasn't been reached, its -1 makes the other win.
// As in Myers' paper, a move may leave the edit graph on the far side, but such a point never reaches the end before the shortest path does.
func edit(prev []int, offset, k int) (x int, insert bool) {
	del, ins := prev[offset+k-1], prev[offset+k+1]
	if del < ins {
		return ins, true
	}
	return del + 1, false
}

// hunk is a hunk of a line diff, as jsdiff's structuredPatch returns it: where it starts on each side, counting from 1, how many lines it covers there, and its lines, each marked ' ', '-' or '+'.
type hunk struct {
	oldStart, oldLines, newStart, newLines int
	lines                                  []string
}

// structuredPatch returns the hunks of the diff from a to b, with up to context kept lines around each change, by jsdiff's structuredPatch's rule: changes separated by no more than twice context kept lines share a hunk.
// context is at least 1.
func structuredPatch(a, b []string, context int) []hunk {
	parts := append(diffLines(a, b), diffPart{op: ' '}) // a final empty run closes the last hunk, as jsdiff appends one
	marked := func(op byte, lines []string) []string {
		r := make([]string, len(lines))
		for i, l := range lines {
			r[i] = string(op) + l
		}
		return r
	}
	var hunks []hunk
	var current []string
	oldStart, newStart := 0, 0 // 0 when no hunk is open
	oldLine, newLine := 1, 1
	for i, p := range parts {
		if p.op != ' ' {
			if oldStart == 0 {
				oldStart, newStart = oldLine, newLine
				if i > 0 {
					prev := parts[i-1].lines
					current = marked(' ', prev[max(0, len(prev)-context):])
					oldStart -= len(current)
					newStart -= len(current)
				}
			}
			current = append(current, marked(p.op, p.lines)...)
			if p.op == '+' {
				newLine += len(p.lines)
			} else {
				oldLine += len(p.lines)
			}
			continue
		}
		if oldStart != 0 {
			if len(p.lines) <= 2*context && i < len(parts)-2 {
				current = append(current, marked(' ', p.lines)...)
			} else {
				kept := min(len(p.lines), context)
				current = append(current, marked(' ', p.lines[:kept])...)
				hunks = append(hunks, hunk{oldStart, oldLine - oldStart + kept, newStart, newLine - newStart + kept, current})
				oldStart, newStart, current = 0, 0, nil
			}
		}
		oldLine += len(p.lines)
		newLine += len(p.lines)
	}
	return hunks
}
