// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package differential

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// stagedAssembly is a fake assembly of two stacks in a Stage, as diffcheck's inventory lists one.
var stagedAssembly = Assembly{
	Name: "synth/fake",
	Dir:  "/work/fake/cdk.out",
	Stacks: []Stack{
		{ID: "DevNetwork1234", HierarchicalID: "Dev/Network", DisplayName: "Dev/Network (Dev-Network)", TemplateFile: "/work/fake/cdk.out/assembly-Dev/DevNetwork1234.template.json"},
		{ID: "DevService5678", HierarchicalID: "Dev/Service", DisplayName: "Dev/Service (Dev-Service)", TemplateFile: "/work/fake/cdk.out/assembly-Dev/DevService5678.template.json"},
	},
}

func TestPatternSets(t *testing.T) {
	var got []string
	for _, s := range patternSets(stagedAssembly.Stacks) {
		got = append(got, s.label)
	}
	want := []string{
		"id:DevNetwork1234", "display:Dev/Network (Dev-Network)", "hierarchical:Dev/Network",
		"id:DevService5678", "display:Dev/Service (Dev-Service)", "hierarchical:Dev/Service",
		"glob:*", "glob:**", "glob:Dev/*",
		"none:NoSuchStack",
		"two:Dev/Network Dev/Service",
		"empty:",
		"brace:{Dev/Network,NoSuchStack}",
		"extglob:@(Dev/Network)", "extglob:!(Dev/Network)",
		"class:[A-Za-z]*", "class:[!A-Z]*", "class:[[:alpha:]]*",
		"negation:!Dev/Network", "negation:!!Dev/Network", "negation:* !Dev/Network",
	}
	if !slices.Equal(got, want) {
		t.Errorf("pattern sets:\ngot  %q\nwant %q", got, want)
	}
}

func TestPatternSetsOfOneStack(t *testing.T) {
	// A stack whose ID is its hierarchical ID and display name gives one pattern for the three, and two patterns at once are it and a pattern matching nothing.
	sets := patternSets([]Stack{{ID: "Stack1", HierarchicalID: "Stack1", DisplayName: "Stack1"}})
	var labels []string
	for _, s := range sets {
		labels = append(labels, s.label)
	}
	if !slices.Contains(labels, "id:Stack1") || slices.Contains(labels, "hierarchical:Stack1") || slices.Contains(labels, "display:Stack1") {
		t.Errorf("the stack's patterns aren't one: %q", labels)
	}
	if !slices.Contains(labels, "two:Stack1 NoSuchStack") {
		t.Errorf("no two patterns of the stack and one matching nothing: %q", labels)
	}
}

func TestPatternSetsOfNoStacks(t *testing.T) {
	// An assembly that fails to load has no stacks, and still gets the globs.
	sets := patternSets(nil)
	var labels []string
	for _, s := range sets {
		labels = append(labels, s.label)
	}
	for _, want := range []string{"glob:*", "glob:**", "none:NoSuchStack", "empty:", "negation:!NoSuchStack"} {
		if !slices.Contains(labels, want) {
			t.Errorf("no %s among %q", want, labels)
		}
	}
}

func TestSelectionCases(t *testing.T) {
	cases := SelectionCases(stagedAssembly)
	sets := len(patternSets(stagedAssembly.Stacks))
	// Three pattern strategies, three expansions, each pattern set; three other strategies, three expansions, two sets.
	if want := 3*3*sets + 3*3*2; len(cases) != want {
		t.Errorf("%d cases, want %d", len(cases), want)
	}
	if dups := Duplicates(cases); len(dups) > 0 {
		t.Errorf("cases with the same name: %q", dups)
	}
	want := Case{
		Name:   "select/synth/fake/pattern-must-match/upstream/two:Dev/Network Dev/Service",
		Select: &Select{Assembly: "/work/fake/cdk.out", Strategy: "pattern-must-match", Patterns: []string{"Dev/Network", "Dev/Service"}, Expand: "upstream"},
	}
	if !slices.ContainsFunc(cases, func(c Case) bool { return reflect.DeepEqual(c, want) }) {
		t.Errorf("no case %+v", want)
	}
	for _, c := range cases {
		if c.Select.Patterns == nil {
			t.Errorf("%s: nil patterns, which the driver would send as undefined", c.Name)
		}
		if strings.HasPrefix(c.Select.Strategy, "pattern-") {
			continue
		}
		if !strings.HasSuffix(c.Name, "/empty:") && !strings.HasSuffix(c.Name, "/hierarchical:Dev/Network") {
			t.Errorf("%s: a strategy that ignores patterns has more than none and the first stack's", c.Name)
		}
	}
}

func TestDiffCases(t *testing.T) {
	pairs := []Pair{{Name: "golden/paths", Diff: Diff{Old: "/g/paths/old.json", New: "/g/paths/new.json", Paths: map[string]string{"Queue": "/MyStack/Queue"}}}}
	got := DiffCases([]Assembly{stagedAssembly}, "/work/empty.template.json", pairs)
	network := stagedAssembly.Stacks[0].TemplateFile
	want := []Case{
		{Name: "diff/synth/fake/Dev/Network/added", Diff: &Diff{Old: "/work/empty.template.json", New: network}},
		{Name: "diff/synth/fake/Dev/Network/unchanged", Diff: &Diff{Old: network, New: network}},
	}
	if len(got) != 5 {
		t.Fatalf("%d cases, want 5", len(got))
	}
	if !reflect.DeepEqual(got[:2], want) {
		t.Errorf("the first stack's cases = %+v, want %+v", got[:2], want)
	}
	if got[4].Name != "diff/golden/paths" || !reflect.DeepEqual(*got[4].Diff, pairs[0].Diff) {
		t.Errorf("the pair's case = %+v", got[4])
	}
}

func TestReadPair(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "options.json"), []byte(`{"color": true, "paths": {"Bucket": "/MyStack/Bucket"}, "moves": {"Moved": {"Direction": "from"}}, "contextLines": 1, "security": true, "import": true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := ReadPair("golden/color", dir)
	if err != nil {
		t.Fatal(err)
	}
	want := Pair{Name: "golden/color", Diff: Diff{Old: filepath.Join(dir, "old.json"), New: filepath.Join(dir, "new.json"), Import: true, Security: true, Paths: map[string]string{"Bucket": "/MyStack/Bucket"}, ContextLines: 1}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ReadPair = %+v, want %+v", got, want)
	}

	// Without options.json, the defaults.
	got, err = ReadPair("pair/plain", t.TempDir())
	if err != nil || got.Diff.Paths != nil || got.Diff.ContextLines != 0 || !strings.HasSuffix(got.Diff.New, "new.json") {
		t.Errorf("ReadPair without options = %+v, %v", got, err)
	}
}
