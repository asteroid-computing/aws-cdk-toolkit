// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/codes"
	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/mimetypes"
	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/report"
	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/spec"
	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/upstream"
)

// fixturesDir is where the fixture corpus lives, relative to the repository root.
// The library's internal/fixtures package embeds it.
const fixturesDir = "internal/fixtures/testdata"

// upstreamCmd groups the commands that work with the pinned upstream commit.
type upstreamCmd struct {
	Fixtures     upstreamFixturesCmd     `cmd:"" help:"Replace internal/fixtures/testdata with toolkit-lib's fixtures at the pinned commit."`
	Codes        upstreamCodesCmd        `cmd:"" help:"Refresh the copy of toolkit-lib's message registry at the pinned commit and regenerate the message codes and span definitions from it."`
	Schema       upstreamSchemaCmd       `cmd:"" help:"Refresh the copy of the cloud assembly JSON Schemas at the pinned commit, which package cloudassembly's tests check its types against."`
	Spec         upstreamSpecCmd         `cmd:"" help:"Regenerate internal/spec's resource table from the @aws-cdk/aws-service-spec version yarn.lock resolves at the pinned commit."`
	Report       upstreamReportCmd       `cmd:"" help:"Compare each toolkit-lib release since the pin with the one before it, and print the issue it would open for each; --open-issues opens them. Never moves the pin."`
	Bootstrap    upstreamBootstrapCmd    `cmd:"" help:"Refresh the copy of the bootstrap template at the pinned commit, which package bootstrap embeds."`
	Mime         upstreamMimeCmd         `cmd:"" help:"Refresh the copy of the mime package's type lists, which upstream's cdk-assets-lib uses, from the npm registry, and regenerate the content-type table package assets embeds."`
	Baseline     upstreamBaselineCmd     `cmd:"" help:"Print the Markdown line naming the pinned commit and its toolkit-lib version, which the release workflow appends to each release's notes."`
	Differential upstreamDifferentialCmd `cmd:"" help:"Regenerate the pins of compare differential's harness, toolkit-lib and the four packages its ranges let float, from the pinned commit's yarn.lock and release tags, and its lockfile with npm, scripts off; --check checks them instead. Needs Node, npm and the network."`
}

// upstreamBaselineCmd prints [upstream.Baseline], so the release workflow reads the pin from its source of truth rather than parsing Go or Markdown itself.
type upstreamBaselineCmd struct{}

func (c *upstreamBaselineCmd) Run() error {
	_, err := fmt.Println(upstream.Baseline())
	return err
}

// upstreamReportCmd reports upstream's toolkit-lib releases, one issue per release; package report records its design (L.7, #105).
// The token comes from GITHUB_TOKEN, or GH_TOKEN; locally, GITHUB_TOKEN=$(gh auth token) ./walle upstream report.
type upstreamReportCmd struct {
	Release    string `help:"Report only this toolkit-lib release, by its tag, such as @aws-cdk/toolkit-lib@v1.42.1, whether or not it is already reported."`
	OpenIssues bool   `help:"Open the issues, in --repo, rather than only print them; a release already reported is skipped, and one that changes nothing watched is opened closed."`
	Repo       string `default:"asteroid-computing/aws-cdk-toolkit" help:"The repository whose issues record the releases reported, as owner/name."`
}

func (c *upstreamReportCmd) Run(ctx context.Context) error {
	return report.Run(ctx, report.Options{
		API:        "https://api.github.com",
		Token:      cmp.Or(os.Getenv("GITHUB_TOKEN"), os.Getenv("GH_TOKEN")),
		Repo:       c.Repo,
		PinTarball: upstream.TarballURL(),
		Release:    c.Release,
		Open:       c.OpenIssues,
		Out:        os.Stdout,
		Log:        os.Stderr,
	})
}

// upstreamFixturesCmd refreshes the fixture corpus from the pinned upstream commit.
//
// It replaces the corpus wholesale rather than merging into it, so a fixture upstream deleted is deleted here too.
// The new corpus is staged beside the old one and swapped in only once extraction has succeeded, so a failed download leaves the old corpus intact.
type upstreamFixturesCmd struct{}

func (c *upstreamFixturesCmd) Run(ctx context.Context, r *repo) error {
	dst := filepath.Join(r.root, filepath.FromSlash(fixturesDir))
	fmt.Fprintf(os.Stderr, "==> downloading %s\n", upstream.TarballURL())

	body, err := upstream.Download(ctx, http.DefaultClient)
	if err != nil {
		return err
	}
	defer body.Close()

	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(filepath.Dir(dst), ".testdata-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging) // a no-op once the rename below has moved it

	root, err := os.OpenRoot(staging)
	if err != nil {
		return err
	}
	n, err := upstream.Extract(body, root)
	root.Close()
	if err != nil {
		return fmt.Errorf("extracting fixtures: %w", err)
	}
	// MkdirTemp creates 0o700; the corpus is ordinary checked-in content.
	if err := os.Chmod(staging, 0o755); err != nil {
		return err
	}
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	if err := os.Rename(staging, dst); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "walle: wrote %d fixture files from %s@%s to %s\n", n, upstream.Repository, upstream.Commit[:12], fixturesDir)
	return nil
}

// upstreamCodesCmd refreshes the registry snapshot from the pinned upstream commit and regenerates the message codes from it.
type upstreamCodesCmd struct{}

func (c *upstreamCodesCmd) Run(ctx context.Context, r *repo) error {
	fmt.Fprintf(os.Stderr, "==> downloading %s\n", upstream.TarballURL())
	body, err := upstream.Download(ctx, http.DefaultClient)
	if err != nil {
		return err
	}
	defer body.Close()

	src, err := upstream.ReadFile(body, codes.UpstreamPath)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(r.root, filepath.FromSlash(codes.SnapshotPath)), src, 0o644); err != nil {
		return err
	}
	files, err := codes.Files(src, upstream.Repository, upstream.Commit)
	if err != nil {
		return fmt.Errorf("generating code: %w", err)
	}
	for path, content := range files {
		if err := os.WriteFile(filepath.Join(r.root, filepath.FromSlash(path)), content, 0o644); err != nil {
			return err
		}
	}
	fmt.Fprintf(os.Stderr, "walle: wrote %s, %s and %s from %s@%s\n", codes.SnapshotPath, codes.CodesPath, codes.SpansPath, upstream.Repository, upstream.Commit[:12])
	return nil
}

// schemaDir is where the copy of the cloud assembly schemas lives, relative to the repository root.
const schemaDir = "cloudassembly/testdata/schema"

// schemaFiles are the files copied into [schemaDir], from cloud-assembly-schema's schema directory upstream.
var schemaFiles = []string{"cloud-assembly.schema.json", "assets.schema.json", "version.json"}

// upstreamSchemaCmd refreshes the copy of the cloud assembly schemas from the pinned upstream commit.
type upstreamSchemaCmd struct{}

func (c *upstreamSchemaCmd) Run(ctx context.Context, r *repo) error {
	fmt.Fprintf(os.Stderr, "==> downloading %s\n", upstream.TarballURL())
	body, err := upstream.Download(ctx, http.DefaultClient)
	if err != nil {
		return err
	}
	defer body.Close()

	var names []string
	for _, f := range schemaFiles {
		names = append(names, "packages/@aws-cdk/cloud-assembly-schema/schema/"+f)
	}
	files, err := upstream.ReadFiles(body, names...)
	if err != nil {
		return err
	}
	dst := filepath.Join(r.root, filepath.FromSlash(schemaDir))
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	for i, f := range schemaFiles {
		if err := os.WriteFile(filepath.Join(dst, f), files[names[i]], 0o644); err != nil {
			return err
		}
	}
	fmt.Fprintf(os.Stderr, "walle: wrote %s from %s@%s to %s\n", strings.Join(schemaFiles, ", "), upstream.Repository, upstream.Commit[:12], schemaDir)
	return nil
}

// upstreamSpecCmd regenerates internal/spec's resource table (J.1).
// It reads the version of @aws-cdk/aws-service-spec that yarn.lock resolves at the pinned commit, downloads that version from the npm registry, checks it against the registry's integrity hash, and extracts the table.
// With --check it writes nothing, and fails if the table differs from what it would write, as CI runs it when the table, its generator or the pin changes (J.1-D5).
type upstreamSpecCmd struct {
	Check bool `help:"Fail if the table differs from what would be written, instead of writing it."`
}

func (c *upstreamSpecCmd) Run(ctx context.Context, r *repo) error {
	fmt.Fprintf(os.Stderr, "==> downloading %s\n", upstream.TarballURL())
	body, err := upstream.Download(ctx, http.DefaultClient)
	if err != nil {
		return err
	}
	defer body.Close()
	lock, err := upstream.ReadFile(body, spec.YarnLockPath)
	if err != nil {
		return err
	}
	version, err := spec.Version(lock)
	if err != nil {
		return err
	}

	meta := "https://registry.npmjs.org/" + url.PathEscape(spec.Package) + "/" + version
	fmt.Fprintf(os.Stderr, "==> reading %s\n", meta)
	b, err := get(ctx, meta)
	if err != nil {
		return err
	}
	var dist struct {
		Dist struct {
			Tarball   string `json:"tarball"`
			Integrity string `json:"integrity"`
		} `json:"dist"`
	}
	if err := json.Unmarshal(b, &dist); err != nil {
		return fmt.Errorf("%s: %w", meta, err)
	}
	fmt.Fprintf(os.Stderr, "==> downloading %s\n", dist.Dist.Tarball)
	tgz, err := get(ctx, dist.Dist.Tarball)
	if err != nil {
		return err
	}
	table, duplicates, err := spec.Table(tgz, version, dist.Dist.Integrity, upstream.Repository, upstream.Commit)
	if err != nil {
		return err
	}
	for _, d := range duplicates {
		fmt.Fprintf(os.Stderr, "walle: warning: %s@%s has resource type %s more than once; the first is kept, as upstream keeps it\n", spec.Package, version, d)
	}

	path := filepath.Join(r.root, filepath.FromSlash(spec.TablePath))
	if c.Check {
		got, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(got, table) {
			return fmt.Errorf("%s differs from what %s@%s gives; run ./walle upstream spec", spec.TablePath, spec.Package, version)
		}
		fmt.Fprintf(os.Stderr, "walle: %s is what %s@%s gives\n", spec.TablePath, spec.Package, version)
		return nil
	}
	if err := os.WriteFile(path, table, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "walle: wrote %s from %s@%s, which yarn.lock resolves at %s@%s\n", spec.TablePath, spec.Package, version, upstream.Repository, upstream.Commit[:12])
	return nil
}

// get returns the body of a GET of u, failing on any status but 200.
func get(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", u, resp.Status)
	}
	return io.ReadAll(resp.Body)
}

// bootstrapTemplate is where the copy of the bootstrap template lives, relative to the repository root, and bootstrapTemplateUpstream where it comes from in the upstream repository.
const (
	bootstrapTemplate         = "internal/bootstrap/bootstrap-template.yaml"
	bootstrapTemplateUpstream = "packages/aws-cdk/lib/api/bootstrap/bootstrap-template.yaml"
)

// upstreamBootstrapCmd refreshes the copy of the bootstrap template from the pinned upstream commit (E.2-D1).
// The copy is byte for byte upstream's, and never edited by hand.
type upstreamBootstrapCmd struct{}

func (c *upstreamBootstrapCmd) Run(ctx context.Context, r *repo) error {
	fmt.Fprintf(os.Stderr, "==> downloading %s\n", upstream.TarballURL())
	body, err := upstream.Download(ctx, http.DefaultClient)
	if err != nil {
		return err
	}
	defer body.Close()

	src, err := upstream.ReadFile(body, bootstrapTemplateUpstream)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(r.root, filepath.FromSlash(bootstrapTemplate)), src, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "walle: wrote %s from %s@%s\n", bootstrapTemplate, upstream.Repository, upstream.Commit[:12])
	return nil
}

// upstreamMimeCmd refreshes the copy of mime's type lists from the npm registry and regenerates the content-type table from it (H.2).
// The package isn't in the upstream repository, which takes it from npm, so it is fetched from there, at the version upstream's yarn.lock resolves.
type upstreamMimeCmd struct{}

func (c *upstreamMimeCmd) Run(ctx context.Context, r *repo) error {
	url := mimetypes.TarballURL()
	fmt.Fprintf(os.Stderr, "==> downloading %s\n", url)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	files, err := readTarball(resp.Body, mimetypes.Files)
	if err != nil {
		return err
	}
	dir := filepath.Join(r.root, filepath.FromSlash(mimetypes.SnapshotDir))
	for _, name := range mimetypes.Files {
		if err := os.WriteFile(filepath.Join(dir, path.Base(name)), files[name], 0o644); err != nil {
			return err
		}
	}
	out, err := mimetypes.Generate(files[mimetypes.Files[0]], files[mimetypes.Files[1]])
	if err != nil {
		return fmt.Errorf("generating code: %w", err)
	}
	if err := os.WriteFile(filepath.Join(r.root, filepath.FromSlash(mimetypes.OutputPath)), out, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "walle: wrote the type lists in %s, and %s, from %s@%s\n", mimetypes.SnapshotDir, mimetypes.OutputPath, mimetypes.Package, mimetypes.Version)
	return nil
}

// readTarball returns the regular files named in a gzipped tarball, by name, failing if any is missing.
func readTarball(r io.Reader, names []string) (map[string][]byte, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	out := map[string][]byte{}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag != tar.TypeReg || !slices.Contains(names, hdr.Name) {
			continue
		}
		if out[hdr.Name], err = io.ReadAll(tr); err != nil {
			return nil, err
		}
	}
	for _, name := range names {
		if _, ok := out[name]; !ok {
			return nil, fmt.Errorf("the tarball has no %s", name)
		}
	}
	return out, nil
}
