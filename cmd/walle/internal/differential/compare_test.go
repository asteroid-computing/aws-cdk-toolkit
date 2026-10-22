// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package differential

import (
	"encoding/json/jsontext"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func selectCase(name string) Case {
	return Case{Name: name, Select: &Select{Strategy: "pattern-match", Patterns: []string{"*"}, Expand: "none"}}
}

func diffCase(name string) Case {
	return Case{Name: name, Diff: &Diff{Old: "old.json", New: "new.json"}}
}

func TestReadResults(t *testing.T) {
	got, err := ReadResults(strings.NewReader(`{"name":"a","stacks":[]}` + "\n\n" + `{"name":"b","model":{"x":1},"text":"t"}` + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if a := got["a"]; a.Stacks == nil || len(a.Stacks) != 0 {
		t.Errorf("a's stacks = %#v, want empty", a.Stacks)
	}
	if b := got["b"]; string(b.Model) != `{"x":1}` || b.Text != "t" {
		t.Errorf("b = %+v", b)
	}
	if _, err := ReadResults(strings.NewReader(`{"name":"a"}` + "\n" + `{"name":"a"}` + "\n")); err == nil {
		t.Error("two results for one case read")
	}
}

func TestCompare(t *testing.T) {
	cases := []Case{
		selectCase("select/same"),
		selectCase("select/order"),
		selectCase("select/error"),
		selectCase("select/same-error"),
		diffCase("diff/same"),
		diffCase("diff/member-order"),
		diffCase("diff/model"),
		diffCase("diff/text"),
		selectCase("select/missing"),
	}
	model := func(s string) jsontext.Value { return jsontext.Value(s) }
	ours := map[string]Result{
		"select/same":       {Stacks: []string{"A", "B"}},
		"select/order":      {Stacks: []string{"B", "A"}},
		"select/error":      {Error: Uncoded, Message: "stack pattern uses a brace expansion"},
		"select/same-error": {Error: "NoStacksMatched", Message: "no stacks match"},
		"diff/same":         {Model: model(`{"a":1}`), Text: "t"},
		"diff/member-order": {Model: model(`{"a":1,"b":{"c":true,"d":false}}`), Text: "t"},
		"diff/model":        {Model: model(`{"a":1}`), Text: "t"},
		"diff/text":         {Model: model(`{"a":1}`), Text: "ours"},
	}
	theirs := map[string]Result{
		"select/same":       {Stacks: []string{"A", "B"}},
		"select/order":      {Stacks: []string{"A", "B"}},
		"select/error":      {Stacks: []string{"A"}},
		"select/same-error": {Error: "NoStacksMatched", Message: "No stacks match the name(s) X"},
		"diff/same":         {Model: model(`{"a":1}`), Text: "t"},
		"diff/member-order": {Model: model(`{"b":{"d":false,"c":true},"a":1}`), Text: "t"},
		"diff/model":        {Model: model(`{"a":2}`), Text: "different, but the model fails first"},
		"diff/text":         {Model: model(`{"a":1}`), Text: "theirs"},
		"select/missing":    {Stacks: []string{}},
	}
	known := []Divergence{
		{Decision: "X-D1", Cases: regexp.MustCompile(`^select/error$`), What: "an error", Expect: rejectsUnsupportedSyntax},
		{Decision: "X-D2", Cases: regexp.MustCompile(`^select/nothing$`), What: "nothing", Expect: rejectsUnsupportedSyntax},
	}
	r := Compare(cases, ours, theirs, known)

	if r.Compared != 8 {
		t.Errorf("compared %d cases, want 8", r.Compared)
	}
	var failed []string
	for _, f := range r.Failures {
		name, _, _ := strings.Cut(f, ":")
		failed = append(failed, name)
	}
	if want := []string{"select/order", "diff/model", "select/missing"}; !slices.Equal(failed, want) {
		t.Errorf("failures %q, want the cases %q", r.Failures, want)
	}
	if len(r.Explained[0]) != 1 || !strings.HasPrefix(r.Explained[0][0], "select/error: the toolkit gives the error (no code) (stack pattern uses a brace expansion), toolkit-lib the stacks [A]") {
		t.Errorf("the first divergence explains %q", r.Explained[0])
	}
	if r.ExplainedCount() != 1 {
		t.Errorf("ExplainedCount = %d, want 1", r.ExplainedCount())
	}
	if len(r.Stale) != 1 || r.Stale[0].Decision != "X-D2" {
		t.Errorf("stale divergences %+v, want X-D2's", r.Stale)
	}
	if want := []string{"diff/text"}; !slices.Equal(r.TextDiffs, want) {
		t.Errorf("text differences %q, want %q", r.TextDiffs, want)
	}
	if !r.Failed() {
		t.Error("the comparison didn't fail")
	}
}

func TestCompareStaleAloneFails(t *testing.T) {
	cases := []Case{selectCase("select/a")}
	same := map[string]Result{"select/a": {Stacks: []string{"A"}}}
	r := Compare(cases, same, same, []Divergence{{Decision: "X-D1", Cases: regexp.MustCompile(`.`), Expect: rejectsUnsupportedSyntax}})
	if len(r.Failures) != 0 || len(r.Stale) != 1 || !r.Failed() {
		t.Errorf("a divergence that explains nothing: %+v, failed %v", r, r.Failed())
	}
	if r := Compare(cases, same, same, nil); r.Failed() {
		t.Errorf("agreement without divergences failed: %+v", r)
	}
}

// A divergence that applies to a case whose results differ in a way it doesn't expect doesn't explain the difference: the case fails, and the divergence, explaining nothing, is stale.
func TestCompareUnexpectedDifference(t *testing.T) {
	c := Case{Name: "select/synth/stages/pattern-match/none/brace:{Dev/Network,NoSuchStack}", Select: &Select{Strategy: "pattern-match", Patterns: []string{"{Dev/Network,NoSuchStack}"}, Expand: "none"}}
	theirs := map[string]Result{c.Name: {Stacks: []string{"Dev/Network"}}}
	for name, ours := range map[string]Result{
		"other stacks":          {Stacks: []string{"Dev/Service"}},
		"a coded error":         {Error: "NoStacksMatched", Message: "no stacks match"},
		"another uncoded error": {Error: Uncoded, Message: "invalid stack pattern"},
	} {
		r := Compare([]Case{c}, map[string]Result{c.Name: ours}, theirs, Divergences)
		if len(r.Failures) != 1 || !strings.Contains(r.Failures[0], "which isn't the difference B.4-D1 explains") || r.ExplainedCount() != 0 {
			t.Errorf("with %s: failures %q, explained %d", name, r.Failures, r.ExplainedCount())
		}
	}
	ours := map[string]Result{c.Name: {Error: Uncoded, Message: `stack pattern "{Dev/Network,NoSuchStack}" uses a brace expansion, which is not supported`}}
	if r := Compare([]Case{c}, ours, theirs, Divergences[:1]); len(r.Failures) != 0 || r.ExplainedCount() != 1 {
		t.Errorf("the expected difference: failures %q, explained %d", r.Failures, r.ExplainedCount())
	}
}

func TestMatchesNoneWhereToolkitLibMatches(t *testing.T) {
	sel := func(strategy string) Case { return Case{Select: &Select{Strategy: strategy}} }
	stacks := func(ids ...string) Result { return Result{Stacks: append([]string{}, ids...)} }
	fail := func(code string) Result { return Result{Error: code} }
	for _, tc := range []struct {
		strategy     string
		ours, theirs Result
		want         bool
	}{
		{"pattern-match", stacks(), stacks("Stack1"), true},
		{"pattern-match", stacks("Stack2"), stacks("Stack1"), false},
		{"pattern-match", stacks(), fail("NoStacksMatched"), false},
		{"pattern-must-match", fail("NoStacksMatched"), stacks("Stack1", "Stack2"), true},
		{"pattern-must-match", stacks(), stacks("Stack1"), false},
		{"pattern-must-match", fail("AmbiguousStackSelection"), stacks("Stack1"), false},
		{"pattern-must-match-single", fail("AmbiguousStackSelection"), stacks("Stack1"), true},
		{"pattern-must-match-single", fail("NoStacksMatched"), stacks("Stack1"), false},
		{"all-stacks", stacks(), stacks("Stack1"), false},
	} {
		if got := matchesNoneWhereToolkitLibMatches(sel(tc.strategy), tc.ours, tc.theirs); got != tc.want {
			t.Errorf("%s, toolkit %+v, toolkit-lib %+v: %v, want %v", tc.strategy, tc.ours, tc.theirs, got, tc.want)
		}
	}
	if matchesNoneWhereToolkitLibMatches(Case{Diff: &Diff{}}, stacks(), stacks("Stack1")) {
		t.Error("a diff case matched")
	}
}

func TestMatchesDisjointStacks(t *testing.T) {
	c := Case{Select: &Select{Strategy: "pattern-match"}}
	stacks := func(ids ...string) Result { return Result{Stacks: append([]string{}, ids...)} }
	for _, tc := range []struct {
		ours, theirs Result
		want         bool
	}{
		{stacks(), stacks("Stack1"), true},
		{stacks("test-validate"), stacks(), true},
		{stacks("lower"), stacks("Upper"), true},
		{stacks("lower", "Upper"), stacks("Upper"), false},
		{stacks("Upper"), Result{Error: "NoStacksMatched"}, false},
	} {
		if got := matchesDisjointStacks(c, tc.ours, tc.theirs); got != tc.want {
			t.Errorf("toolkit %+v, toolkit-lib %+v: %v, want %v", tc.ours, tc.theirs, got, tc.want)
		}
	}
	single := Case{Select: &Select{Strategy: "pattern-must-match-single"}}
	if !matchesDisjointStacks(single, stacks("test-validate"), Result{Error: "AmbiguousStackSelection"}) {
		t.Error("the toolkit selecting the one stack toolkit-lib's pattern doesn't match isn't disjoint")
	}
}

func TestRejectsUnsupportedSyntax(t *testing.T) {
	for _, tc := range []struct {
		ours, theirs Result
		want         bool
	}{
		{Result{Error: Uncoded, Message: `stack pattern "{A,B}" uses a brace expansion, which is not supported`}, Result{Stacks: []string{"A"}}, true},
		{Result{Error: Uncoded, Message: `stack pattern "!(A)" uses an extglob, which is not supported`}, Result{Error: "NoStacksMatched"}, true},
		{Result{Error: Uncoded, Message: `invalid stack pattern "[A"`}, Result{Stacks: []string{"A"}}, false},
		{Result{Error: "NoStacksMatched", Message: "uses a brace expansion"}, Result{Stacks: []string{"A"}}, false},
		{Result{Stacks: []string{}}, Result{Stacks: []string{"A"}}, false},
	} {
		if got := rejectsUnsupportedSyntax(Case{}, tc.ours, tc.theirs); got != tc.want {
			t.Errorf("toolkit %+v, toolkit-lib %+v: %v, want %v", tc.ours, tc.theirs, got, tc.want)
		}
	}
}

func TestDivergencesNameTheirDecisions(t *testing.T) {
	for _, d := range Divergences {
		if d.Decision == "" || d.Cases == nil || d.What == "" || d.Expect == nil {
			t.Errorf("divergence %+v doesn't say its decision, its cases, what differs and how", d)
		}
	}
	// The B.4-D1 divergences cover the globs beyond its subset, and not the globs both match alike.
	for name, want := range map[string]bool{
		"select/synth/stages/pattern-match/none/brace:{Dev/Network,NoSuchStack}": true,
		"select/synth/stages/pattern-match/none/extglob:!(Dev/Network)":          true,
		"select/synth/stages/pattern-match/none/class:[[:alpha:]]*":              true,
		"select/synth/stages/pattern-match/none/class:[!A-Z]*":                   true,
		"select/synth/stages/pattern-match/none/class:[A-Za-z]*":                 false,
		"select/synth/stages/pattern-match/none/negation:!Dev/Network":           false,
		"select/synth/stages/pattern-match/none/hierarchical:Dev/Network":        false,
		"diff/golden/paths": false,
	} {
		got := slices.ContainsFunc(Divergences, func(d Divergence) bool { return d.Cases.MatchString(name) })
		if got != want {
			t.Errorf("a divergence covers %s: %v, want %v", name, got, want)
		}
	}
}
