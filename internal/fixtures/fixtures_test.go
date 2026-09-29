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

// assemblies lists the names of the cloud assembly fixtures in the corpus that match pattern, a path pattern relative to testdata that ends in manifest.json.
func assemblies(t *testing.T, pattern string) []string {
	t.Helper()
	manifests, err := fs.Glob(corpus, path.Join("testdata", pattern))
	if err != nil {
		t.Fatal(err)
	}
	if len(manifests) == 0 {
		t.Fatalf("no cloud assembly fixtures match testdata/%s; run ./walle upstream fixtures", pattern)
	}
	var names []string
	for _, m := range manifests {
		name := strings.TrimPrefix(path.Dir(m), "testdata/")
		names = append(names, strings.TrimSuffix(name, "/cdk.out"))
	}
	return names
}

// The fixture patterns: toolkit-lib's synthesized assemblies, and the hand-written ones of cloud-assembly-api and cloud-assembly-schema.
// The last holds deliberately malformed manifests, such as one with a trailing comma, for testing how loading fails.
const (
	toolkitLibAssemblies = "*/cdk.out/manifest.json"
	apiAssemblies        = "cloud-assembly-api/*/manifest.json"
	schemaAssemblies     = "cloud-assembly-schema/*/manifest.json"
)

// TestManifests decodes every fixture's manifest with encoding/json/v2, which is stricter than v1: it rejects duplicate object names and invalid UTF-8.
// A manifest that fails here is a corpus problem worth knowing about before any cloud assembly reader is written against it.
// The schema fixtures are left out, because some are malformed on purpose.
func TestManifests(t *testing.T) {
	for _, name := range slices.Concat(assemblies(t, toolkitLibAssemblies), assemblies(t, apiAssemblies)) {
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
	for _, name := range slices.Concat(assemblies(t, toolkitLibAssemblies), assemblies(t, apiAssemblies), assemblies(t, schemaAssemblies)) {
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
