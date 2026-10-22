// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cloudassembly

import (
	"encoding/json/jsontext"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// loadReports loads an assembly whose artifacts are feature flag reports with the given IDs and properties, in order; empty properties are left out.
func loadReports(t *testing.T, artifacts ...string) *Assembly {
	t.Helper()
	m := Manifest{Version: SchemaVersion}
	for i := 0; i < len(artifacts); i += 2 {
		var props jsontext.Value
		if artifacts[i+1] != "" {
			props = jsontext.Value(artifacts[i+1])
		}
		m.Artifacts.Set(artifacts[i], ArtifactManifest{Type: ArtifactTypeFeatureFlagReport, Properties: props})
	}
	a, err := Load(writeAssembly(t, m), LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestFeatureFlagReportsOrder(t *testing.T) {
	m := Manifest{Version: SchemaVersion}
	m.Artifacts.Set("b", ArtifactManifest{Type: ArtifactTypeFeatureFlagReport, Properties: []byte(`{"module": "b", "flags": {"z": {}, "1": {}, "a": {}, "0": {}}}`)})
	m.Artifacts.Set("assets", ArtifactManifest{Type: ArtifactTypeAssetManifest, Properties: []byte(`{"file": "assets.json", "module": "not a report", "flags": {}}`)})
	m.Artifacts.Set("7", ArtifactManifest{Type: ArtifactTypeFeatureFlagReport, Properties: []byte(`{"module": "seven", "flags": {}}`)})
	m.Artifacts.Set("a", ArtifactManifest{Type: ArtifactTypeFeatureFlagReport, Properties: []byte(`{"module": "a", "flags": {"x": {}}}`)})
	a, err := Load(writeAssembly(t, m), LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	reports, err := a.FeatureFlagReports()
	if err != nil {
		t.Fatal(err)
	}
	var modules []string
	for _, r := range reports {
		modules = append(modules, r.Module)
	}
	if want := []string{"seven", "b", "a"}; !slices.Equal(modules, want) {
		t.Errorf("FeatureFlagReports() modules = %q, want %q: array indexes first, then manifest order, and only reports", modules, want)
	}
	if got, want := slices.Collect(reports[1].Flags.Keys()), []string{"0", "1", "z", "a"}; !slices.Equal(got, want) {
		t.Errorf("flags of report b = %q, want %q, as JavaScript's Object.entries orders them", got, want)
	}
}

func TestFeatureFlagReportsValues(t *testing.T) {
	a := loadReports(t, "r", `{"module": "m", "flags": {"f": {"recommendedValue": [1, "x"], "userValue": false, "explanation": "why", "unconfiguredBehavesLike": {"v1": 1, "v2": true}}}}`)
	reports, err := a.FeatureFlagReports()
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 1 {
		t.Fatalf("FeatureFlagReports() = %d reports, want 1", len(reports))
	}
	f, ok := reports[0].Flags.Get("f")
	if !ok || string(f.RecommendedValue) != `[1,"x"]` || string(f.UserValue) != "false" || f.Explanation != "why" || f.UnconfiguredBehavesLike == nil || string(f.UnconfiguredBehavesLike.V2) != "true" {
		t.Errorf("flag f = %+v, %v", f, ok)
	}
}

// TestFeatureFlagReportsNested checks that only the assembly's own reports are read: stack-with-stage's nested assembly has one too.
func TestFeatureFlagReportsNested(t *testing.T) {
	a := loadFixture(t, "stack-with-stage")
	if n := len(a.NestedAssemblies()); n != 1 {
		t.Fatalf("stack-with-stage has %d nested assemblies, want 1", n)
	}
	if _, ok := a.NestedAssemblies()[0].Nested.Manifest.Artifacts.Get("aws-cdk-lib/feature-flag-report"); !ok {
		t.Fatal("stack-with-stage's nested assembly has no feature flag report")
	}
	reports, err := a.FeatureFlagReports()
	if err != nil || len(reports) != 1 {
		t.Errorf("FeatureFlagReports() = %d reports, %v; want the top-level one", len(reports), err)
	}
}

func TestFeatureFlagReportsMalformed(t *testing.T) {
	for _, tc := range []struct{ props, want string }{
		{``, "feature flag report r has no flags object"},
		{`null`, "feature flag report r has no flags object"},
		{`{"module": "m"}`, "feature flag report r has no flags object"},
		{`{"module": "m", "flags": null}`, "feature flag report r has no flags object"},
		{`{"module": "m", "flags": {"a": {}, "b": null, "c": null}}`, "feature flag b of feature flag report r is null"},
		{`{"module": "m", "flags": []}`, "decoding the properties of feature flag report r"},
		{`{"module": "m", "flags": {"a": 5}}`, "decoding the properties of feature flag report r"},
	} {
		a := loadReports(t, "ok", `{"module": "m", "flags": {}}`, "r", tc.props)
		_, err := a.FeatureFlagReports()
		var e *cdkerr.Error
		if !errors.As(err, &e) || e.Kind != cdkerr.KindAssembly || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("properties %s: FeatureFlagReports() error = %v, want a %s error containing %q", tc.props, err, cdkerr.KindAssembly, tc.want)
		}
	}
}

func TestFeatureFlagReportsEmptyFlags(t *testing.T) {
	reports, err := loadReports(t, "r", `{"module": "m", "flags": {}}`).FeatureFlagReports()
	if err != nil || len(reports) != 1 || reports[0].Module != "m" || reports[0].Flags.Len() != 0 {
		t.Errorf("FeatureFlagReports() = %+v, %v; want one report with no flags", reports, err)
	}
}
