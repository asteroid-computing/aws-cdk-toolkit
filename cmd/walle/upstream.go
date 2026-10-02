package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/codes"
	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/upstream"
)

// fixturesDir is where the fixture corpus lives, relative to the repository root.
// The library's internal/fixtures package embeds it.
const fixturesDir = "internal/fixtures/testdata"

// upstreamCmd groups the commands that work with the pinned upstream commit.
type upstreamCmd struct {
	Fixtures upstreamFixturesCmd `cmd:"" help:"Replace internal/fixtures/testdata with toolkit-lib's fixtures at the pinned commit."`
	Codes    upstreamCodesCmd    `cmd:"" help:"Refresh the copy of toolkit-lib's message registry at the pinned commit and regenerate the message codes and span definitions from it."`
	Schema   upstreamSchemaCmd   `cmd:"" help:"Refresh the copy of the cloud assembly JSON Schemas at the pinned commit, which package cloudassembly's tests check its types against."`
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
