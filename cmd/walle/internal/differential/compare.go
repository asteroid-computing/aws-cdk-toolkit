// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package differential

import (
	"bufio"
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
)

// Result is what one side reports for a [Case]: Stacks for a selection that succeeds, Model and Text for a diff, and Error, the error's name or code, with Message, for a case that fails.
type Result struct {
	Name    string         `json:"name"`
	Stacks  []string       `json:"stacks"`
	Error   string         `json:"error"`
	Message string         `json:"message"`
	Model   jsontext.Value `json:"model"`
	Text    string         `json:"text"`
}

// ReadResults reads the results a side writes, one JSON object per line, keyed by case name.
func ReadResults(r io.Reader) (map[string]Result, error) {
	out := map[string]Result{}
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<30)
	for sc.Scan() {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		var res Result
		if err := json.Unmarshal(sc.Bytes(), &res); err != nil {
			return nil, fmt.Errorf("reading a result: %w", err)
		}
		if _, ok := out[res.Name]; ok {
			return nil, fmt.Errorf("two results for case %q", res.Name)
		}
		out[res.Name] = res
	}
	return out, sc.Err()
}

// Divergence is a known difference between the toolkit and toolkit-lib, which an approved decision explains (L.4-D5).
type Divergence struct {
	// Decision is the approved decision the difference comes from, such as "B.4-D1" or "J.2-D6".
	Decision string

	// Cases matches the names of the cases it applies to.
	Cases *regexp.Regexp

	// What says what differs.
	What string

	// Expect reports whether the two results of a case it applies to differ as What says: the toolkit's, ours, and toolkit-lib's, theirs.
	// A case it applies to whose results differ any other way is a failure, not explained.
	Expect func(c Case, ours, theirs Result) bool
}

// Uncoded is the name diffcheck gives an error without a code, which toolkit-lib's errors all have.
const Uncoded = "(no code)"

// Divergences are the known differences: each fix of an upstream defect adds its entry in the pull request that applies it, which shows the fix changes what it says and nothing more.
var Divergences = []Divergence{
	{
		Decision: "B.4-D1",
		Cases:    regexp.MustCompile(`^select/.*/(brace|extglob):`),
		What:     "a stack pattern with a brace expansion or an extglob is an error, without a code, where toolkit-lib's picomatch matches it",
		Expect:   rejectsUnsupportedSyntax,
	},
	{
		Decision: "B.4-D1",
		Cases:    regexp.MustCompile(`^select/.*/class:\[\[:`),
		What:     "a POSIX class in a stack pattern, such as [[:alpha:]], isn't one to path.Match, so the toolkit's pattern matches no stack where picomatch's matches some",
		Expect:   matchesNoneWhereToolkitLibMatches,
	},
	{
		// Pending the owner's decision on #90: (A) read the ! literally, as picomatch does, which removes this entry, or (B) keep the rewrite as a recorded divergence.
		Decision: "B.4-D1",
		Cases:    regexp.MustCompile(`^select/.*/class:\[!`),
		What:     "a class written [!...] in a stack pattern is rewritten to path.Match's [^...], which excludes what it lists, where picomatch reads the ! as one more character the class includes, so the two match disjoint stacks: the toolkit's [!A-Z]* those whose IDs don't start with a capital, and toolkit-lib's those whose do; pending the owner's decision: read the ! literally, or keep the rewrite as a recorded divergence",
		Expect:   matchesDisjointStacks,
	},
}

// rejectsUnsupportedSyntax reports whether the toolkit rejects the case's patterns for a brace expansion or an extglob, with an error without a code, and toolkit-lib doesn't.
func rejectsUnsupportedSyntax(_ Case, ours, theirs Result) bool {
	return ours.Error == Uncoded && (strings.Contains(ours.Message, "uses a brace expansion") || strings.Contains(ours.Message, "uses an extglob")) && theirs.Error != Uncoded
}

// matchesNoneWhereToolkitLibMatches reports whether the toolkit gives what the case's strategy gives when its patterns match no stack, and toolkit-lib what it gives when they match some.
func matchesNoneWhereToolkitLibMatches(c Case, ours, theirs Result) bool {
	if c.Select == nil {
		return false
	}
	switch c.Select.Strategy {
	case "pattern-match":
		return ours.Error == "" && len(ours.Stacks) == 0 && theirs.Error == "" && len(theirs.Stacks) > 0
	case "pattern-must-match":
		return ours.Error == "NoStacksMatched" && theirs.Error == "" && len(theirs.Stacks) > 0
	case "pattern-must-match-single":
		// Matching none is as ambiguous as matching several, so only matching one differs.
		return ours.Error == "AmbiguousStackSelection" && theirs.Error == "" && len(theirs.Stacks) > 0
	}
	return false
}

// matchesDisjointStacks reports whether the two sides' patterns match disjoint stacks: one side's match none where the other's match some, either way round, or both select stacks and no stack is selected by both.
func matchesDisjointStacks(c Case, ours, theirs Result) bool {
	if matchesNoneWhereToolkitLibMatches(c, ours, theirs) || matchesNoneWhereToolkitLibMatches(c, theirs, ours) {
		return true
	}
	return ours.Error == "" && theirs.Error == "" && len(ours.Stacks) > 0 && len(theirs.Stacks) > 0 && !slices.ContainsFunc(ours.Stacks, func(s string) bool { return slices.Contains(theirs.Stacks, s) })
}

// Report is the outcome of [Compare].
type Report struct {
	// Compared is the number of cases compared.
	Compared int

	// Failures describes each difference no divergence explains, each that isn't the difference the divergence applying to its case expects, and each case a side has no result for.
	Failures []string

	// Explained holds the differences each divergence explains, in the order of the cases, indexed as the divergences given to [Compare].
	Explained [][]string

	// Stale are the divergences that explain no difference.
	Stale []Divergence

	// TextDiffs are the names of the diff cases whose text differs, which is reported but not failed.
	TextDiffs []string
}

// Failed reports whether the comparison fails: a difference no divergence explains, or a divergence that explains none.
func (r Report) Failed() bool {
	return len(r.Failures) > 0 || len(r.Stale) > 0
}

// Compare compares the toolkit's results, ours, with toolkit-lib's, theirs, for each case, and applies the known divergences.
func Compare(cases []Case, ours, theirs map[string]Result, known []Divergence) Report {
	r := Report{Explained: make([][]string, len(known))}
	for _, c := range cases {
		o, okOurs := ours[c.Name]
		t, okTheirs := theirs[c.Name]
		if !okOurs || !okTheirs {
			r.Failures = append(r.Failures, fmt.Sprintf("%s: no result from %s", c.Name, missingSide(okOurs, okTheirs)))
			continue
		}
		r.Compared++
		d := difference(c, o, t)
		if d == "" {
			if c.Diff != nil && o.Error == "" && o.Text != t.Text {
				r.TextDiffs = append(r.TextDiffs, c.Name)
			}
			continue
		}
		i := slices.IndexFunc(known, func(k Divergence) bool { return k.Cases.MatchString(c.Name) })
		switch {
		case i < 0:
			r.Failures = append(r.Failures, c.Name+": "+d)
		case !known[i].Expect(c, o, t):
			r.Failures = append(r.Failures, fmt.Sprintf("%s: %s, which isn't the difference %s explains for the case: %s", c.Name, d, known[i].Decision, known[i].What))
		default:
			r.Explained[i] = append(r.Explained[i], c.Name+": "+d)
		}
	}
	for i, k := range known {
		if len(r.Explained[i]) == 0 {
			r.Stale = append(r.Stale, k)
		}
	}
	return r
}

// ExplainedCount returns the number of differences the divergences explain.
func (r Report) ExplainedCount() int {
	n := 0
	for _, e := range r.Explained {
		n += len(e)
	}
	return n
}

func missingSide(okOurs, okTheirs bool) string {
	switch {
	case !okOurs && !okTheirs:
		return "either side"
	case !okOurs:
		return "the toolkit"
	}
	return "toolkit-lib"
}

// difference describes how the two results of a case differ, apart from the text, or returns "" when they agree.
func difference(c Case, ours, theirs Result) string {
	switch {
	case ours.Error != "" || theirs.Error != "":
		if ours.Error == theirs.Error {
			return ""
		}
		return fmt.Sprintf("the toolkit gives %s, toolkit-lib %s", describe(c, ours), describe(c, theirs))
	case c.Select != nil:
		if slices.Equal(ours.Stacks, theirs.Stacks) {
			return ""
		}
		return fmt.Sprintf("the toolkit gives %s, toolkit-lib %s", describe(c, ours), describe(c, theirs))
	}
	a, errA := canonical(ours.Model)
	b, errB := canonical(theirs.Model)
	if errA != nil || errB != nil {
		return fmt.Sprintf("a model doesn't decode (toolkit: %v; toolkit-lib: %v)", errA, errB)
	}
	if bytes.Equal(a, b) {
		return ""
	}
	return fmt.Sprintf("the models differ\n  toolkit:     %s\n  toolkit-lib: %s", a, b)
}

// describe writes a result for a difference's description.
func describe(c Case, res Result) string {
	switch {
	case res.Error != "":
		return fmt.Sprintf("the error %s (%s)", res.Error, firstLine(res.Message))
	case c.Select != nil:
		return fmt.Sprintf("the stacks [%s]", strings.Join(res.Stacks, ", "))
	}
	return "a diff"
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// canonical returns v with its object members sorted and no insignificant whitespace.
func canonical(v jsontext.Value) ([]byte, error) {
	var x any
	if err := json.Unmarshal(v, &x); err != nil {
		return nil, err
	}
	return json.Marshal(x, json.Deterministic(true))
}
