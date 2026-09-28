// Package upstream pins the aws/aws-cdk-cli commit the Go port is translated from, and copies that commit's test fixtures into this repository.
//
// The pin is the single source of truth for "which upstream are we tracking": docs/getting-started/upstream-baseline.md records the same commit for readers, and a change to either must change both.
// Moving the pin is a deliberate act — bump [Commit] and [ToolkitLibVersion], run `./walle upstream fixtures`, and review the fixture diff in the same pull request.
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
	"strings"
)

const (
	// Repository is the GitHub repository the port tracks.
	Repository = "aws/aws-cdk-cli"

	// Commit is the full SHA of the pinned upstream commit.
	// A full SHA, not a tag or branch, so the pinned tree can never move underneath us.
	Commit = "00fb6f633ebd6f4693afd4bc2e1519d6b53e0091"

	// ToolkitLibVersion is the @aws-cdk/toolkit-lib version at [Commit], recorded for readers; nothing resolves it.
	ToolkitLibVersion = "1.42.0"
)

// fixturesDir is where toolkit-lib keeps its test fixtures, relative to the upstream repository root.
const fixturesDir = "packages/@aws-cdk/toolkit-lib/test/_fixtures"

// jsonSets are the fixture directories that hold bare JSON documents rather than cloud assemblies; they are copied whole.
var jsonSets = []string{"cloud-assembly-trees", "nested-stack-templates"}

// TarballURL returns the URL of the gzipped source tarball of [Repository] at [Commit].
func TarballURL() string {
	return "https://codeload.github.com/" + Repository + "/tar.gz/" + Commit
}

// Download fetches the source tarball at [Commit].
// The caller must close the returned body.
func Download(ctx context.Context, client *http.Client) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, TarballURL(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("GET %s: %s", TarballURL(), resp.Status)
	}
	return resp.Body, nil
}

// fixturePath maps a path inside the upstream repository to its place in the fixture corpus, reporting whether the path belongs to the corpus at all.
//
// The corpus is every synthesized cloud assembly (`_fixtures/<name>/cdk.out/...`) and every file of the [jsonSets].
// It deliberately leaves out the TypeScript and JavaScript CDK apps beside the assemblies: synthesizing those needs Node, which the port does not depend on yet.
// Selecting by shape rather than by name means fixtures upstream adds are picked up by the next refresh without a code change.
func fixturePath(name string) (string, bool) {
	rel, ok := strings.CutPrefix(name, fixturesDir+"/")
	if !ok {
		return "", false
	}
	parts := strings.Split(rel, "/")
	if len(parts) >= 3 && parts[1] == "cdk.out" {
		return rel, true
	}
	for _, set := range jsonSets {
		if len(parts) >= 2 && parts[0] == set {
			return rel, true
		}
	}
	return "", false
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

	var assemblies, sets int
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
		rel, ok := fixturePath(name)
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
		if strings.Contains(rel, "/cdk.out/") {
			assemblies++
		} else {
			sets++
		}
	}
	// A refresh that finds nothing means upstream moved its fixtures; fail rather than empty the corpus.
	if assemblies == 0 || sets == 0 {
		return 0, fmt.Errorf("tarball has no fixtures under %s (found %d assembly files, %d JSON-set files)", fixturesDir, assemblies, sets)
	}
	return assemblies + sets, nil
}

// ReadFile reads a gzipped source tarball of the upstream repository from r and returns the contents of one file, named by its slash-separated path from the repository root.
func ReadFile(r io.Reader, name string) ([]byte, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("tarball has no file %s", name)
		}
		if err != nil {
			return nil, err
		}
		if _, rel, ok := strings.Cut(hdr.Name, "/"); ok && rel == name && hdr.Typeflag == tar.TypeReg {
			return io.ReadAll(tr)
		}
	}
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
