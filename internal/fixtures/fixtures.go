// Package fixtures gives tests the fixture corpus: cloud assemblies, and the JSON documents upstream's own tests read.
//
// The corpus has two parts, both generated rather than hand-edited:
//
//   - testdata, upstream's test fixtures at the pinned aws/aws-cdk-cli commit, which `./walle upstream fixtures` replaces;
//   - synth, the assemblies our own Go CDK app in apps synthesizes, which `./walle fixtures synth` replaces.
//
// README.md records where each comes from and what is left out.
// Because the files are embedded, tests in any package reach them by name, independent of their own directory.
package fixtures

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path"
	"testing"
)

// corpus is the whole of testdata, copied from upstream, and synth, synthesized by the fixture app in apps.
// The all: prefix keeps files whose names begin with "." or "_", which a bare pattern would silently drop.
//
//go:embed all:testdata all:synth
var corpus embed.FS

// CloudAssembly copies the cloud assembly of the named fixture to a new temporary directory and returns that directory.
//
// A toolkit-lib fixture is named by its directory, such as "two-empty-stacks", and its assembly is that directory's cdk.out.
// A fixture from another upstream package is named by its path, such as "cloud-assembly-api/depends", and is itself the assembly.
// A fixture the fixture app synthesizes is named like a toolkit-lib one, such as "stages"; no name is used by both.
//
// A copy rather than the embedded files, because reading a cloud assembly writes to it: the toolkit takes a lock file inside the directory.
// The directory is removed when the test ends.
func CloudAssembly(t testing.TB, name string) string {
	t.Helper()
	sub, err := assembly(name)
	if err != nil {
		t.Fatalf("fixtures: %v", err)
	}
	dir := t.TempDir()
	if err := os.CopyFS(dir, sub); err != nil {
		t.Fatalf("fixtures: copying cloud assembly %q: %v", name, err)
	}
	return dir
}

// assembly returns the directory of the named fixture's cloud assembly: the first of the candidate directories that holds a manifest.json.
func assembly(name string) (fs.FS, error) {
	for _, dir := range []string{path.Join("testdata", name, "cdk.out"), path.Join("testdata", name), path.Join("synth", name, "cdk.out")} {
		if _, err := fs.Stat(corpus, path.Join(dir, "manifest.json")); err == nil {
			return fs.Sub(corpus, dir)
		}
	}
	return nil, fmt.Errorf("%q is not a cloud assembly fixture", name)
}

// ReadFile returns the contents of a file in the corpus, named by its slash-separated path relative to testdata, such as "nested-stack-templates/nested-template.json".
func ReadFile(t testing.TB, name string) []byte {
	t.Helper()
	b, err := corpus.ReadFile(path.Join("testdata", name))
	if err != nil {
		t.Fatalf("fixtures: %v", err)
	}
	return b
}
