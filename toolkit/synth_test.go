// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/lock"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// testToolkit returns a toolkit that sends its messages to a recorder.
func testToolkit(t *testing.T) (*Toolkit, *toolkittest.Recorder) {
	t.Helper()
	rec := &toolkittest.Recorder{}
	tk, err := New(Options{Host: rec})
	if err != nil {
		t.Fatal(err)
	}
	return tk, rec
}

// fixtureBuilder returns a builder that synthesizes by copying the named fixture assembly into its output directory.
func fixtureBuilder(t *testing.T, name string) AssemblyBuilder {
	dir := fixtures.CloudAssembly(t, name)
	return func(_ context.Context, p BuilderProps) (string, error) {
		return p.Outdir, os.CopyFS(p.Outdir, os.DirFS(dir))
	}
}

// fixtureSource returns a source that synthesizes the named fixture assembly into outdir, or a temporary directory when outdir is empty.
func fixtureSource(t *testing.T, name, outdir string) Source {
	return FromAssemblyBuilder(fixtureBuilder(t, name), AssemblyBuilderOptions{Outdir: outdir, DisableDefaultEnvironment: true})
}

// wantNoLocks fails the test if anything still holds a lock on dir.
func wantNoLocks(t *testing.T, dir string) {
	t.Helper()
	l, err := lock.Write(dir)
	if err != nil {
		t.Fatalf("%s is still locked: %v", dir, err)
	}
	l.Release()
}

// oneMessage returns the only message with code, failing the test unless there is exactly one.
func oneMessage(t *testing.T, rec *toolkittest.Recorder, code string) iohost.Message {
	t.Helper()
	msgs := rec.WithCode(code)
	if len(msgs) != 1 {
		t.Fatalf("got %d %s messages, want 1", len(msgs), code)
	}
	return msgs[0]
}

func TestSynthSeveralStacks(t *testing.T) {
	tk, rec := testToolkit(t)
	a, err := tk.Synth(t.Context(), fixtureSource(t, "two-empty-stacks", ""), SynthOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	msg := oneMessage(t, rec, iohost.ToolkitI1902.ID)
	data, _ := iohost.ToolkitI1902.Data(msg)
	if msg.Action != iohost.ActionSynth || msg.Level != iohost.LevelResult || !strings.HasPrefix(msg.Text, "Successfully synthesized to ") {
		t.Errorf("I1902 = %+v", msg)
	}
	if data.StacksCount != 2 || !slices.Equal(data.StackIDs, []string{"Stack1", "Stack2"}) || data.AssemblyDirectory != a.Dir {
		t.Errorf("I1902 data = %+v", data)
	}
	if !slices.ContainsFunc(rec.Messages(), func(m iohost.Message) bool {
		return m.Text == "Supply a stack id (Stack1, Stack2) to display its template."
	}) {
		t.Error("no message saying how to see a template")
	}
	if len(rec.WithCode(iohost.ToolkitI1901.ID)) != 0 {
		t.Error("I1901 sent for several stacks")
	}
}

func TestSynthSpan(t *testing.T) {
	tk, rec := testToolkit(t)
	a, err := tk.Synth(t.Context(), fixtureSource(t, "two-empty-stacks", ""), SynthOptions{})
	if err != nil {
		t.Fatal(err)
	}
	a.Close()

	start, _ := iohost.ToolkitI1001.Data(oneMessage(t, rec, iohost.ToolkitI1001.ID))
	if start.Stacks.Strategy != cloudassembly.StrategyAllStacks {
		t.Errorf("I1001 selector = %+v, want all stacks", start.Stacks)
	}
	end, _ := iohost.ToolkitI1000.Data(oneMessage(t, rec, iohost.ToolkitI1000.ID))
	want := map[string]int{"stacks": 2, "assemblies": 1, "errorAnns": 0, "warnings": 0}
	if !maps.Equal(end.Counters, want) || end.Err != nil {
		t.Errorf("I1000 counters = %v, err = %v; want %v", end.Counters, end.Err, want)
	}
}

func TestSynthSpanCountsAnnotationsAndNestedAssemblies(t *testing.T) {
	dir := writeStacks(t,
		testStack{name: "A", metadata: `{"/A": [{"type": "aws:cdk:error", "data": "broken"}, {"type": "aws:cdk:error-code", "data": "Code1"}, {"type": "aws:cdk:warning", "data": "careful"}]}`},
		testStack{name: "B", metadata: `{"/B": [{"type": "aws:cdk:error-code", "data": "Code1"}, {"type": "aws:cdk:warning", "data": "again"}]}`},
	)
	tk, rec := testToolkit(t)
	if _, err := tk.List(t.Context(), FromAssemblyDirectory(dir, AssemblyDirectoryOptions{}), ListOptions{}); err != nil {
		t.Fatal(err)
	}
	end, _ := iohost.ToolkitI1000.Data(oneMessage(t, rec, iohost.ToolkitI1000.ID))
	want := map[string]int{"stacks": 2, "assemblies": 1, "errorAnns": 1, "warnings": 2, "errorAnn:Code1": 2}
	if !maps.Equal(end.Counters, want) {
		t.Errorf("counters = %v, want %v", end.Counters, want)
	}

	rec = &toolkittest.Recorder{}
	tk, _ = New(Options{Host: rec})
	if _, err := tk.List(t.Context(), FromAssemblyDirectory(fixtures.CloudAssembly(t, "stages"), AssemblyDirectoryOptions{}), ListOptions{}); err != nil {
		t.Fatal(err)
	}
	end, _ = iohost.ToolkitI1000.Data(oneMessage(t, rec, iohost.ToolkitI1000.ID))
	if end.Counters["assemblies"] != 3 || end.Counters["stacks"] != 4 {
		t.Errorf("stages counters = %v, want 3 assemblies and 4 stacks", end.Counters)
	}
}

func TestSynthOneStack(t *testing.T) {
	tk, rec := testToolkit(t)
	a, err := tk.Synth(t.Context(), fixtureSource(t, "stack-with-bucket", ""), SynthOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	msg := oneMessage(t, rec, iohost.ToolkitI1901.ID)
	data, _ := iohost.ToolkitI1901.Data(msg)
	if msg.Level != iohost.LevelResult || !strings.HasPrefix(msg.Text, "Successfully synthesized to ") {
		t.Errorf("I1901 = %+v", msg)
	}
	if data.StacksCount != 1 || data.Stack.HierarchicalID != "Stack1" || data.Stack.StackName != "Stack1" {
		t.Errorf("I1901 data = %+v", data)
	}
	if strings.Contains(data.Stack.StringifiedJSON, "CheckBootstrapVersion") || data.Stack.Template["Rules"] != nil {
		t.Error("the template still has the CheckBootstrapVersion rule")
	}
	var fromJSON map[string]any
	if err := json.Unmarshal([]byte(data.Stack.StringifiedJSON), &fromJSON); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(data.Stack.Template, fromJSON) {
		t.Errorf("StringifiedJSON differs from Template:\n%v\n%v", data.Stack.Template, fromJSON)
	}
	fromYAML, err := cfntemplate.ParseYAML([]byte(data.Stack.StringifiedYAML))
	if err != nil {
		t.Fatal(err)
	}
	if j, _ := cfntemplate.FormatJSON(fromYAML, "  "); string(j) != data.Stack.StringifiedJSON {
		t.Errorf("StringifiedYAML differs from StringifiedJSON:\n%s\n%s", data.Stack.StringifiedYAML, data.Stack.StringifiedJSON)
	}
	if len(rec.WithCode(iohost.ToolkitI1902.ID)) != 0 {
		t.Error("I1902 sent for one stack")
	}
}

func TestObscuredTemplate(t *testing.T) {
	tests := []struct {
		name, template, want, wantYAML string
	}{
		{
			"the only rule removes Rules",
			`{"Resources": {}, "Rules": {"CheckBootstrapVersion": {"Assertions": []}}, "Outputs": {}}`,
			"{\n  \"Resources\": {},\n  \"Outputs\": {}\n}",
			"Resources: {}\nOutputs: {}\n",
		},
		{
			"another rule stays",
			`{"Rules": {"Mine": {"Assertions": []}, "CheckBootstrapVersion": {}}, "Resources": {"10": 1.0, "b": 2}}`,
			"{\n  \"Rules\": {\n    \"Mine\": {\n      \"Assertions\": []\n    }\n  },\n  \"Resources\": {\n    \"10\": 1,\n    \"b\": 2\n  }\n}",
			"Rules:\n  Mine:\n    Assertions: []\nResources:\n  \"10\": 1\n  b: 2\n",
		},
		{
			"no rule to remove",
			`{"Rules": {"Mine": {}}}`,
			"{\n  \"Rules\": {\n    \"Mine\": {}\n  }\n}",
			"Rules:\n  Mine: {}\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeStacks(t, testStack{name: "S", template: tt.template})
			a, err := cloudassembly.Load(dir, cloudassembly.LoadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			s := a.Stacks()[0]
			data, err := stackData(s)
			if err != nil {
				t.Fatal(err)
			}
			if data.StringifiedJSON != tt.want {
				t.Errorf("JSON =\n%s\nwant\n%s", data.StringifiedJSON, tt.want)
			}
			if data.StringifiedYAML != tt.wantYAML {
				t.Errorf("YAML =\n%s\nwant\n%s", data.StringifiedYAML, tt.wantYAML)
			}
			if rules, _ := data.Template["Rules"].(map[string]any); rules["CheckBootstrapVersion"] != nil {
				t.Error("Template still has the rule")
			}
			if b, _ := os.ReadFile(s.TemplatePath()); string(b) != tt.template {
				t.Error("the template file changed")
			}
		})
	}
}

func TestSynthResultIsASource(t *testing.T) {
	outdir := t.TempDir()
	tk, rec := testToolkit(t)
	a, err := tk.Synth(t.Context(), fixtureSource(t, "two-empty-stacks", outdir), SynthOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		stacks, err := tk.List(t.Context(), a, ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(stacks) != 2 {
			t.Errorf("listed %d stacks from the synthesized assembly, want 2", len(stacks))
		}
	}
	if _, err := lock.Write(outdir); err == nil {
		t.Fatal("listing closed the assembly Synth returned")
	}
	if n := len(rec.WithCode(iohost.ToolkitI1001.ID)); n != 3 {
		t.Errorf("%d syntheses reported, want 3: one for Synth and one for each List", n)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	wantNoLocks(t, outdir)
	if _, err := tk.List(t.Context(), a, ListOptions{}); !isKind(err, cdkerr.KindToolkit) {
		t.Errorf("List of a closed assembly: err = %v, want a toolkit error", err)
	}
}

func TestSynthFailureClosesAssembly(t *testing.T) {
	t.Run("selection", func(t *testing.T) {
		outdir := t.TempDir()
		tk, _ := testToolkit(t)
		_, err := tk.Synth(t.Context(), fixtureSource(t, "two-empty-stacks", outdir), SynthOptions{Stacks: cloudassembly.Selector{Strategy: cloudassembly.StrategyPatternMustMatch, Patterns: []string{"Nope"}}})
		if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Code != "NoStacksMatched" {
			t.Errorf("err = %v, want NoStacksMatched", err)
		}
		wantNoLocks(t, outdir)
	})
	t.Run("context lookup", func(t *testing.T) {
		outdir := t.TempDir()
		builder := func(_ context.Context, p BuilderProps) (string, error) {
			writeTestFile(t, filepath.Join(p.Outdir, "manifest.json"), `{"version": "54.0.0", "artifacts": {}, "missing": [{"key": "some-key", "provider": "plugin", "props": {"account": "1234", "region": "asdf", "pluginName": "nope"}}]}`)
			return p.Outdir, nil
		}
		tk, rec := testToolkit(t)
		_, err := tk.Synth(t.Context(), FromAssemblyBuilder(builder, AssemblyBuilderOptions{Outdir: outdir, DisableDefaultEnvironment: true}), SynthOptions{})
		if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Code != "UnrecognizedPlugin" {
			t.Errorf("err = %v, want UnrecognizedPlugin", err)
		}
		wantNoLocks(t, outdir)
		end, _ := iohost.ToolkitI1000.Data(oneMessage(t, rec, iohost.ToolkitI1000.ID))
		if end.Err == nil {
			t.Error("the synthesis span ended without the error")
		}
	})
}

func TestSelectorWithoutStrategy(t *testing.T) {
	tk, _ := testToolkit(t)
	src := FromAssemblyDirectory(fixtures.CloudAssembly(t, "two-empty-stacks"), AssemblyDirectoryOptions{})
	if _, err := tk.List(t.Context(), src, ListOptions{Stacks: cloudassembly.Selector{Patterns: []string{"Stack1"}}}); !isKind(err, cdkerr.KindToolkit) {
		t.Errorf("patterns without a strategy: err = %v, want a toolkit error", err)
	}
}

// testStack is a stack for writeStacks, as upstream's TestStackArtifact describes one.
type testStack struct {
	name        string
	displayName string
	depends     []string
	template    string // JSON; empty means an empty template
	metadata    string // JSON; empty means none
}

// writeStacks writes a cloud assembly holding stacks, each an artifact whose ID is its stack name, in environment aws://123456789012/bermuda-triangle-1, and returns its directory.
func writeStacks(t *testing.T, stacks ...testStack) string {
	t.Helper()
	dir := t.TempDir()
	var artifacts []string
	for _, s := range stacks {
		template := s.template
		if template == "" {
			template = `{"Resources": {}}`
		}
		writeTestFile(t, filepath.Join(dir, s.name+".template.json"), template)
		props := map[string]any{"templateFile": s.name + ".template.json"}
		art := map[string]any{"type": "aws:cloudformation:stack", "environment": "aws://123456789012/bermuda-triangle-1", "properties": props}
		if s.displayName != "" {
			art["displayName"] = s.displayName
		}
		if s.depends != nil {
			art["dependencies"] = s.depends
		}
		if s.metadata != "" {
			var m any
			if err := json.Unmarshal([]byte(s.metadata), &m); err != nil {
				t.Fatal(err)
			}
			art["metadata"] = m
		}
		b, err := json.Marshal(art, json.Deterministic(true))
		if err != nil {
			t.Fatal(err)
		}
		artifacts = append(artifacts, fmt.Sprintf("%q: %s", s.name, b))
	}
	writeTestFile(t, filepath.Join(dir, "manifest.json"), `{"version": "54.0.0", "artifacts": {`+strings.Join(artifacts, ", ")+`}}`)
	return dir
}

// listIDs returns each stack's ID, with its dependencies' IDs, as "A <- B, C".
func listIDs(stacks []iohost.StackDetails) []string {
	var out []string
	var deps func([]iohost.StackDependency) string
	deps = func(ds []iohost.StackDependency) string {
		var parts []string
		for _, d := range ds {
			p := d.ID
			if len(d.Dependencies) > 0 {
				p += " <- (" + deps(d.Dependencies) + ")"
			}
			parts = append(parts, p)
		}
		return strings.Join(parts, ", ")
	}
	for _, s := range stacks {
		line := s.ID
		if len(s.Dependencies) > 0 {
			line += " <- " + deps(s.Dependencies)
		}
		out = append(out, line)
	}
	return out
}

func TestList(t *testing.T) {
	a := testStack{name: "Test-Stack-A", metadata: `{"/Test-Stack-A": [{"type": "aws:cdk:stack-tags", "data": []}]}`}
	b := testStack{name: "Test-Stack-B"}
	c := testStack{name: "Test-Stack-C"}
	with := func(s testStack, displayName string, depends ...string) testStack {
		s.displayName, s.depends = displayName, depends
		return s
	}
	tests := []struct {
		name   string
		stacks []testStack
		sel    cloudassembly.Selector
		want   []string
	}{
		{"defaults to listing all stacks", []testStack{a, b, c}, cloudassembly.Selector{}, []string{"Test-Stack-A", "Test-Stack-B", "Test-Stack-C"}},
		{"lists only matched stacks", []testStack{a, b, c}, cloudassembly.Selector{Strategy: cloudassembly.StrategyPatternMatch, Patterns: []string{"Test-Stack-A", "Test-Stack-C"}}, []string{"Test-Stack-A", "Test-Stack-C"}},
		{"stacks with dependent stacks", []testStack{a, with(b, "", "Test-Stack-A")}, cloudassembly.Selector{}, []string{"Test-Stack-A", "Test-Stack-B <- Test-Stack-A"}},
		{
			"display names, and the stack name when it differs from the ID",
			[]testStack{a, with(b, "Test-Stack-A/Test-Stack-B", "Test-Stack-A")},
			cloudassembly.Selector{},
			[]string{"Test-Stack-A", "Test-Stack-A/Test-Stack-B <- Test-Stack-A"},
		},
		{
			"nested dependencies",
			[]testStack{a, with(b, "Test-Stack-A/Test-Stack-B", "Test-Stack-A"), with(c, "Test-Stack-A/Test-Stack-B/Test-Stack-C", "Test-Stack-B")},
			cloudassembly.Selector{},
			[]string{"Test-Stack-A", "Test-Stack-A/Test-Stack-B <- Test-Stack-A", "Test-Stack-A/Test-Stack-B/Test-Stack-C <- Test-Stack-A/Test-Stack-B <- (Test-Stack-A)"},
		},
		{
			"several dependencies, in the manifest's order",
			[]testStack{a, b, with(c, "", "Test-Stack-B", "Test-Stack-A")},
			cloudassembly.Selector{},
			[]string{"Test-Stack-A", "Test-Stack-B", "Test-Stack-C <- Test-Stack-B, Test-Stack-A"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tk, rec := testToolkit(t)
			stacks, err := tk.List(t.Context(), FromAssemblyDirectory(writeStacks(t, tt.stacks...), AssemblyDirectoryOptions{}), ListOptions{Stacks: tt.sel})
			if err != nil {
				t.Fatal(err)
			}
			if got := listIDs(stacks); !slices.Equal(got, tt.want) {
				t.Errorf("stacks =\n%q\nwant\n%q", got, tt.want)
			}
			msg := oneMessage(t, rec, iohost.ToolkitI2901.ID)
			data, _ := iohost.ToolkitI2901.Data(msg)
			var ids []string
			for _, s := range stacks {
				ids = append(ids, s.ID)
			}
			if msg.Action != iohost.ActionList || msg.Level != iohost.LevelResult || msg.Text != strings.Join(ids, "\n") {
				t.Errorf("I2901 = %+v", msg)
			}
			if !reflect.DeepEqual(stacks, data.Stacks) {
				t.Error("I2901 payload differs from the result")
			}
		})
	}
}

func TestListDetails(t *testing.T) {
	tk, _ := testToolkit(t)
	dir := writeStacks(t, testStack{name: "Test-Stack-A", metadata: `{"/Test-Stack-A": [{"type": "aws:cdk:stack-tags", "data": []}]}`})
	stacks, err := tk.List(t.Context(), FromAssemblyDirectory(dir, AssemblyDirectoryOptions{}), ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s := stacks[0]
	wantEnv := cloudassembly.Environment{Name: "aws://123456789012/bermuda-triangle-1", Account: "123456789012", Region: "bermuda-triangle-1"}
	if s.Name != "Test-Stack-A" || s.Environment != wantEnv || s.Dependencies == nil || len(s.Dependencies) != 0 {
		t.Errorf("details = %+v", s)
	}
	if entries, ok := s.Metadata.Get("/Test-Stack-A"); !ok || len(entries) != 1 || entries[0].Type != "aws:cdk:stack-tags" {
		t.Errorf("metadata = %v", s.Metadata)
	}
	if b, err := json.Marshal(s.Dependencies); err != nil || string(b) != "[]" {
		t.Errorf("no dependencies encode as %s, want []", b)
	}
}

func TestListFixtures(t *testing.T) {
	tests := []struct {
		fixture string
		want    []string
	}{
		// What the CDK CLI 2.1143.0 lists for these, with cdk ls --long --show-dependencies.
		{"stages", []string{"Dev/Network (Dev-Network)", "Dev/Service (Dev-Service) <- Dev/Network (Dev-Network)", "Prod/Network (Prod-Network)", "Prod/Service (Prod-Service) <- Prod/Network (Prod-Network)"}},
		{"stack-with-stage", []string{"TopLevelStack", "Stage/StackInStage (Stage-StackInStage)"}},
		{"cross-stack-references", []string{"Producer", "Consumer (consumer-with-its-own-name) <- Producer"}},
	}
	for _, tt := range tests {
		t.Run(tt.fixture, func(t *testing.T) {
			tk, _ := testToolkit(t)
			stacks, err := tk.List(t.Context(), FromAssemblyDirectory(fixtures.CloudAssembly(t, tt.fixture), AssemblyDirectoryOptions{}), ListOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if got := listIDs(stacks); !slices.Equal(got, tt.want) {
				t.Errorf("stacks =\n%q\nwant\n%q", got, tt.want)
			}
		})
	}
}

func TestListCircularDependencies(t *testing.T) {
	tk, rec := testToolkit(t)
	dir := writeStacks(t, testStack{name: "Test-Stack-A", depends: []string{"Test-Stack-B"}}, testStack{name: "Test-Stack-B", depends: []string{"Test-Stack-A"}})
	_, err := tk.List(t.Context(), FromAssemblyDirectory(dir, AssemblyDirectoryOptions{}), ListOptions{})
	if !errors.Is(err, cdkerr.ErrAssembly) || !strings.Contains(err.Error(), "could not determine ordering") {
		t.Errorf("err = %v, want an assembly error about ordering", err)
	}
	if len(rec.WithCode(iohost.ToolkitI2901.ID)) != 0 {
		t.Error("I2901 sent despite the cycle")
	}
}

func TestListClosesAssembly(t *testing.T) {
	outdir := t.TempDir()
	tk, _ := testToolkit(t)
	if _, err := tk.List(t.Context(), fixtureSource(t, "two-empty-stacks", outdir), ListOptions{}); err != nil {
		t.Fatal(err)
	}
	wantNoLocks(t, outdir)
}

func TestActionsConcurrent(t *testing.T) {
	tk, _ := testToolkit(t)
	src := fixtureSource(t, "two-empty-stacks", "")
	errs := make(chan error, 4)
	for range cap(errs) {
		go func() {
			_, err := tk.List(t.Context(), src, ListOptions{})
			errs <- err
		}()
	}
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}

// isKind reports whether err is a [cdkerr.Error] of the given Kind.
func isKind(err error, kind cdkerr.Kind) bool {
	e, ok := errors.AsType[*cdkerr.Error](err)
	return ok && e.Kind == kind
}

func TestSynthFailsOnViolations(t *testing.T) {
	for _, fixture := range []string{"stack-with-validation-report", "stack-with-multi-plugin-validation", "stack-with-no-title-validation", "stack-with-nested-validation-report"} {
		t.Run(fixture, func(t *testing.T) {
			outdir := t.TempDir()
			tk, rec := testToolkit(t)
			_, err := tk.Synth(t.Context(), fixtureSource(t, fixture, outdir), SynthOptions{})
			e, ok := errors.AsType[*cdkerr.Error](err)
			if !ok || e.Code != "AssemblyError" || e.SynthesisCode != "AnnotationErrors" {
				t.Fatalf("err = %v, want AnnotationErrors", err)
			}
			wantNoLocks(t, outdir)
			if len(rec.WithCode(iohost.ToolkitE9600.ID)) != 1 || len(rec.WithCode(iohost.ToolkitI1901.ID)) != 0 {
				t.Error("want the validation report and no template")
			}
		})
	}
}

func TestSynthAssemblyFailureAt(t *testing.T) {
	src := func(t *testing.T) Source { return fixtureSource(t, "stack-with-validation-report", "") }
	tk, err := New(Options{Host: &toolkittest.Recorder{}, AssemblyFailureAt: SeverityNone})
	if err != nil {
		t.Fatal(err)
	}
	a, err := tk.Synth(t.Context(), src(t), SynthOptions{})
	if err != nil {
		t.Fatalf("with SeverityNone: %v", err)
	}
	a.Close()

	// A passing report with a warning fails only at SeverityWarning.
	for failAt, wantErr := range map[MinimumSeverity]bool{"": false, SeverityError: false, SeverityWarning: true} {
		tk, _ := New(Options{Host: &toolkittest.Recorder{}, AssemblyFailureAt: failAt})
		a, err := tk.Synth(t.Context(), fixtureSource(t, "stack-with-stage", ""), SynthOptions{Stacks: cloudassembly.Selector{Strategy: cloudassembly.StrategyPatternMatch, Patterns: []string{"TopLevelStack"}}})
		if e, _ := errors.AsType[*cdkerr.Error](err); (err != nil) != wantErr || (wantErr && e.SynthesisCode != "StrictAnnotationWarnings") {
			t.Errorf("AssemblyFailureAt %q: err = %v", failAt, err)
		}
		if a != nil {
			a.Close()
		}
	}

	if _, err := New(Options{AssemblyFailureAt: "warning"}); !isKind(err, cdkerr.KindToolkit) {
		t.Errorf("unknown AssemblyFailureAt: err = %v, want a toolkit error", err)
	}
}

func TestSynthValidateOnSynth(t *testing.T) {
	dir := writeStacks(t,
		testStack{name: "Selected"},
		testStack{name: "Marked", metadata: `{"/Marked": [{"type": "aws:cdk:error", "data": "broken"}]}`},
	)
	manifest := filepath.Join(dir, "manifest.json")
	b, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, manifest, strings.Replace(string(b), `"templateFile":"Marked.template.json"`, `"templateFile":"Marked.template.json","validateOnSynth":true`, 1))
	sel := cloudassembly.Selector{Strategy: cloudassembly.StrategyPatternMatch, Patterns: []string{"Selected"}}
	src := FromAssemblyDirectory(dir, AssemblyDirectoryOptions{})

	tk, _ := testToolkit(t)
	if _, err := tk.Synth(t.Context(), src, SynthOptions{Stacks: sel}); !errors.Is(err, cdkerr.ErrAssembly) {
		t.Errorf("by default: err = %v, want the marked stack's error annotation to fail", err)
	}
	a, err := tk.Synth(t.Context(), src, SynthOptions{Stacks: sel, DisableValidateOnSynth: true})
	if err != nil {
		t.Fatalf("with DisableValidateOnSynth: %v", err)
	}
	a.Close()
}
