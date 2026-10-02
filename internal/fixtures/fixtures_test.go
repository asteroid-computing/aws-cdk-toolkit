package fixtures

import (
	"encoding/json/v2"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// assemblies lists the names of the cloud assembly fixtures in the corpus that match pattern, a path pattern that ends in manifest.json.
func assemblies(t *testing.T, pattern string) []string {
	t.Helper()
	manifests, err := fs.Glob(corpus, pattern)
	if err != nil {
		t.Fatal(err)
	}
	if len(manifests) == 0 {
		t.Fatalf("no cloud assembly fixtures match %s; run ./walle upstream fixtures or ./walle fixtures synth", pattern)
	}
	var names []string
	for _, m := range manifests {
		_, name, _ := strings.Cut(path.Dir(m), "/")
		names = append(names, strings.TrimSuffix(name, "/cdk.out"))
	}
	return names
}

// The fixture patterns: toolkit-lib's synthesized assemblies, the hand-written ones of cloud-assembly-api and cloud-assembly-schema, and the fixture app's.
// The schema set holds deliberately malformed manifests, such as one with a trailing comma, for testing how loading fails.
const (
	toolkitLibAssemblies = "testdata/*/cdk.out/manifest.json"
	apiAssemblies        = "testdata/cloud-assembly-api/*/manifest.json"
	schemaAssemblies     = "testdata/cloud-assembly-schema/*/manifest.json"
	appAssemblies        = "synth/*/cdk.out/manifest.json"
)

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
