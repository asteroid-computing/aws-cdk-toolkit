// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package watch

import (
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// Matcher decides which files and directories under a watched root are observed: upstream's createIgnoreMatcher, with picomatch's glob syntax and its dot option set.
// Paths are relative to the root and separated by "/".
//
// A pattern without "*", "?" or "[" names a directory, and matches everything under it, as if "/**" ended it.
// A pattern that starts with an odd number of "!"s matches what the rest of it doesn't.
// Braces are expanded into alternatives: comma lists, nested ones included, and ranges of integers or of single letters.
// "*" and "?" match within a path segment, a leading "." included; a segment that is "**" matches any number of segments, none included; classes and escapes are [path.Match]'s.
// A Matcher is safe for concurrent use.
type Matcher struct {
	include []glob // a file is observed if one of these matches it
	dirs    []glob // a directory is descended into if one of these matches it: the include patterns' progressive prefixes
	exclude []glob // a file or directory is ignored if one of these matches it
}

// glob is one alternative of a pattern, its braces expanded, split into segments.
type glob struct {
	negated  bool
	segments []string
}

// NewMatcher returns a matcher that observes the files include matches, or every file when include is empty, and ignores the files and directories exclude matches.
// It fails with a [cdkerr.Error] of Kind [cdkerr.KindToolkit] naming the pattern when a pattern uses an extglob, such as "!(a)" or "@(a|b)", which picomatch would match, or is otherwise not a valid glob.
func NewMatcher(include, exclude []string) (*Matcher, error) {
	if len(include) == 0 {
		include = []string{"**"}
	}
	m := &Matcher{}
	for _, p := range include {
		globs, err := compile(p)
		if err != nil {
			return nil, err
		}
		m.include = append(m.include, globs...)
		for _, g := range globs {
			m.dirs = append(m.dirs, g.prefixes()...)
		}
	}
	for _, p := range exclude {
		globs, err := compile(p)
		if err != nil {
			return nil, err
		}
		m.exclude = append(m.exclude, globs...)
	}
	return m, nil
}

// IgnoreFile reports whether the file at rel is ignored: whether an exclude pattern matches it, or no include pattern does.
func (m *Matcher) IgnoreFile(rel string) bool {
	return matchAny(m.exclude, rel) || !matchAny(m.include, rel)
}

// IgnoreDir reports whether the directory at rel is ignored, so that nothing under it is observed: whether an exclude pattern matches it, or it can't hold a file an include pattern matches.
// The root, "", is never ignored.
func (m *Matcher) IgnoreDir(rel string) bool {
	if rel == "" {
		return false
	}
	return matchAny(m.exclude, rel) || !matchAny(m.dirs, rel)
}

// ValidatePatterns checks patterns as [NewMatcher] does, without making a matcher.
func ValidatePatterns(patterns []string) error {
	for _, p := range patterns {
		if _, err := compile(p); err != nil {
			return err
		}
	}
	return nil
}

func matchAny(globs []glob, rel string) bool {
	if rel == "" {
		return false
	}
	segments := strings.Split(rel, "/")
	for _, g := range globs {
		if g.match(segments) {
			return true
		}
	}
	return false
}

func (g glob) match(segments []string) bool {
	return matchSegments(g.segments, segments) != g.negated
}

// prefixes returns the globs of g's progressive "/"-delimited prefixes, which match the directories that could hold a file g matches: upstream's directoryPrefixGlobs.
func (g glob) prefixes() []glob {
	out := make([]glob, 0, len(g.segments))
	for i := 1; i <= len(g.segments); i++ {
		out = append(out, glob{negated: g.negated, segments: g.segments[:i]})
	}
	return out
}

// compile normalizes pattern as upstream's normalizePattern does, then expands its braces and splits each alternative into segments.
func compile(pattern string) ([]glob, error) {
	invalid := func(what string, err error) error {
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("watch pattern %q %s", pattern, what), Err: err}
	}
	p := pattern
	if !strings.ContainsAny(p, "*?[") {
		p = strings.TrimRight(p, "/") + "/**"
	}
	negated := false
	for strings.HasPrefix(p, "!") && !strings.HasPrefix(p, "!(") {
		negated = !negated
		p = p[1:]
	}
	if hasExtglob(p) {
		return nil, invalid("uses an extglob, which is not supported", nil)
	}
	alternatives, err := expandBraces(p)
	if err != nil {
		return nil, invalid("has a brace expansion that is not supported", err)
	}
	globs := make([]glob, 0, len(alternatives))
	for _, alt := range alternatives {
		// picomatch drops a leading "./", so "." and "./src" name the root and src.
		for strings.HasPrefix(alt, "./") {
			alt = alt[2:]
		}
		segments := strings.Split(alt, "/")
		// picomatch lets a final "**" match no segment, so that "src/**" matches src, except after a segment ending in "*": "**/.*/**" matches no dot file itself, only what is under a dot directory.
		if n := len(segments); n >= 2 && segments[n-1] == "**" && segments[n-2] != "**" && endsWithStar(segments[n-2]) {
			segments = append(segments[:n-1], "*", "**")
		}
		for _, s := range segments {
			if _, err := path.Match(s, ""); err != nil {
				return nil, invalid("is not a valid glob", err)
			}
		}
		globs = append(globs, glob{negated: negated, segments: segments})
	}
	return globs, nil
}

// endsWithStar reports whether segment ends with a "*" that isn't escaped.
func endsWithStar(segment string) bool {
	backslashes := 0
	for i := len(segment) - 2; i >= 0 && segment[i] == '\\'; i-- {
		backslashes++
	}
	return strings.HasSuffix(segment, "*") && backslashes%2 == 0
}

// hasExtglob reports whether p, outside escapes, has one of picomatch's extglobs: "!(", "@(", "+(", "*(" or "?(".
func hasExtglob(p string) bool {
	for i := 0; i < len(p); i++ {
		switch {
		case p[i] == '\\':
			i++
		case strings.IndexByte("!@+*?", p[i]) >= 0 && i+1 < len(p) && p[i+1] == '(':
			return true
		}
	}
	return false
}

// matchSegments reports whether the path's segments match the glob's: each segment as [path.Match] matches it, and a "**" segment any number of segments, none included.
func matchSegments(glob, segments []string) bool {
	for len(glob) > 0 {
		if glob[0] == "**" {
			for i := range len(segments) + 1 {
				if matchSegments(glob[1:], segments[i:]) {
					return true
				}
			}
			return false
		}
		if len(segments) == 0 {
			return false
		}
		if ok, _ := path.Match(glob[0], segments[0]); !ok {
			return false
		}
		glob, segments = glob[1:], segments[1:]
	}
	return len(segments) == 0
}

// expandBraces returns the alternatives p's braces stand for, in order: "a{b,c}d" is "abd" and "acd", nested braces are expanded too, and "{1..3}" and "{a..c}" are ranges.
// A brace without a top-level comma or a range, such as "{a}", stands for itself, as picomatch matches it literally.
func expandBraces(p string) ([]string, error) {
	open := -1
	for i := 0; i < len(p); i++ {
		if p[i] == '\\' {
			i++
			continue
		}
		if p[i] == '{' {
			open = i
			break
		}
	}
	if open < 0 {
		return []string{p}, nil
	}
	depth, close := 0, -1
	var commas []int
	for i := open; i < len(p) && close < 0; i++ {
		switch p[i] {
		case '\\':
			i++
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				close = i
			}
		case ',':
			if depth == 1 {
				commas = append(commas, i)
			}
		}
	}
	if close < 0 {
		// An unclosed brace is literal, and so is everything after it.
		return []string{p}, nil
	}
	prefix, body, suffix := p[:open], p[open+1:close], p[close+1:]
	var items []string
	switch {
	case len(commas) > 0:
		start := open + 1
		for _, c := range commas {
			items = append(items, p[start:c])
			start = c + 1
		}
		items = append(items, p[start:close])
	default:
		r, ok, err := braceRange(body)
		if err != nil {
			return nil, err
		}
		if !ok {
			// A brace that is no list or range is literal; the rest of the pattern may still have braces.
			rest, err := expandBraces(suffix)
			if err != nil {
				return nil, err
			}
			out := make([]string, 0, len(rest))
			for _, r := range rest {
				out = append(out, p[:close+1]+r)
			}
			return out, nil
		}
		items = r
	}
	var out []string
	for _, item := range items {
		expanded, err := expandBraces(prefix + item + suffix)
		if err != nil {
			return nil, err
		}
		out = append(out, expanded...)
	}
	return out, nil
}

// braceRange returns the items of body when it is a range, "1..3" or "a..c", and reports whether it is one.
// A range with a step, such as "1..9..2", is an error.
func braceRange(body string) ([]string, bool, error) {
	parts := strings.Split(body, "..")
	if len(parts) == 3 {
		return nil, false, fmt.Errorf("a range with a step, {%s}", body)
	}
	if len(parts) != 2 {
		return nil, false, nil
	}
	from, to := parts[0], parts[1]
	if a, err := strconv.Atoi(from); err == nil {
		b, err := strconv.Atoi(to)
		if err != nil {
			return nil, false, nil
		}
		var items []string
		for i := a; ; {
			items = append(items, strconv.Itoa(i))
			if i == b {
				break
			}
			if a < b {
				i++
			} else {
				i--
			}
		}
		return items, true, nil
	}
	if len(from) == 1 && len(to) == 1 && isLetter(from[0]) && isLetter(to[0]) {
		var items []string
		for c := from[0]; ; {
			items = append(items, string(c))
			if c == to[0] {
				break
			}
			if from[0] < to[0] {
				c++
			} else {
				c--
			}
		}
		return items, true, nil
	}
	return nil, false, nil
}

func isLetter(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}
