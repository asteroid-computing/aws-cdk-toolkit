// Package fixtures gives tests the upstream toolkit-lib fixture corpus: synthesized cloud assemblies and the JSON documents toolkit-lib's own tests read.
//
// The corpus lives in testdata and is generated, not hand-edited: `./walle upstream fixtures` replaces it with the fixtures at the pinned aws/aws-cdk-cli commit.
// README.md records where it comes from and what is left out.
// Because the files are embedded, tests in any package reach them by name, independent of their own directory.
package fixtures

import (
	"embed"
	"io/fs"
	"os"
	"path"
	"testing"
)

// corpus is the whole of testdata.
// The all: prefix keeps files whose names begin with "." or "_", which a bare pattern would silently drop.
//
//go:embed all:testdata
var corpus embed.FS

// CloudAssembly copies the cloud assembly of the named fixture (testdata/<name>/cdk.out) to a new temporary directory and returns that directory.
//
// A copy rather than the embedded files, because reading a cloud assembly writes to it: the toolkit takes a lock file inside the directory.
// The directory is removed when the test ends.
func CloudAssembly(t testing.TB, name string) string {
	t.Helper()
	sub, err := fs.Sub(corpus, path.Join("testdata", name, "cdk.out"))
	if err != nil {
		t.Fatalf("fixtures: cloud assembly %q: %v", name, err)
	}
	if _, err := fs.Stat(sub, "manifest.json"); err != nil {
		t.Fatalf("fixtures: %q is not a cloud assembly fixture: %v", name, err)
	}
	dir := t.TempDir()
	if err := os.CopyFS(dir, sub); err != nil {
		t.Fatalf("fixtures: copying cloud assembly %q: %v", name, err)
	}
	return dir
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
