// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package fixtures

import (
	"encoding/json/v2"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// assemblies lists the fixtures that match pattern, failing the test if there are none.
func assemblies(t *testing.T, pattern string) []string {
	t.Helper()
	names := assemblyNames(pattern)
	if len(names) == 0 {
		t.Fatalf("no cloud assembly fixtures match %s; run ./walle upstream fixtures or ./walle fixtures synth", pattern)
	}
	return names
}

// TestManifests decodes every fixture's manifest with encoding/json/v2, which is stricter than v1: it rejects duplicate object names and invalid UTF-8.
// A manifest that fails here is a corpus problem worth knowing about before any cloud assembly reader is written against it.
// The schema fixtures are left out, because some are malformed on purpose.
func TestManifests(t *testing.T) {
	for _, name := range slices.Concat(assemblies(t, toolkitLibAssemblies), assemblies(t, apiAssemblies), assemblies(t, appAssemblies)) {
		t.Run(name, func(t *testing.T) {
			var m struct {
				Version string `json:"version"`
			}
			sub, err := assembly(name)
			if err != nil {
				t.Fatal(err)
			}
			b, err := fs.ReadFile(sub, "manifest.json")
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatalf("manifest.json: %v", err)
			}
			if m.Version == "" {
				t.Error("manifest.json has no version")
			}
		})
	}
}

func TestCloudAssembly(t *testing.T) {
	for _, name := range slices.Concat(assemblies(t, toolkitLibAssemblies), assemblies(t, apiAssemblies), assemblies(t, schemaAssemblies), assemblies(t, appAssemblies)) {
		t.Run(name, func(t *testing.T) {
			dir := CloudAssembly(t, name)
			if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err != nil {
				t.Fatal(err)
			}
			// The copy must be writable, since reading an assembly takes a lock file inside it.
			if err := os.WriteFile(filepath.Join(dir, "read.lock"), nil, 0o644); err != nil {
				t.Errorf("assembly copy is not writable: %v", err)
			}
		})
	}
}

// TestNamesUnique checks that no fixture app assembly shares its name with a directory of the upstream corpus, which would make [CloudAssembly] ambiguous.
func TestNamesUnique(t *testing.T) {
	upstream, err := fs.ReadDir(corpus, "testdata")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range assemblies(t, appAssemblies) {
		if slices.ContainsFunc(upstream, func(e fs.DirEntry) bool { return e.Name() == name }) {
			t.Errorf("fixture app assembly %q has the same name as testdata/%s; rename it in internal/fixtures/apps", name, name)
		}
	}
}

// A copy of a fixture, with a lock file in it, matches the fixture.
func TestCompareAssembly(t *testing.T) {
	dir := CloudAssembly(t, "stages")
	if err := os.WriteFile(filepath.Join(dir, "read.1.1.lock"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	CompareAssembly(t, "stages", dir)
}
