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
		"select/error":      {Error: uncodedName, Message: "stack pattern uses a brace expansion"},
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
		{Decision: "X-D1", Cases: regexp.MustCompile(`^select/error$`), What: "an error"},
		{Decision: "X-D2", Cases: regexp.MustCompile(`^select/nothing$`), What: "nothing"},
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
	r := Compare(cases, same, same, []Divergence{{Decision: "X-D1", Cases: regexp.MustCompile(`.`)}})
	if len(r.Failures) != 0 || len(r.Stale) != 1 || !r.Failed() {
		t.Errorf("a divergence that explains nothing: %+v, failed %v", r, r.Failed())
	}
	if r := Compare(cases, same, same, nil); r.Failed() {
		t.Errorf("agreement without divergences failed: %+v", r)
	}
}

// uncodedName is the name diffcheck gives an error without a code.
const uncodedName = "(no code)"

func TestDivergencesNameTheirDecisions(t *testing.T) {
	for _, d := range Divergences {
		if d.Decision == "" || d.Cases == nil || d.What == "" {
			t.Errorf("divergence %+v doesn't say its decision, its cases and what differs", d)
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
