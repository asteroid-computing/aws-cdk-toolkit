package fixtures

import (
	"encoding/json/v2"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

// assemblies lists the cloud assembly fixtures in the corpus.
func assemblies(t *testing.T) []string {
	t.Helper()
	manifests, err := fs.Glob(corpus, "testdata/*/cdk.out/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(manifests) == 0 {
		t.Fatal("no cloud assembly fixtures in testdata; run ./walle upstream fixtures")
	}
	var names []string
	for _, m := range manifests {
		names = append(names, strings.Split(m, "/")[1])
	}
	return names
}

// TestManifests decodes every fixture's manifest with encoding/json/v2, which is stricter than v1: it rejects duplicate object names and invalid UTF-8.
// A manifest that fails here is a corpus problem worth knowing about before any cloud assembly reader is written against it.
func TestManifests(t *testing.T) {
	for _, name := range assemblies(t) {
		t.Run(name, func(t *testing.T) {
			var m struct {
				Version string `json:"version"`
			}
			if err := json.Unmarshal(ReadFile(t, path.Join(name, "cdk.out", "manifest.json")), &m); err != nil {
				t.Fatalf("manifest.json: %v", err)
			}
			if m.Version == "" {
				t.Error("manifest.json has no version")
			}
		})
	}
}

func TestCloudAssembly(t *testing.T) {
	for _, name := range assemblies(t) {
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
