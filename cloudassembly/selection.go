// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cloudassembly

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// Strategy says which stacks [Assembly.SelectStacks] selects: upstream's StackSelectionStrategy.
type Strategy string

// The selection strategies.
const (
	// StrategyAllStacks selects every stack, those in nested assemblies included, and ignores the patterns.
	StrategyAllStacks Strategy = "all-stacks"

	// StrategyMainAssembly selects the stacks of the top-level assembly, and fails if it has none.
	StrategyMainAssembly Strategy = "main-assembly"

	// StrategyOnlySingle selects the top-level assembly's only stack, and fails unless it has exactly one.
	// It ignores the patterns and the expansion.
	StrategyOnlySingle Strategy = "only-single"

	// StrategyPatternMatch selects the stacks the patterns match, which may be none.
	StrategyPatternMatch Strategy = "pattern-match"

	// StrategyPatternMustMatch selects the stacks the patterns match, and fails if they match none.
	StrategyPatternMustMatch Strategy = "pattern-must-match"

	// StrategyPatternMustMatchSingle selects the stacks the patterns match, and fails unless the selection, once expanded, is exactly one stack.
	StrategyPatternMustMatchSingle Strategy = "pattern-must-match-single"
)

// Expand says which other stacks [Assembly.SelectStacks] adds to the ones it selects, because of their dependencies: upstream's ExpandStackSelection.
// The zero value is [ExpandNone].
type Expand string

// The expansions.
const (
	// ExpandNone adds no stacks.
	ExpandNone Expand = "none"

	// ExpandUpstream adds every stack the selected stacks depend on, directly or not.
	ExpandUpstream Expand = "upstream"

	// ExpandDownstream adds every stack that depends on a selected stack, directly or not.
	ExpandDownstream Expand = "downstream"
)

// Selector says which stacks to select: upstream's StackSelector.
type Selector struct {
	// Strategy says how to select.
	// It has no default: the zero value is an error.
	Strategy Strategy

	// Patterns are globs matched against each stack's hierarchical ID, for the pattern strategies.
	//
	//   - "*" matches only top-level stacks, and none in a Stage.
	//   - "**" matches any number of levels, so it matches every stack, those in Stages included.
	//   - "MyStage/*" matches every stack in one Stage.
	//   - "!MyStack" matches every stack but MyStack.
	//
	// The stacks selected are those any pattern without a "!" matches, less those any pattern with one excludes.
	// Patterns that are all exclusions start from every stack, and no patterns at all select nothing.
	// The order of the patterns makes no difference.
	Patterns []string

	// Expand says which stacks to add because of their dependencies.
	Expand Expand

	// AllowEmpty makes selection from an assembly with no stacks select none, whatever the strategy, rather than fail.
	// A selection from an assembly that has stacks can still fail for selecting none.
	AllowEmpty bool
}

// SelectOptions are the options for [Assembly.SelectStacks].
type SelectOptions struct {
	// SuggestPatternMatches fills in [Selection.Suggestions], for the pattern strategies.
	SuggestPatternMatches bool
}

// Selection is the result of [Assembly.SelectStacks].
type Selection struct {
	// Stacks are the selected stacks, in the order of [Assembly.StacksRecursively].
	Stacks []*Stack

	// Added are the hierarchical IDs of the stacks the expansion added, in the order it added them.
	// The toolkit reports them, as "Including dependency stacks" or "Including depending stacks".
	Added []string

	// Suggestions has an entry for each pattern that matched no stack, when [SelectOptions.SuggestPatternMatches] is set: the hierarchical IDs of the stacks it matches when case is ignored, which may be none.
	// For an exclusion, a pattern with a "!", it is the stacks it would have excluded.
	Suggestions map[string][]string
}

// SelectStacks selects stacks from the assembly and the assemblies nested in it: upstream's selectStacksWithSuggestions.
//
// It returns a [cdkerr.Error] of Kind [cdkerr.KindToolkit] when the selector is invalid, when the assembly has no stacks, unless sel.AllowEmpty is set, and when the strategy's condition is not met.
// Those errors carry upstream's codes: "NoStacksInApp", "NoStackInMainAssembly", "MultipleStacksWithoutSelector", "NoStacksMatched" and "AmbiguousStackSelection".
func (a *Assembly) SelectStacks(sel Selector, opts SelectOptions) (Selection, error) {
	isPatterns := false
	switch sel.Strategy {
	case StrategyAllStacks, StrategyMainAssembly, StrategyOnlySingle:
	case StrategyPatternMatch, StrategyPatternMustMatch, StrategyPatternMustMatchSingle:
		isPatterns = true
	case "":
		return Selection{}, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: "no stack selection strategy"}
	default:
		return Selection{}, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("unknown stack selection strategy %q", sel.Strategy)}
	}
	switch sel.Expand {
	case "", ExpandNone, ExpandUpstream, ExpandDownstream:
	default:
		return Selection{}, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("unknown stack selection expansion %q", sel.Expand)}
	}
	var patterns []pattern
	var raw []string
	for _, p := range sel.Patterns {
		if slices.Contains(raw, p) {
			continue
		}
		pat, err := parsePattern(p)
		if err != nil {
			return Selection{}, err
		}
		patterns = append(patterns, pat)
		raw = append(raw, p)
	}

	all := a.selectableStacks()
	if len(all) == 0 {
		if !sel.AllowEmpty {
			return Selection{}, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "NoStacksInApp", Msg: "this app contains no stacks"}
		}
		return Selection{}, nil
	}
	top := a.Stacks()

	switch sel.Strategy {
	case StrategyAllStacks:
		return Selection{Stacks: all}, nil
	case StrategyMainAssembly:
		if len(top) == 0 {
			return Selection{}, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "NoStackInMainAssembly", Msg: `no stack found in the main cloud assembly; use "list" to print manifest`}
		}
		return expand(top, all, sel.Expand), nil
	case StrategyOnlySingle:
		if len(top) != 1 {
			return Selection{}, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "MultipleStacksWithoutSelector", Msg: multipleStacksMessage(top, all)}
		}
		return Selection{Stacks: top}, nil
	}

	var matched []*Stack
	for _, s := range all {
		if selects(patterns, s.HierarchicalID()) {
			matched = append(matched, s)
		}
	}
	result := expand(matched, all, sel.Expand)
	if sel.Strategy == StrategyPatternMustMatchSingle && len(result.Stacks) != 1 {
		return Selection{}, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "AmbiguousStackSelection", Msg: fmt.Sprintf("stack selection is ambiguous, please choose a specific stack for import [%s]", strings.Join(hierarchicalIDs(all), ","))}
	}
	if sel.Strategy == StrategyPatternMustMatch && len(result.Stacks) == 0 {
		return Selection{}, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "NoStacksMatched", Msg: "no stacks match the name(s) " + strings.Join(raw, ",")}
	}
	if isPatterns && opts.SuggestPatternMatches {
		result.Suggestions = suggestions(patterns, raw, all)
	}
	return result, nil
}

// StacksForValidation returns the stacks, those in nested assemblies included, whose ValidateOnSynth is set: upstream's selectStacksForValidation.
func (a *Assembly) StacksForValidation() []*Stack {
	var out []*Stack
	for _, s := range a.selectableStacks() {
		if s.ValidateOnSynth {
			out = append(out, s)
		}
	}
	return out
}

// selectableStacks returns the stacks selection chooses from: those of nested assemblies too, unless the assembly's schema version is older than 10, as upstream does.
func (a *Assembly) selectableStacks() []*Stack {
	// Load has already checked the version.
	if v, _ := majorVersion(a.Manifest.Version); v < 10 {
		return a.Stacks()
	}
	return a.StacksRecursively()
}

func hierarchicalIDs(stacks []*Stack) []string {
	ids := make([]string, len(stacks))
	for i, s := range stacks {
		ids[i] = s.HierarchicalID()
	}
	return ids
}

// multipleStacksMessage is the message for an only-single selection from an assembly without exactly one top-level stack.
// When some stacks are in a Stage, it suggests the patterns that select them, since neither a stack's name nor "--all" is the obvious way to.
func multipleStacksMessage(top, all []*Stack) string {
	msg := "since this app includes more than a single stack, specify which stacks to use (wildcards are supported) or specify `--all`\nStacks: " + strings.Join(hierarchicalIDs(all), " · ")
	var stagePatterns []string
	for _, s := range all {
		if slices.Contains(top, s) {
			continue
		}
		stage, _, _ := strings.Cut(s.HierarchicalID(), "/")
		if p := "'" + stage + "/*'"; !slices.Contains(stagePatterns, p) {
			stagePatterns = append(stagePatterns, p)
		}
	}
	if len(stagePatterns) > 0 {
		msg += "\nSome of these stacks are nested inside a Stage. To select the stacks in a Stage, use a pattern that matches their full path, e.g. " + strings.Join(stagePatterns, ", ")
	}
	return msg
}

// pattern is a parsed stack pattern.
type pattern struct {
	// exclude is set for a pattern that starts with a "!".
	exclude bool

	// glob is the pattern without its leading "!"s, in path.Match's syntax.
	glob string
}

// parsePattern parses a stack pattern.
//
// Leading "!"s are read as picomatch reads them: an odd number makes an exclusion and an even number cancels out, but a "!" followed by "(" starts an extglob.
// A "!" just after a class's "[" is a member of the class, as picomatch compiles it, not a negation, and path.Match reads it the same way; "[^...]" negates in both.
// Brace expansions and extglobs, which path.Match does not have, are errors rather than being matched literally, which would make an exclusion exclude nothing.
func parsePattern(orig string) (pattern, error) {
	var p pattern
	s := orig
	for len(s) > 0 && s[0] == '!' && !strings.HasPrefix(s, "!(") {
		p.exclude = !p.exclude
		s = s[1:]
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		b.WriteByte(c)
		switch {
		case c == '\\' && i+1 < len(s):
			i++
			b.WriteByte(s[i])
		case c == '{':
			return p, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("stack pattern %q uses a brace expansion, which is not supported", orig)}
		case strings.IndexByte("!@+*?", c) >= 0 && i+1 < len(s) && s[i+1] == '(':
			return p, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("stack pattern %q uses an extglob, which is not supported", orig)}
		}
	}
	p.glob = b.String()
	if _, err := path.Match(p.glob, ""); err != nil {
		return p, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("invalid stack pattern %q", orig), Err: err}
	}
	return p, nil
}

// selects reports whether patterns select the stack with the given hierarchical ID: whether any pattern that is not an exclusion matches it, or there are only exclusions, and no exclusion matches it.
func selects(patterns []pattern, id string) bool {
	if len(patterns) == 0 {
		return false
	}
	included, onlyExclusions := false, true
	for _, p := range patterns {
		m := matchGlob(p.glob, id)
		if p.exclude {
			if m {
				return false
			}
			continue
		}
		onlyExclusions = false
		included = included || m
	}
	return included || onlyExclusions
}

// matchGlob reports whether id matches glob, a pattern parsePattern has checked.
// Each "/"-separated segment matches as [path.Match] matches it, and a segment that is "**" matches any number of segments, none included.
func matchGlob(glob, id string) bool {
	return matchSegments(strings.Split(glob, "/"), strings.Split(id, "/"))
}

func matchSegments(glob, id []string) bool {
	for len(glob) > 0 {
		if glob[0] == "**" {
			for i := range len(id) + 1 {
				if matchSegments(glob[1:], id[i:]) {
					return true
				}
			}
			return false
		}
		if len(id) == 0 {
			return false
		}
		if ok, _ := path.Match(glob[0], id[0]); !ok {
			return false
		}
		glob, id = glob[1:], id[1:]
	}
	return len(id) == 0
}

// suggestions returns, for each pattern that refers to no stack, the hierarchical IDs of the stacks it refers to when case is ignored.
// A pattern refers to the stacks its glob matches: those it selects, or for an exclusion, those it excludes.
func suggestions(patterns []pattern, raw []string, stacks []*Stack) map[string][]string {
	out := map[string][]string{}
	for i, p := range patterns {
		if slices.ContainsFunc(stacks, func(s *Stack) bool { return matchGlob(p.glob, s.HierarchicalID()) }) {
			continue
		}
		near := []string{}
		lower := strings.ToLower(p.glob)
		for _, s := range stacks {
			if matchGlob(lower, strings.ToLower(s.HierarchicalID())) {
				near = append(near, s.HierarchicalID())
			}
		}
		out[raw[i]] = near
	}
	return out
}

// expand adds the stacks e calls for to matched, and returns them in the order of all.
// Stacks are told apart by hierarchical ID, as upstream does.
func expand(matched, all []*Stack, e Expand) Selection {
	selected := map[string]*Stack{}
	var order []string
	for _, s := range matched {
		id := s.HierarchicalID()
		if _, ok := selected[id]; !ok {
			order = append(order, id)
		}
		selected[id] = s
	}
	var added []string
	switch e {
	case ExpandUpstream:
		byID := map[string]*Stack{}
		for _, s := range all {
			byID[s.HierarchicalID()] = s
		}
		// Stacks added to order are visited in turn, so this is the transitive closure.
		for i := 0; i < len(order); i++ {
			for _, d := range selected[order[i]].Dependencies {
				id := d.Info().HierarchicalID()
				if _, ok := selected[id]; ok {
					continue
				}
				if s, ok := byID[id]; ok {
					selected[id] = s
					order = append(order, id)
					added = append(added, id)
				}
			}
		}
	case ExpandDownstream:
		for progress := true; progress; {
			progress = false
			for _, s := range all {
				id := s.HierarchicalID()
				if _, ok := selected[id]; ok {
					continue
				}
				if slices.ContainsFunc(s.Dependencies, func(d Artifact) bool { _, ok := selected[d.Info().HierarchicalID()]; return ok }) {
					selected[id] = s
					added = append(added, id)
					progress = true
				}
			}
		}
	}
	var stacks []*Stack
	for _, s := range all {
		if _, ok := selected[s.HierarchicalID()]; ok {
			stacks = append(stacks, s)
		}
	}
	return Selection{Stacks: stacks, Added: added}
}
