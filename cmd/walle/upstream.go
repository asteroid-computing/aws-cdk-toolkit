package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/upstream"
)

// fixturesDir is where the fixture corpus lives, relative to the repository root.
// The library's internal/fixtures package embeds it.
const fixturesDir = "internal/fixtures/testdata"

// upstreamCmd groups the commands that work with the pinned upstream commit.
type upstreamCmd struct {
	Fixtures upstreamFixturesCmd `cmd:"" help:"Replace internal/fixtures/testdata with toolkit-lib's fixtures at the pinned commit."`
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
