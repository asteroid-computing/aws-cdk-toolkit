// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

// Package upstream pins the aws/aws-cdk-cli commit the Go port is translated from, and copies that commit's test fixtures into this repository.
//
// The pin is the single source of truth for "which upstream are we tracking": docs/getting-started/upstream-baseline.md records the same commit for readers, and NOTICE for the attribution, and a change to one must change all three.
// Moving the pin is a deliberate act — bump [Commit], [ToolkitLibVersion] and [CLIVersion], run `./walle upstream fixtures`, and review the fixture diff in the same pull request.
package upstream

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	// Repository is the GitHub repository the port tracks.
	Repository = "aws/aws-cdk-cli"

	// Commit is the full SHA of the pinned upstream commit.
	// A full SHA, not a tag or branch, so the pinned tree can never move underneath us.
	Commit = "dbd9517f4eb60270ec29599bc62c9a41f9c01928"

	// ToolkitLibVersion is the @aws-cdk/toolkit-lib version at [Commit].
	// `./walle compare differential` runs this release as its reference, and `./walle upstream differential` pins it (L.4-D1).
	ToolkitLibVersion = "1.48.1"

	// CLIVersion is the newest aws-cdk CLI release at or before [Commit].
	// Upstream doesn't release the CLI with every toolkit-lib release, so its tag may name an earlier commit than the pin.
	// `./walle compare` runs this CLI as the reference; mise.toml pins the same version.
	CLIVersion = "2.1151.0"
)

// fixturesDir is where toolkit-lib keeps its test fixtures, relative to the upstream repository root.
const fixturesDir = "packages/@aws-cdk/toolkit-lib/test/_fixtures"

// jsonSets are the fixture directories that hold bare JSON documents rather than cloud assemblies; they are copied whole.
var jsonSets = []string{"cloud-assembly-trees", "nested-stack-templates"}

// The names [fixturePath] gives the toolkit-lib sources; each of the [packageSets] is named by its dst.
const (
	assemblySource = "toolkit-lib assemblies"
	jsonSetSource  = "toolkit-lib JSON sets"
)

// packageSets are other packages' test fixture directories, each copied whole into the corpus under the package's name.
// They hold small hand-written cloud assemblies, broken ones included, that upstream's assembly loading and schema tests read.
var packageSets = []struct{ src, dst string }{
	{"packages/@aws-cdk/cloud-assembly-api/test/fixtures", "cloud-assembly-api"},
	{"packages/@aws-cdk/cloud-assembly-schema/test/fixtures", "cloud-assembly-schema"},
}

// Baseline returns the Markdown line, naming [Commit] and [ToolkitLibVersion], that the release workflow appends to each GitHub release's notes (L.5-D1).
func Baseline() string {
	return fmt.Sprintf("Translated from [%s@%s](https://github.com/%s/tree/%s), `@aws-cdk/toolkit-lib` %s.", Repository, Commit[:7], Repository, Commit, ToolkitLibVersion)
}

// TarballURL returns the URL of the gzipped source tarball of [Repository] at [Commit].
func TarballURL() string {
	return "https://codeload.github.com/" + Repository + "/tar.gz/" + Commit
}

// Download fetches the source tarball at [Commit].
// The caller must close the returned body.
func Download(ctx context.Context, client *http.Client) (io.ReadCloser, error) {
	return DownloadURL(ctx, client, TarballURL())
}

// DownloadURL fetches a source tarball of [Repository] from url, such as a release's tarball_url, which redirects to the same kind of tarball [TarballURL] names.
// The caller must close the returned body.
func DownloadURL(ctx context.Context, client *http.Client, url string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return resp.Body, nil
}

// InCorpus reports whether a file of the upstream repository, named by its slash-separated path from the repository root, is one `./walle upstream fixtures` copies into the fixture corpus.
func InCorpus(name string) bool {
	_, _, ok := fixturePath(name)
	return ok
}

// fixturePath maps a path inside the upstream repository to its place in the fixture corpus, and names the source it came from; ok reports whether the path belongs to the corpus at all.
//
// The corpus is every synthesized toolkit-lib cloud assembly (`_fixtures/<name>/cdk.out/...`), every file of the [jsonSets], and every file of the [packageSets].
// It deliberately leaves out the TypeScript and JavaScript CDK apps beside the assemblies: the ones that matter are translated into the Go fixture app instead (internal/fixtures/apps).
// Selecting by shape rather than by name means fixtures upstream adds are picked up by the next refresh without a code change.
func fixturePath(name string) (rel, source string, ok bool) {
	for _, set := range packageSets {
		if r, ok := strings.CutPrefix(name, set.src+"/"); ok {
			return set.dst + "/" + r, set.dst, true
		}
	}
	rel, ok = strings.CutPrefix(name, fixturesDir+"/")
	if !ok {
		return "", "", false
	}
	parts := strings.Split(rel, "/")
	if len(parts) >= 3 && parts[1] == "cdk.out" {
		return rel, assemblySource, true
	}
	for _, set := range jsonSets {
		if len(parts) >= 2 && parts[0] == set {
			return rel, jsonSetSource, true
		}
	}
	return "", "", false
}

// Extract reads a gzipped source tarball of the upstream repository from r and writes the fixture corpus into dst, returning the number of files written.
//
// GitHub tarballs wrap the tree in one top-level directory (`aws-cdk-cli-<sha>/`), which is stripped.
// Only regular files are written; any other entry inside the corpus, such as a symlink, is an error rather than something silently dropped.
// Writing through an [os.Root] means no entry name, however crafted, can escape dst.
func Extract(r io.Reader, dst *os.Root) (int, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return 0, err
	}
	defer gz.Close()

	counts := map[string]int{}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, err
		}
		_, name, ok := strings.Cut(hdr.Name, "/")
		if !ok {
			continue
		}
		rel, source, ok := fixturePath(name)
		if !ok {
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg:
		default:
			return 0, fmt.Errorf("%s: unsupported tar entry type %q", name, hdr.Typeflag)
		}
		out := filepath.FromSlash(rel)
		if !filepath.IsLocal(out) {
			return 0, fmt.Errorf("%s: not a local path", name)
		}
		if err := writeFile(dst, out, tr); err != nil {
			return 0, err
		}
		counts[source]++
	}
	// A source that contributes nothing means upstream moved its fixtures; fail rather than silently drop them from the corpus.
	sources := []string{assemblySource, jsonSetSource}
	for _, set := range packageSets {
		sources = append(sources, set.dst)
	}
	total := 0
	for _, source := range sources {
		if counts[source] == 0 {
			return 0, fmt.Errorf("tarball has no fixtures for %s (found %v)", source, counts)
		}
		total += counts[source]
	}
	return total, nil
}

// ReadFile reads a gzipped source tarball of the upstream repository from r and returns the contents of one file, named by its slash-separated path from the repository root.
func ReadFile(r io.Reader, name string) ([]byte, error) {
	files, err := ReadFiles(r, name)
	if err != nil {
		return nil, err
	}
	return files[name], nil
}

// ReadFiles reads a gzipped source tarball of the upstream repository from r and returns the contents of the named files, keyed by name, reading the tarball once.
// Names are slash-separated paths from the repository root, and it is an error if any is missing.
// It reads any gzipped tarball whose files are under one top-level directory, as an npm package's are, under package/.
func ReadFiles(r io.Reader, names ...string) (map[string][]byte, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	defer gz.Close()

	files := make(map[string][]byte, len(names))
	tr := tar.NewReader(gz)
	for len(files) < len(names) {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		_, rel, ok := strings.Cut(hdr.Name, "/")
		if !ok || hdr.Typeflag != tar.TypeReg || !slices.Contains(names, rel) {
			continue
		}
		if files[rel], err = io.ReadAll(tr); err != nil {
			return nil, err
		}
	}
	for _, name := range names {
		if _, ok := files[name]; !ok {
			return nil, fmt.Errorf("tarball has no file %s", name)
		}
	}
	return files, nil
}

func writeFile(dst *os.Root, name string, r io.Reader) error {
	if err := dst.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	f, err := dst.Create(name)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return fmt.Errorf("%s: %w", name, err)
	}
	return f.Close()
}
