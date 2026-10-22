// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

// Package differential compares the toolkit's stack selection and template diff with the published TypeScript @aws-cdk/toolkit-lib's, for `./walle compare differential` (L.4).
//
// The reference is the published toolkit-lib at upstream.ToolkitLibVersion, run by a small JavaScript driver, js/driver.mjs, from a committed lockfile whose pins are checked against the baseline (L.4-D1, L.4-D2); see [CheckHarness].
// The toolkit's side is internal/tools/diffcheck, in the library's module, which this module can't import.
// Both read the same JSON array of [Case] values and write one [Result] per line.
//
// # What is compared
//
// This is part 1 of L.4-D6: selection through each side's list action, and the diff through each side's diff library, cloudformation-diff's fullDiff and formatDifferences against cfndiff's FullDiff and Format.
// Part 2, the diff through each side's diff action with the local-file method, waits for J.6.
//
//   - A selection gives the IDs the list action returns, in order, or the name of its error: the ToolkitError's name upstream, which is its code, and the cdkerr.Error's Code here; a difference fails (L.4-D3).
//   - A diff gives the model, normalized as diffcheck's model documents, and the text, without colour; a difference in the model fails, and one in the text is reported, not failed, since ADR 0001 sets no byte parity on diff text (L.4-D3).
//
// A difference fails unless a [Divergence] explains it: one that applies to its case and expects that difference.
// A divergence that explains none fails too, so the table can't go stale (L.4-D5).
//
// # The cases
//
// [SelectionCases] and [DiffCases] make the cases from the fixture corpus, as L.4-D4 sets out; [Case.Name] says where each comes from, so a divergence can name the cases it covers.
package differential

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Case is a selection or a diff for both sides to run; exactly one of Select and Diff is set.
type Case struct {
	Name   string  `json:"name"`
	Select *Select `json:"select,omitzero"`
	Diff   *Diff   `json:"diff,omitzero"`
}

// Select lists an assembly directory with a stack selector, upstream's StackSelector.
type Select struct {
	Assembly string   `json:"assembly"`
	Strategy string   `json:"strategy"`
	Patterns []string `json:"patterns"`
	Expand   string   `json:"expand"`
}

// Diff diffs two template files, Old the current and New the new; the rest are a golden case's options, as cfndiff's testdata/format holds them.
type Diff struct {
	Old          string            `json:"old"`
	New          string            `json:"new"`
	Import       bool              `json:"import,omitzero"`
	Security     bool              `json:"security,omitzero"`
	Paths        map[string]string `json:"paths,omitzero"`
	ContextLines int               `json:"contextLines,omitzero"`
}

// Assembly is a fixture assembly, as diffcheck's inventory lists it: Name says where it comes from, such as "synth/stages", and Dir is its copy.
type Assembly struct {
	Name   string
	Dir    string
	Stacks []Stack `json:"stacks"`
	Error  string  `json:"error"`
}

// Stack is a stack of an [Assembly], those in nested assemblies included.
type Stack struct {
	ID             string `json:"id"`
	HierarchicalID string `json:"hierarchicalId"`
	DisplayName    string `json:"displayName"`
	TemplateFile   string `json:"templateFile"`
}

// The selection strategies and expansions, upstream's StackSelectionStrategy and ExpandStackSelection.
var (
	patternStrategies = []string{"pattern-match", "pattern-must-match", "pattern-must-match-single"}
	otherStrategies   = []string{"all-stacks", "main-assembly", "only-single"}
	expansions        = []string{"none", "upstream", "downstream"}
)

// noMatch is a pattern that matches no stack in the corpus.
const noMatch = "NoSuchStack"

// patternSet is a case's patterns, with a label saying what they are: the label's prefix, before the colon, is its kind.
type patternSet struct {
	label    string
	patterns []string
}

// SelectionCases returns the selection cases for an assembly (L.4-D4): every pattern strategy, with each expansion, against each of the assembly's pattern sets, and every other strategy, with each expansion, with no patterns and with the first stack's hierarchical ID, which it ignores.
//
// The pattern sets are each stack's ID, display name and hierarchical ID; "*" and "**", and each Stage's "<Stage>/*"; a pattern matching nothing; two patterns at once; none at all; and globs beyond the subset B.4 chose to support, whose kinds are brace, extglob, class and negation.
// A case is named "select/<assembly>/<strategy>/<expand>/<label>", where the label is the kind, a colon, and the patterns joined by spaces.
func SelectionCases(a Assembly) []Case {
	var cases []Case
	add := func(strategy, expand string, set patternSet) {
		patterns := set.patterns
		if patterns == nil {
			patterns = []string{}
		}
		cases = append(cases, Case{
			Name:   fmt.Sprintf("select/%s/%s/%s/%s", a.Name, strategy, expand, set.label),
			Select: &Select{Assembly: a.Dir, Strategy: strategy, Patterns: patterns, Expand: expand},
		})
	}
	sets := patternSets(a.Stacks)
	for _, strategy := range patternStrategies {
		for _, expand := range expansions {
			for _, set := range sets {
				add(strategy, expand, set)
			}
		}
	}
	others := []patternSet{{label: "empty:"}}
	if len(a.Stacks) > 0 {
		others = append(others, single("hierarchical", a.Stacks[0].HierarchicalID))
	}
	for _, strategy := range otherStrategies {
		for _, expand := range expansions {
			for _, set := range others {
				add(strategy, expand, set)
			}
		}
	}
	return cases
}

func single(kind string, patterns ...string) patternSet {
	return patternSet{label: kind + ":" + strings.Join(patterns, " "), patterns: patterns}
}

// patternSets returns the pattern sets for an assembly with the given stacks, each once.
func patternSets(stacks []Stack) []patternSet {
	var sets []patternSet
	seen := map[string]bool{}
	add := func(kind string, patterns ...string) {
		key := strings.Join(patterns, "\x00")
		if seen[key] {
			return
		}
		seen[key] = true
		sets = append(sets, single(kind, patterns...))
	}
	for _, s := range stacks {
		add("id", s.ID)
		add("display", s.DisplayName)
		add("hierarchical", s.HierarchicalID)
	}
	add("glob", "*")
	add("glob", "**")
	for _, s := range stacks {
		if stage, _, ok := strings.Cut(s.HierarchicalID, "/"); ok {
			add("glob", stage+"/*")
		}
	}
	add("none", noMatch)
	first, last := noMatch, noMatch
	if len(stacks) > 0 {
		first, last = stacks[0].HierarchicalID, stacks[len(stacks)-1].HierarchicalID
	}
	if last == first {
		last = noMatch
	}
	add("two", first, last)
	sets = append(sets, patternSet{label: "empty:"})

	// Globs beyond B.4's subset, around the first stack's hierarchical ID.
	add("brace", "{"+first+","+noMatch+"}")
	add("extglob", "@("+first+")")
	add("extglob", "!("+first+")")
	add("class", "[A-Za-z]*")
	add("class", "[!A-Z]*")
	add("class", "[[:alpha:]]*")
	add("negation", "!"+first)
	add("negation", "!!"+first)
	add("negation", "*", "!"+first)
	return sets
}

// EmptyTemplate is the template the diff cases diff each stack's template against, as the diff of a new stack does.
const EmptyTemplate = "{}\n"

// Pair is a pair of templates to diff: a golden case of cfndiff's testdata/format or a regression of internal/fixtures/diffpairs, each a directory with old.json, new.json and perhaps options.json.
type Pair struct {
	Name string
	Diff Diff
}

// ReadPair reads the pair of templates in dir, which holds old.json, new.json and, for a golden case, perhaps options.json.
// Of the options, it reads those that change the model or the text without colour, import, security, paths and contextLines, and ignores the rest: color, since the text is compared without it, and moves, which J.8 will set and the model leaves out.
func ReadPair(name, dir string) (Pair, error) {
	p := Pair{Name: name, Diff: Diff{Old: filepath.Join(dir, "old.json"), New: filepath.Join(dir, "new.json")}}
	b, err := os.ReadFile(filepath.Join(dir, "options.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return Pair{}, err
	}
	if err := json.Unmarshal(b, &p.Diff); err != nil {
		return Pair{}, fmt.Errorf("%s: %w", filepath.Join(dir, "options.json"), err)
	}
	p.Diff.Old, p.Diff.New = filepath.Join(dir, "old.json"), filepath.Join(dir, "new.json")
	return p, nil
}

// DiffCases returns the diff cases (L.4-D4): each stack of each assembly against empty, the path of a file holding [EmptyTemplate], named "diff/<assembly>/<hierarchical ID>/added", and against itself, ".../unchanged"; and each pair, named "diff/<pair name>".
func DiffCases(assemblies []Assembly, empty string, pairs []Pair) []Case {
	var cases []Case
	for _, a := range assemblies {
		for _, s := range a.Stacks {
			name := "diff/" + a.Name + "/" + s.HierarchicalID
			cases = append(cases,
				Case{Name: name + "/added", Diff: &Diff{Old: empty, New: s.TemplateFile}},
				Case{Name: name + "/unchanged", Diff: &Diff{Old: s.TemplateFile, New: s.TemplateFile}},
			)
		}
	}
	for _, p := range pairs {
		d := p.Diff
		cases = append(cases, Case{Name: "diff/" + p.Name, Diff: &d})
	}
	return cases
}

// Duplicates returns the names that more than one case has.
func Duplicates(cases []Case) []string {
	seen := map[string]int{}
	for _, c := range cases {
		seen[c.Name]++
	}
	var dups []string
	for name, n := range seen {
		if n > 1 {
			dups = append(dups, name)
		}
	}
	slices.Sort(dups)
	return dups
}
