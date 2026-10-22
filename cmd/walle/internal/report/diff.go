// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"fmt"
	"strings"
)

// diffContext is the number of unchanged lines a hunk shows around a change.
const diffContext = 3

// maxDiffCells bounds the table the line diff fills, after the common head and tail are trimmed; past it, the changed middle is shown as removed and added whole.
const maxDiffCells = 16 << 20

// op is one line of a line diff: ' ' kept, '-' removed or '+' added.
type op struct {
	kind byte
	line string
}

// unified returns a unified diff of a file, from a to b, with [diffContext] lines of context; a nil a or b is an added or removed file.
func unified(a, b []byte, name string) string {
	ops := lineDiff(splitLines(a), splitLines(b))
	from, to := "a/"+name, "b/"+name
	if a == nil {
		from = "/dev/null"
	}
	if b == nil {
		to = "/dev/null"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "--- %s\n+++ %s\n", from, to)
	for i := 0; i < len(ops); {
		if ops[i].kind == ' ' {
			i++
			continue
		}
		// A hunk runs from diffContext lines before this change to diffContext lines after the last change that is no more than 2*diffContext kept lines from the one before it.
		start := max(0, i-diffContext)
		end, kept := i, 0
		for j := i; j < len(ops) && kept <= 2*diffContext; j++ {
			if ops[j].kind == ' ' {
				kept++
			} else {
				end, kept = j, 0
			}
		}
		stop := min(len(ops), end+diffContext+1)
		aStart, aLen := count(ops[:start], '+'), count(ops[start:stop], '+')
		bStart, bLen := count(ops[:start], '-'), count(ops[start:stop], '-')
		fmt.Fprintf(&sb, "@@ -%s +%s @@\n", hunkRange(aStart, aLen), hunkRange(bStart, bLen))
		for _, o := range ops[start:stop] {
			sb.WriteByte(o.kind)
			sb.WriteString(o.line)
			sb.WriteByte('\n')
		}
		i = stop
	}
	return sb.String()
}

// count returns the number of ops that are not of kind skip: a side's lines, skipping the other side's.
func count(ops []op, skip byte) int {
	n := 0
	for _, o := range ops {
		if o.kind != skip {
			n++
		}
	}
	return n
}

// hunkRange formats one side of a hunk header: the first line, counting from 1, and the number of lines; an empty side names the line before it.
func hunkRange(before, n int) string {
	if n == 0 {
		return fmt.Sprintf("%d,0", before)
	}
	return fmt.Sprintf("%d,%d", before+1, n)
}

func splitLines(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// lineDiff returns a shortest edit from a to b, by the longest common subsequence of the lines between their common head and tail.
func lineDiff(a, b []string) []op {
	head := 0
	for head < len(a) && head < len(b) && a[head] == b[head] {
		head++
	}
	tail := 0
	for tail < len(a)-head && tail < len(b)-head && a[len(a)-1-tail] == b[len(b)-1-tail] {
		tail++
	}
	var ops []op
	for _, l := range a[:head] {
		ops = append(ops, op{' ', l})
	}
	ops = append(ops, middle(a[head:len(a)-tail], b[head:len(b)-tail])...)
	for _, l := range a[len(a)-tail:] {
		ops = append(ops, op{' ', l})
	}
	return ops
}

func middle(a, b []string) []op {
	var ops []op
	if (len(a)+1)*(len(b)+1) > maxDiffCells {
		for _, l := range a {
			ops = append(ops, op{'-', l})
		}
		for _, l := range b {
			ops = append(ops, op{'+', l})
		}
		return ops
	}
	// lcs[i][j] is the length of the longest common subsequence of a[i:] and b[j:].
	w := len(b) + 1
	lcs := make([]int32, (len(a)+1)*w)
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i*w+j] = lcs[(i+1)*w+j+1] + 1
			} else {
				lcs[i*w+j] = max(lcs[(i+1)*w+j], lcs[i*w+j+1])
			}
		}
	}
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			ops = append(ops, op{' ', a[i]})
			i, j = i+1, j+1
		case lcs[(i+1)*w+j] >= lcs[i*w+j+1]:
			ops = append(ops, op{'-', a[i]})
			i++
		default:
			ops = append(ops, op{'+', b[j]})
			j++
		}
	}
	for ; i < len(a); i++ {
		ops = append(ops, op{'-', a[i]})
	}
	for ; j < len(b); j++ {
		ops = append(ops, op{'+', b[j]})
	}
	return ops
}
