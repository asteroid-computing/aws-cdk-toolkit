// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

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
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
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

// Assemblies returns the names of every well-formed cloud assembly fixture, for tests that check something of each one.
// It leaves out the cloud-assembly-schema fixtures, some of whose manifests are malformed on purpose; name those individually.
func Assemblies() []string {
	return slices.Concat(assemblyNames(toolkitLibAssemblies), assemblyNames(apiAssemblies), assemblyNames(appAssemblies))
}

// AppAssemblies returns the names of the cloud assemblies the fixture app synthesizes.
// Unlike upstream's, they are synthesized by a current aws-cdk-lib, with path metadata.
func AppAssemblies() []string {
	return assemblyNames(appAssemblies)
}

// The patterns of the fixtures' manifests: toolkit-lib's synthesized assemblies, the hand-written ones of cloud-assembly-api and cloud-assembly-schema, and the fixture app's.
// The schema set holds deliberately malformed manifests, such as one with a trailing comma, for testing how loading fails.
const (
	toolkitLibAssemblies = "testdata/*/cdk.out/manifest.json"
	apiAssemblies        = "testdata/cloud-assembly-api/*/manifest.json"
	schemaAssemblies     = "testdata/cloud-assembly-schema/*/manifest.json"
	appAssemblies        = "synth/*/cdk.out/manifest.json"
)

// assemblyNames returns the names of the fixtures whose manifest.json matches pattern, one of the patterns above.
func assemblyNames(pattern string) []string {
	manifests, err := fs.Glob(corpus, pattern)
	if err != nil {
		panic(err) // the patterns are constants
	}
	var names []string
	for _, m := range manifests {
		_, name, _ := strings.Cut(path.Dir(m), "/")
		names = append(names, strings.TrimSuffix(name, "/cdk.out"))
	}
	return names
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

// CompareAssembly checks that dir holds the named fixture's cloud assembly byte for byte: the same files, ignoring lock files, with the same contents.
// It is for tests that synthesize a fixture app's assembly again and expect what `./walle fixtures synth` wrote.
func CompareAssembly(t testing.TB, name, dir string) {
	t.Helper()
	want, err := assembly(name)
	if err != nil {
		t.Fatalf("fixtures: %v", err)
	}
	got := os.DirFS(dir)
	wantFiles, gotFiles := assemblyFiles(t, want), assemblyFiles(t, got)
	t.Logf("%s: comparing %d files", name, len(wantFiles))
	if !slices.Equal(wantFiles, gotFiles) {
		t.Errorf("%s: files = %q, want %q", name, gotFiles, wantFiles)
		return
	}
	for _, f := range wantFiles {
		w, err := fs.ReadFile(want, f)
		if err != nil {
			t.Fatalf("fixtures: %v", err)
		}
		g, err := fs.ReadFile(got, f)
		if err != nil {
			t.Fatalf("fixtures: %v", err)
		}
		if !bytes.Equal(w, g) {
			t.Errorf("%s: %s differs from the committed fixture", name, f)
		}
	}
}

// assemblyFiles returns the paths of the files in fsys, other than lock files, in lexical order.
func assemblyFiles(t testing.TB, fsys fs.FS) []string {
	t.Helper()
	var files []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && path.Ext(p) != ".lock" {
			files = append(files, p)
		}
		return err
	})
	if err != nil {
		t.Fatalf("fixtures: %v", err)
	}
	return files
}

// Templates returns every CloudFormation template file in the corpus, upstream's and the fixture app's, keyed by its slash-separated path in the corpus, such as "synth/stages/cdk.out/assembly-Dev/DevNetwork50E7350E.template.json".
func Templates(t testing.TB) map[string][]byte {
	t.Helper()
	templates := map[string][]byte{}
	err := fs.WalkDir(corpus, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(name, ".template.json") {
			return err
		}
		b, err := corpus.ReadFile(name)
		templates[name] = b
		return err
	})
	if err != nil {
		t.Fatalf("fixtures: %v", err)
	}
	return templates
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

// AssetManifests returns every asset manifest in the corpus, keyed by its slash-separated path relative to the fixtures directory, such as "synth/stages/cdk.out/assembly-Dev/DevNetwork50E7350E.assets.json".
func AssetManifests(t testing.TB) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := fs.WalkDir(corpus, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(name, ".assets.json") {
			return err
		}
		out[name], err = corpus.ReadFile(name)
		return err
	})
	if err != nil {
		t.Fatalf("fixtures: %v", err)
	}
	return out
}
