// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/jsonjs"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// manifestBuilder returns a builder that synthesizes a cloud assembly whose manifest has the given artifacts, a JSON object, as upstream's tests mock one.
func manifestBuilder(artifacts string) AssemblyBuilder {
	return func(_ context.Context, p BuilderProps) (string, error) {
		return p.Outdir, os.WriteFile(filepath.Join(p.Outdir, "manifest.json"), []byte(`{"version": "54.0.0", "artifacts": `+artifacts+`}`), 0o644)
	}
}

// flagsOf runs Flags on an assembly whose manifest has the given artifacts.
func flagsOf(t *testing.T, artifacts string) ([]FeatureFlag, error) {
	t.Helper()
	tk, _ := testToolkit(t)
	return tk.Flags(t.Context(), FromAssemblyBuilder(manifestBuilder(artifacts), AssemblyBuilderOptions{DisableDefaultEnvironment: true}))
}

// wantJSON reports whether got is the JSON value want, compared as values, or absent when want is empty.
func wantJSON(t *testing.T, got jsontext.Value, want string) bool {
	t.Helper()
	if want == "" || got == nil {
		return want == "" && got == nil
	}
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("decoding %s: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(g, w)
}

// The tests from upstream's toolkit-flags.test.ts, but the first: Flags needs no unstable feature enabled (M.6-D3).

func TestFlagsStructure(t *testing.T) {
	tk, _ := testToolkit(t)
	flags, err := tk.Flags(t.Context(), fixtureSource(t, "two-empty-stacks", ""))
	if err != nil {
		t.Fatal(err)
	}
	if len(flags) != 96 {
		t.Errorf("Flags() = %d flags, want the 96 of two-empty-stacks' report", len(flags))
	}
	for _, f := range flags {
		if f.Module != "aws-cdk-lib" || f.Name == "" || f.RecommendedValue == nil || f.Explanation == "" {
			t.Errorf("flag %+v, want a module, a name, a recommended value and an explanation", f)
		}
	}
}

func TestFlagsOneFlag(t *testing.T) {
	flags, err := flagsOf(t, `{"aws-cdk-lib/feature-flag-report": {"type": "cdk:feature-flag-report", "properties": {"module": "aws-cdk-lib", "flags": {
		"@aws-cdk/core:enableStackNameDuplicates": {"recommendedValue": true, "explanation": "Allow multiple stacks with the same name"}
	}}}}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []FeatureFlag{{Module: "aws-cdk-lib", Name: "@aws-cdk/core:enableStackNameDuplicates", RecommendedValue: jsontext.Value("true"), Explanation: "Allow multiple stacks with the same name"}}
	if !reflect.DeepEqual(flags, want) {
		t.Errorf("Flags() = %+v, want %+v", flags, want)
	}
}

func TestFlagsSeveralModules(t *testing.T) {
	flags, err := flagsOf(t, `{
		"module1-flags": {"type": "cdk:feature-flag-report", "properties": {"module": "module1", "flags": {"flag1": {"userValue": true, "recommendedValue": false, "explanation": "Module 1 flag"}}}},
		"module2-flags": {"type": "cdk:feature-flag-report", "properties": {"module": "module2", "flags": {"flag2": {"userValue": "value", "recommendedValue": "recommended", "explanation": "Module 2 flag"}}}}
	}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []FeatureFlag{
		{Module: "module1", Name: "flag1", RecommendedValue: jsontext.Value("false"), UserValue: jsontext.Value("true"), Explanation: "Module 1 flag"},
		{Module: "module2", Name: "flag2", RecommendedValue: jsontext.Value(`"recommended"`), UserValue: jsontext.Value(`"value"`), Explanation: "Module 2 flag"},
	}
	if !reflect.DeepEqual(flags, want) {
		t.Errorf("Flags() = %+v, want %+v", flags, want)
	}
}

func TestFlagsDataTypes(t *testing.T) {
	flags, err := flagsOf(t, `{"feature-flag-report": {"type": "cdk:feature-flag-report", "properties": {"module": "testModule", "flags": {
		"stringFlag": {"userValue": "string-value", "recommendedValue": "recommended-string", "explanation": "String flag"},
		"numberFlag": {"userValue": 123, "recommendedValue": 456, "explanation": "Number flag"},
		"booleanFlag": {"userValue": true, "recommendedValue": false, "explanation": "Boolean flag"},
		"arrayFlag": {"userValue": ["a", "b"], "recommendedValue": ["x", "y"], "explanation": "Array flag"},
		"objectFlag": {"userValue": {"key": "value"}, "recommendedValue": {"key": "recommended"}, "explanation": "Object flag"}
	}}}}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ name, user, recommended string }{
		{"stringFlag", `"string-value"`, `"recommended-string"`},
		{"numberFlag", `123`, `456`},
		{"booleanFlag", `true`, `false`},
		{"arrayFlag", `["a", "b"]`, `["x", "y"]`},
		{"objectFlag", `{"key": "value"}`, `{"key": "recommended"}`},
	}
	if len(flags) != len(want) {
		t.Fatalf("Flags() = %d flags, want %d", len(flags), len(want))
	}
	for i, w := range want {
		f := flags[i]
		if f.Name != w.name || !wantJSON(t, f.UserValue, w.user) || !wantJSON(t, f.RecommendedValue, w.recommended) {
			t.Errorf("flag %d = %s, user %s, recommended %s; want %s, user %s, recommended %s", i, f.Name, f.UserValue, f.RecommendedValue, w.name, w.user, w.recommended)
		}
	}
}

// TestFlagsManifestOrder checks that the flags come in the manifest's order, which is not sorted, as upstream returns them (M.6-D2).
func TestFlagsManifestOrder(t *testing.T) {
	tk, _ := testToolkit(t)
	flags, err := tk.Flags(t.Context(), fixtureSource(t, "two-empty-stacks", ""))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range flags {
		got = append(got, f.Name)
	}

	want := reportFlagNames(t, "two-empty-stacks")
	if !slices.Equal(got, want) {
		t.Errorf("Flags() names = %q,\nwant the manifest's order %q", got, want)
	}
	if slices.IsSorted(want) {
		t.Error("two-empty-stacks' flags are sorted, so the test shows nothing about order")
	}
}

// reportFlagNames returns the names of the flags in the named fixture's top-level aws-cdk-lib report, in the order JavaScript reads them from its manifest.
func reportFlagNames(t *testing.T, fixture string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(fixtures.CloudAssembly(t, fixture), "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	o, err := jsonjs.ParseObject(b)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"artifacts", "aws-cdk-lib/feature-flag-report", "properties", "flags"} {
		v, ok := o.Get(name)
		if !ok {
			t.Fatalf("no member %s", name)
		}
		var err error
		if o, err = jsonjs.ParseObject(v); err != nil {
			t.Fatal(err)
		}
	}
	return o.Keys()
}

// TestFlagsReportOrder checks that reports come in the order toolkit-lib sees the artifacts: a report whose ID is an array index first.
func TestFlagsReportOrder(t *testing.T) {
	flags, err := flagsOf(t, `{
		"b": {"type": "cdk:feature-flag-report", "properties": {"module": "b", "flags": {"b1": {}, "b2": {}}}},
		"3": {"type": "cdk:feature-flag-report", "properties": {"module": "three", "flags": {"t1": {}}}},
		"a": {"type": "cdk:feature-flag-report", "properties": {"module": "a", "flags": {"a1": {}}}}
	}`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range flags {
		got = append(got, f.Module+" "+f.Name)
	}
	if want := []string{"three t1", "b b1", "b b2", "a a1"}; !slices.Equal(got, want) {
		t.Errorf("Flags() = %q, want %q", got, want)
	}
}

// TestFlagsUnconfiguredBehavesLike checks upstream's rule: a report with unconfiguredBehavesLike on any flag gives it to every flag, its v2 or false; a report without it gives it to none.
func TestFlagsUnconfiguredBehavesLike(t *testing.T) {
	flags, err := flagsOf(t, `{
		"with": {"type": "cdk:feature-flag-report", "properties": {"module": "with", "flags": {
			"missing": {},
			"true": {"unconfiguredBehavesLike": {"v2": true}},
			"string": {"unconfiguredBehavesLike": {"v1": true, "v2": "strong"}},
			"v1Only": {"unconfiguredBehavesLike": {"v1": true}},
			"nullV2": {"unconfiguredBehavesLike": {"v2": null}},
			"null": {"unconfiguredBehavesLike": null}
		}}},
		"without": {"type": "cdk:feature-flag-report", "properties": {"module": "without", "flags": {"a": {"recommendedValue": true}, "b": {}}}},
		"nulls": {"type": "cdk:feature-flag-report", "properties": {"module": "nulls", "flags": {"a": {"unconfiguredBehavesLike": null}}}}
	}`)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"with missing": "false",
		"with true":    "true",
		"with string":  `"strong"`,
		"with v1Only":  "false",
		"with nullV2":  "false",
		"with null":    "false",
		"without a":    "",
		"without b":    "",
		"nulls a":      "",
	}
	if len(flags) != len(want) {
		t.Errorf("Flags() = %d flags, want %d", len(flags), len(want))
	}
	for _, f := range flags {
		key := f.Module + " " + f.Name
		if w, ok := want[key]; !ok || string(f.UnconfiguredBehavesLike) != w {
			t.Errorf("%s: UnconfiguredBehavesLike = %s, want %q", key, f.UnconfiguredBehavesLike, w)
		}
	}
}

// TestFlagsNullsAndMissing checks how upstream treats null and missing values: a null user value is none, a missing explanation is empty, and a null recommended value stays null.
func TestFlagsNullsAndMissing(t *testing.T) {
	flags, err := flagsOf(t, `{"r": {"type": "cdk:feature-flag-report", "properties": {"module": "m", "flags": {
		"nulls": {"recommendedValue": null, "userValue": null, "unconfiguredBehavesLike": {"v2": null}},
		"missing": {}
	}}}}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []FeatureFlag{
		{Module: "m", Name: "nulls", RecommendedValue: jsontext.Value("null"), UnconfiguredBehavesLike: jsontext.Value("false")},
		{Module: "m", Name: "missing", UnconfiguredBehavesLike: jsontext.Value("false")},
	}
	if !reflect.DeepEqual(flags, want) {
		t.Errorf("Flags() = %+v, want %+v", flags, want)
	}
}

// TestFlagsConfigured checks the user values of the feature-flags fixture, whose app configures two flags.
func TestFlagsConfigured(t *testing.T) {
	tk, _ := testToolkit(t)
	flags, err := tk.Flags(t.Context(), fixtureSource(t, "feature-flags", ""))
	if err != nil {
		t.Fatal(err)
	}
	configured := map[string]FeatureFlag{}
	for _, f := range flags {
		if f.UserValue != nil {
			configured[f.Name] = f
		}
	}
	want := map[string]FeatureFlag{
		"@aws-cdk/aws-iam:minimizePolicies":                      {UserValue: jsontext.Value("true"), RecommendedValue: jsontext.Value("true"), UnconfiguredBehavesLike: jsontext.Value("false")},
		"@aws-cdk/aws-apigateway:usagePlanKeyOrderInsensitiveId": {UserValue: jsontext.Value("false"), RecommendedValue: jsontext.Value("true"), UnconfiguredBehavesLike: jsontext.Value("true")},
	}
	if len(configured) != len(want) {
		t.Errorf("Flags() = %d configured flags, want %d", len(configured), len(want))
	}
	for name, w := range want {
		f := configured[name]
		if f.Module != "aws-cdk-lib" || string(f.UserValue) != string(w.UserValue) || string(f.RecommendedValue) != string(w.RecommendedValue) || string(f.UnconfiguredBehavesLike) != string(w.UnconfiguredBehavesLike) {
			t.Errorf("%s = %+v, want user %s, recommended %s, unconfigured %s", name, f, w.UserValue, w.RecommendedValue, w.UnconfiguredBehavesLike)
		}
	}
}

// TestFlagsNestedAssembly checks that a nested assembly's report is not read: stack-with-stage's Stage has one too.
func TestFlagsNestedAssembly(t *testing.T) {
	tk, _ := testToolkit(t)
	flags, err := tk.Flags(t.Context(), fixtureSource(t, "stack-with-stage", ""))
	if err != nil {
		t.Fatal(err)
	}
	if want := len(reportFlagNames(t, "stack-with-stage")); len(flags) != want {
		t.Errorf("Flags() = %d flags, want the top-level report's %d", len(flags), want)
	}
}

// TestFlagsMessagesAndLock checks that Flags sends nothing of its own, with no synthesis span, and releases the assembly's lock.
func TestFlagsMessagesAndLock(t *testing.T) {
	dir := fixtures.CloudAssembly(t, "two-empty-stacks")
	tk, rec := testToolkit(t)
	if _, err := tk.Flags(t.Context(), FromAssemblyDirectory(dir, AssemblyDirectoryOptions{})); err != nil {
		t.Fatal(err)
	}
	var codes []string
	for _, m := range rec.Messages() {
		codes = append(codes, m.Code)
		if m.Action != iohost.ActionFlags {
			t.Errorf("message %s has action %q, want %q", m.Code, m.Action, iohost.ActionFlags)
		}
	}
	if want := []string{iohost.AssemblyI0150.ID}; !slices.Equal(codes, want) {
		t.Errorf("Flags() sent %q, want only the source's %q", codes, want)
	}
	wantNoLocks(t, dir)
}

func TestFlagsClosesAssemblyOnFailure(t *testing.T) {
	outdir := t.TempDir()
	tk, _ := testToolkit(t)
	src := FromAssemblyBuilder(manifestBuilder(`{"r": {"type": "cdk:feature-flag-report", "properties": {"module": "m"}}}`), AssemblyBuilderOptions{Outdir: outdir, DisableDefaultEnvironment: true})
	if _, err := tk.Flags(t.Context(), src); err == nil {
		t.Fatal("Flags() succeeded on a report without flags")
	}
	wantNoLocks(t, outdir)
}

// TestFlagsMalformedReports checks M.6-D6: a report without flags, with null flags, or with a null flag fails, as upstream's throws.
func TestFlagsMalformedReports(t *testing.T) {
	for _, props := range []string{
		`{"module": "m"}`,
		`{"module": "m", "flags": null}`,
		`{"module": "m", "flags": {"a": null}}`,
	} {
		_, err := flagsOf(t, `{"r": {"type": "cdk:feature-flag-report", "properties": `+props+`}}`)
		if !isKind(err, cdkerr.KindAssembly) || !strings.Contains(err.Error(), "feature flag report r") {
			t.Errorf("properties %s: Flags() error = %v, want a %s error naming the report", props, err, cdkerr.KindAssembly)
		}
	}
	flags, err := flagsOf(t, `{"r": {"type": "cdk:feature-flag-report", "properties": {"module": "m", "flags": {}}}}`)
	if err != nil || flags == nil || len(flags) != 0 {
		t.Errorf("empty flags: Flags() = %#v, %v; want no flags", flags, err)
	}
}

func TestFlagsNoReports(t *testing.T) {
	tk, _ := testToolkit(t)
	flags, err := tk.Flags(t.Context(), fixtureSource(t, "stack-with-validation-report", ""))
	if err != nil || flags == nil || len(flags) != 0 {
		t.Errorf("Flags() = %#v, %v; want an empty slice, as upstream returns []", flags, err)
	}
}

func TestFlagsSourceError(t *testing.T) {
	tk, _ := testToolkit(t)
	boom := errors.New("boom")
	builder := func(context.Context, BuilderProps) (string, error) { return "", boom }
	_, err := tk.Flags(t.Context(), FromAssemblyBuilder(builder, AssemblyBuilderOptions{DisableDefaultEnvironment: true}))
	if !errors.Is(err, boom) {
		t.Errorf("Flags() error = %v, want the builder's", err)
	}
}
