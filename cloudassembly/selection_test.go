// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cloudassembly

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// testStack is a stack for testAssembly: upstream's TestStackArtifact, whose artifact ID is its stack name.
type testStack struct {
	id          string
	displayName string
	depends     []string
	validate    bool
}

// testAssembly writes and loads an assembly of top-level stacks, as upstream's TestCloudAssemblySource does.
func testAssembly(t *testing.T, stacks ...testStack) *Assembly {
	t.Helper()
	m := Manifest{Version: SchemaVersion}
	for _, s := range stacks {
		props := `{"templateFile":"` + s.id + `.template.json"}`
		if s.validate {
			props = `{"templateFile":"` + s.id + `.template.json","validateOnSynth":true}`
		}
		m.Artifacts.Set(s.id, ArtifactManifest{Type: ArtifactTypeStack, Environment: "aws://123456789012/here", Dependencies: s.depends, Properties: []byte(props), DisplayName: s.displayName})
	}
	a, err := Load(writeAssembly(t, m), LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// selectIDs selects from a and returns the sorted hierarchical IDs of the stacks selected.
func selectIDs(t *testing.T, a *Assembly, sel Selector) []string {
	t.Helper()
	got, err := a.SelectStacks(sel, SelectOptions{})
	if err != nil {
		t.Fatalf("SelectStacks(%+v): %v", sel, err)
	}
	return slices.Sorted(slices.Values(hierarchicalIDs(got.Stacks)))
}

// selectErr selects from a, which must fail with a toolkit error with the given code whose message contains want.
func selectErr(t *testing.T, a *Assembly, sel Selector, code, want string) {
	t.Helper()
	_, err := a.SelectStacks(sel, SelectOptions{})
	var e *cdkerr.Error
	if !errors.As(err, &e) || e.Kind != cdkerr.KindToolkit || e.Code != code || !strings.Contains(err.Error(), want) {
		t.Errorf("SelectStacks(%+v) error = %v, want a toolkit error with code %q containing %q", sel, err, code, want)
	}
}

// Ported from upstream's stack-selection-exclusion.test.ts.
func TestExclusionPatterns(t *testing.T) {
	a := testAssembly(t,
		testStack{id: "StackA", displayName: "Prod/StackA"},
		testStack{id: "StackB", displayName: "Prod/StackB"},
		testStack{id: "Canary", displayName: "Prod/Canary"},
		testStack{id: "DevStack", displayName: "Dev/DevStack"},
	)
	tests := []struct {
		name     string
		patterns []string
		want     []string
	}{
		{"a single exclusion selects everything else", []string{"!Prod/StackB"}, []string{"Dev/DevStack", "Prod/Canary", "Prod/StackA"}},
		{"multiple exclusions remove all of the stacks they match", []string{"!Prod/StackB", "!Prod/Canary"}, []string{"Dev/DevStack", "Prod/StackA"}},
		{"an exclusion narrows down the stacks matched by the other patterns", []string{"Prod/StackA", "!Prod/Canary"}, []string{"Prod/StackA"}},
		{"a doubled ! cancels out", []string{"!!Prod/StackA"}, []string{"Prod/StackA"}},
		{"patterns without an exclusion are unaffected", []string{"Prod/StackA", "Dev/*"}, []string{"Dev/DevStack", "Prod/StackA"}},
		{"a bare ! excludes nothing", []string{"!"}, []string{"Dev/DevStack", "Prod/Canary", "Prod/StackA", "Prod/StackB"}},
		{"an empty pattern list still selects nothing", []string{}, nil},
	}
	for _, tt := range tests {
		if got := selectIDs(t, a, Selector{Strategy: StrategyPatternMatch, Patterns: tt.patterns}); !slices.Equal(got, tt.want) {
			t.Errorf("%s: %q selected %q, want %q", tt.name, tt.patterns, got, tt.want)
		}
	}

	// Upstream selects StackB here, reading !(StackA) as an extglob; path.Match has no extglobs, so it is an error rather than a pattern that matches nothing.
	selectErr(t, a, Selector{Strategy: StrategyPatternMatch, Patterns: []string{"!(StackA)"}}, "", "uses an extglob")
}

// Ported from upstream's stack-selection-exclusion.test.ts.
func TestExclusionAndExpansion(t *testing.T) {
	a := testAssembly(t,
		testStack{id: "DependencyStack"},
		testStack{id: "DependentStack", depends: []string{"DependencyStack"}},
	)
	patterns := []string{"DependentStack", "!DependencyStack"}

	// An excluded stack is still pulled back in as a dependency: the toolkit cannot deploy the dependent stack without it.
	if got := selectIDs(t, a, Selector{Strategy: StrategyPatternMatch, Patterns: patterns, Expand: ExpandUpstream}); !slices.Equal(got, []string{"DependencyStack", "DependentStack"}) {
		t.Errorf("with upstream expansion: selected %q", got)
	}
	if got := selectIDs(t, a, Selector{Strategy: StrategyPatternMatch, Patterns: patterns, Expand: ExpandNone}); !slices.Equal(got, []string{"DependentStack"}) {
		t.Errorf("without expansion: selected %q", got)
	}
}

// Ported from upstream's stack-selection-expand.test.ts: expansion finds stacks by hierarchical ID, which differs from the artifact ID when there is a display name.
func TestExpansionWithDisplayName(t *testing.T) {
	a := testAssembly(t,
		testStack{id: "DependencyStack", displayName: "CustomDisplayName"},
		testStack{id: "DownstreamStack", depends: []string{"DependencyStack"}},
	)
	want := []string{"CustomDisplayName", "DownstreamStack"}
	if got := selectIDs(t, a, Selector{Strategy: StrategyPatternMatch, Patterns: []string{"CustomDisplayName"}, Expand: ExpandDownstream}); !slices.Equal(got, want) {
		t.Errorf("downstream: selected %q, want %q", got, want)
	}
	if got := selectIDs(t, a, Selector{Strategy: StrategyPatternMatch, Patterns: []string{"DownstreamStack"}, Expand: ExpandUpstream}); !slices.Equal(got, want) {
		t.Errorf("upstream: selected %q, want %q", got, want)
	}
}

// Ported from upstream's stack-selection-message.test.ts.
func TestMultipleStacksMessage(t *testing.T) {
	stack := func(id string) *Stack { return &Stack{ArtifactInfo: ArtifactInfo{ID: id}} }

	staged := []*Stack{stack("MyStage/StackA"), stack("MyStage/StackB")}
	msg := multipleStacksMessage(nil, staged)
	if !strings.Contains(msg, "Some of these stacks are nested inside a Stage") || !strings.Contains(msg, "'MyStage/*'") {
		t.Errorf("all stacks in a Stage: message %q does not point at 'MyStage/*'", msg)
	}

	top := []*Stack{stack("TopLevel")}
	mixed := append(slices.Clone(top), stack("StageOne/StackA"), stack("StageOne/StackB"), stack("StageTwo/StackC"))
	msg = multipleStacksMessage(top, mixed)
	if !strings.Contains(msg, "'StageOne/*'") || !strings.Contains(msg, "'StageTwo/*'") || strings.Count(msg, "'StageOne/*'") != 1 {
		t.Errorf("two Stages: message %q should name each Stage's pattern once", msg)
	}
	if strings.Contains(msg, "'TopLevel/*'") {
		t.Errorf("two Stages: message %q names a pattern for a top-level stack", msg)
	}

	flat := []*Stack{stack("StackA"), stack("StackB")}
	msg = multipleStacksMessage(flat, flat)
	if !strings.Contains(msg, "Stacks: StackA · StackB") || strings.Contains(msg, "Stage") {
		t.Errorf("flat app: message %q", msg)
	}
}

// Ported from the selection tests of upstream's packages/aws-cdk/test/cxapp/cloud-assembly.test.ts.
func TestSelectionStrategies(t *testing.T) {
	a := testAssembly(t,
		testStack{id: "withouterrors", displayName: "withouterrorsNODEPATH"},
		testStack{id: "witherrors"},
		testStack{id: "withwarns"},
	)
	if got := selectIDs(t, a, Selector{Strategy: StrategyPatternMatch, Patterns: []string{"with*"}}); len(got) != 3 {
		t.Errorf("with*: selected %q, want all three", got)
	}
	if got := selectIDs(t, a, Selector{Strategy: StrategyAllStacks}); len(got) != 3 {
		t.Errorf("all stacks: selected %q", got)
	}
	if got := selectIDs(t, a, Selector{Strategy: StrategyPatternMatch}); len(got) != 0 {
		t.Errorf("no patterns: selected %q", got)
	}
	if got := selectIDs(t, a, Selector{Strategy: StrategyPatternMatch, Patterns: []string{"withouterrorsNODEPATH", "withouterrorsNODEPATH"}}); !slices.Equal(got, []string{"withouterrorsNODEPATH"}) {
		t.Errorf("a repeated pattern: selected %q", got)
	}
	selectErr(t, a, Selector{Strategy: StrategyOnlySingle}, "MultipleStacksWithoutSelector", "since this app includes more than a single stack, specify which stacks to use (wildcards are supported) or specify `--all`")
	selectErr(t, a, Selector{Strategy: StrategyOnlySingle}, "MultipleStacksWithoutSelector", "withouterrorsNODEPATH")

	empty := testAssembly(t)
	if got := selectIDs(t, empty, Selector{Strategy: StrategyAllStacks, AllowEmpty: true}); len(got) != 0 {
		t.Errorf("no stacks, AllowEmpty: selected %q", got)
	}
	selectErr(t, empty, Selector{Strategy: StrategyAllStacks}, "NoStacksInApp", "this app contains no stacks")
	// AllowEmpty holds whatever the strategy.
	if got := selectIDs(t, empty, Selector{Strategy: StrategyPatternMustMatch, Patterns: []string{"x"}, AllowEmpty: true}); len(got) != 0 {
		t.Errorf("no stacks, AllowEmpty, must match: selected %q", got)
	}

	single := testAssembly(t, testStack{id: "Only"}, testStack{id: "Other", depends: []string{"Only"}})
	selectErr(t, single, Selector{Strategy: StrategyPatternMustMatch, Patterns: []string{"Nope", "Neither"}}, "NoStacksMatched", "no stacks match the name(s) Nope,Neither")
	selectErr(t, single, Selector{Strategy: StrategyPatternMustMatchSingle, Patterns: []string{"*"}}, "AmbiguousStackSelection", "please choose a specific stack for import [Only,Other]")
	// The single-stack check comes after expansion.
	selectErr(t, single, Selector{Strategy: StrategyPatternMustMatchSingle, Patterns: []string{"Other"}, Expand: ExpandUpstream}, "AmbiguousStackSelection", "")
	if got := selectIDs(t, single, Selector{Strategy: StrategyPatternMustMatchSingle, Patterns: []string{"Other"}}); !slices.Equal(got, []string{"Other"}) {
		t.Errorf("must match single: selected %q", got)
	}

	selectErr(t, a, Selector{}, "", "no stack selection strategy")
	selectErr(t, a, Selector{Strategy: "some"}, "", `unknown stack selection strategy "some"`)
	selectErr(t, a, Selector{Strategy: StrategyAllStacks, Expand: "sideways"}, "", `unknown stack selection expansion "sideways"`)
	selectErr(t, a, Selector{Strategy: StrategyPatternMatch, Patterns: []string{"[x"}}, "", `invalid stack pattern "[x"`)
}

// The fixture corpus's Stages: selection over nested assemblies.
func TestSelectionOverStages(t *testing.T) {
	stages := loadFixture(t, "stages")          // Dev/Network, Dev/Service, Prod/Network, Prod/Service; each Service depends on its Network
	mixed := loadFixture(t, "stack-with-stage") // TopLevelStack, and Stage/StackInStage
	stageOnly := loadFixture(t, "stage-only")   // Stage/StackInStage

	tests := []struct {
		name string
		a    *Assembly
		sel  Selector
		want []string
	}{
		{"* matches top-level stacks only", mixed, Selector{Strategy: StrategyPatternMatch, Patterns: []string{"*"}}, []string{"TopLevelStack"}},
		{"** matches stacks in Stages", mixed, Selector{Strategy: StrategyPatternMatch, Patterns: []string{"**"}}, []string{"Stage/StackInStage", "TopLevelStack"}},
		{"a Stage's stacks", stages, Selector{Strategy: StrategyPatternMatch, Patterns: []string{"Prod/*"}}, []string{"Prod/Network", "Prod/Service"}},
		{"** in the middle", stages, Selector{Strategy: StrategyPatternMatch, Patterns: []string{"**/Service"}}, []string{"Dev/Service", "Prod/Service"}},
		{"excluding a Stage", stages, Selector{Strategy: StrategyPatternMatch, Patterns: []string{"!Prod/*"}}, []string{"Dev/Network", "Dev/Service"}},
		{"a class", stages, Selector{Strategy: StrategyPatternMatch, Patterns: []string{"[^D]*/N*"}}, []string{"Prod/Network"}},
		{"a class whose ! is a member, as picomatch reads it", stages, Selector{Strategy: StrategyPatternMatch, Patterns: []string{"[!D]*/N*"}}, []string{"Dev/Network"}},
		{"upstream across a Stage", stages, Selector{Strategy: StrategyPatternMatch, Patterns: []string{"Dev/Service"}, Expand: ExpandUpstream}, []string{"Dev/Network", "Dev/Service"}},
		{"downstream across a Stage", stages, Selector{Strategy: StrategyPatternMatch, Patterns: []string{"*/Network"}, Expand: ExpandDownstream}, []string{"Dev/Network", "Dev/Service", "Prod/Network", "Prod/Service"}},
		{"all stacks", mixed, Selector{Strategy: StrategyAllStacks}, []string{"Stage/StackInStage", "TopLevelStack"}},
		{"main assembly", mixed, Selector{Strategy: StrategyMainAssembly}, []string{"TopLevelStack"}},
		{"only single ignores Stages", mixed, Selector{Strategy: StrategyOnlySingle}, []string{"TopLevelStack"}},
	}
	for _, tt := range tests {
		if got := selectIDs(t, tt.a, tt.sel); !slices.Equal(got, tt.want) {
			t.Errorf("%s: selected %q, want %q", tt.name, got, tt.want)
		}
	}

	selectErr(t, stageOnly, Selector{Strategy: StrategyMainAssembly}, "NoStackInMainAssembly", "no stack found in the main cloud assembly")
	selectErr(t, stageOnly, Selector{Strategy: StrategyOnlySingle}, "MultipleStacksWithoutSelector", "'Stage/*'")

	// Before schema version 10, selection only sees the top-level assembly.
	old := *mixed
	old.Manifest.Version = "9.0.0"
	if got := selectIDs(t, &old, Selector{Strategy: StrategyAllStacks}); !slices.Equal(got, []string{"TopLevelStack"}) {
		t.Errorf("schema version 9: selected %q", got)
	}
}

func TestSelectionOrderAndAdded(t *testing.T) {
	stages := loadFixture(t, "stages")

	// Stacks come in the assembly's order, not the order they were matched or added in.
	got, err := stages.SelectStacks(Selector{Strategy: StrategyPatternMatch, Patterns: []string{"Prod/Service", "Dev/Service"}, Expand: ExpandUpstream}, SelectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"Dev/Network", "Dev/Service", "Prod/Network", "Prod/Service"}; !slices.Equal(hierarchicalIDs(got.Stacks), want) {
		t.Errorf("stacks = %q, want %q", hierarchicalIDs(got.Stacks), want)
	}
	if want := []string{"Dev/Network", "Prod/Network"}; !slices.Equal(got.Added, want) {
		t.Errorf("added upstream = %q, want %q", got.Added, want)
	}

	got, err = stages.SelectStacks(Selector{Strategy: StrategyMainAssembly, Expand: ExpandDownstream}, SelectOptions{})
	if err == nil || !strings.Contains(err.Error(), "no stack found") {
		t.Errorf("main assembly of stages: %v, %v", got, err)
	}

	// Transitive expansion, both ways.
	chain := testAssembly(t, testStack{id: "A"}, testStack{id: "B", depends: []string{"A"}}, testStack{id: "C", depends: []string{"B"}})
	got, _ = chain.SelectStacks(Selector{Strategy: StrategyPatternMatch, Patterns: []string{"C"}, Expand: ExpandUpstream}, SelectOptions{})
	if !slices.Equal(got.Added, []string{"B", "A"}) {
		t.Errorf("upstream of C added %q", got.Added)
	}
	got, _ = chain.SelectStacks(Selector{Strategy: StrategyPatternMatch, Patterns: []string{"A"}, Expand: ExpandDownstream}, SelectOptions{})
	if !slices.Equal(got.Added, []string{"B", "C"}) {
		t.Errorf("downstream of A added %q", got.Added)
	}
	got, _ = chain.SelectStacks(Selector{Strategy: StrategyPatternMatch, Patterns: []string{"*"}, Expand: ExpandUpstream}, SelectOptions{})
	if got.Added != nil {
		t.Errorf("nothing to add, but added %q", got.Added)
	}
}

func TestSuggestions(t *testing.T) {
	stages := loadFixture(t, "stages")
	patterns := []string{"prod/*", "!dev/network", "Dev/Service", "Nope"}
	for _, strategy := range []Strategy{StrategyPatternMatch, StrategyPatternMustMatch} {
		got, err := stages.SelectStacks(Selector{Strategy: strategy, Patterns: patterns}, SelectOptions{SuggestPatternMatches: true})
		if err != nil {
			t.Fatal(err)
		}
		want := map[string][]string{
			"prod/*":       {"Prod/Network", "Prod/Service"},
			"!dev/network": {"Dev/Network"},
			"Nope":         {},
		}
		if !maps.EqualFunc(got.Suggestions, want, slices.Equal) {
			t.Errorf("%s: suggestions = %q, want %q", strategy, got.Suggestions, want)
		}
	}

	got, _ := stages.SelectStacks(Selector{Strategy: StrategyPatternMatch, Patterns: patterns}, SelectOptions{})
	if got.Suggestions != nil {
		t.Errorf("suggestions without the option: %q", got.Suggestions)
	}
	got, _ = stages.SelectStacks(Selector{Strategy: StrategyAllStacks, Patterns: patterns}, SelectOptions{SuggestPatternMatches: true})
	if got.Suggestions != nil {
		t.Errorf("suggestions for all stacks: %q", got.Suggestions)
	}
}

func TestParsePattern(t *testing.T) {
	tests := []struct {
		in      string
		exclude bool
		glob    string
	}{
		{"Stack", false, "Stack"},
		{"!Stack", true, "Stack"},
		{"!!Stack", false, "Stack"},
		{"!!!Stack", true, "Stack"},
		{"!", true, ""},
		{"[!a]*", false, "[!a]*"},
		{"![!a]*", true, "[!a]*"},
		{"[^a]*", false, "[^a]*"},
		{`\[!a]`, false, `\[!a]`},
		{`a\{b`, false, `a\{b`},
	}
	for _, tt := range tests {
		p, err := parsePattern(tt.in)
		if err != nil || p.exclude != tt.exclude || p.glob != tt.glob {
			t.Errorf("parsePattern(%q) = %+v, %v; want exclude %v, glob %q", tt.in, p, err, tt.exclude, tt.glob)
		}
	}
	for in, want := range map[string]string{
		"{a,b}/*":    "brace expansion",
		"!{a,b}":     "brace expansion",
		"!(a)":       "extglob",
		"+(a|b)":     "extglob",
		"Stage/@(a)": "extglob",
		"[a":         "invalid stack pattern",
		"a/[/b":      "invalid stack pattern",
	} {
		if _, err := parsePattern(in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("parsePattern(%q) error = %v, want one about %s", in, err, want)
		}
	}
}

func TestMatchGlob(t *testing.T) {
	tests := []struct {
		glob, id string
		want     bool
	}{
		{"*", "Stack", true},
		{"*", "Stage/Stack", false},
		{"**", "Stack", true},
		{"**", "a/b/c", true},
		{"Stage/**", "Stage", true},
		{"Stage/**", "Stage/a/b", true},
		{"Stage/**", "Other/a", false},
		{"**/Stack", "Stack", true},
		{"**/Stack", "a/b/Stack", true},
		{"a/**/b", "a/b", true},
		{"a/**/b", "a/x/y/b", true},
		{"a/**/b", "a/x/y/c", false},
		{"a**", "abc", true},
		{"a**", "a/b", false},
		{"St?ck", "Stack", true},
		{"[^S]*", "Stack", false},
		{`a\*`, "a*", true},
		{`a\*`, "ab", false},
		{"Stack", "stack", false},
		{"", "", true},
		{"", "a", false},
	}
	for _, tt := range tests {
		if got := matchGlob(tt.glob, tt.id); got != tt.want {
			t.Errorf("matchGlob(%q, %q) = %v, want %v", tt.glob, tt.id, got, tt.want)
		}
	}
}

func TestStacksForValidation(t *testing.T) {
	a := testAssembly(t, testStack{id: "A", validate: true}, testStack{id: "B"}, testStack{id: "C", validate: true})
	if got := hierarchicalIDs(a.StacksForValidation()); !slices.Equal(got, []string{"A", "C"}) {
		t.Errorf("StacksForValidation = %q", got)
	}
}
