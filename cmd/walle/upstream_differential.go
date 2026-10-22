// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/differential"
	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/spec"
	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/upstream"
)

// upstreamDifferentialCmd regenerates the pins of `./walle compare differential`'s harness from the baseline (L.4-D2).
//
// toolkit-lib is upstream.ToolkitLibVersion; aws-service-spec and service-spec-types are the versions the pinned yarn.lock resolves, and so are the packages the selection and the diff load whose dependents' ranges let them float, each for its dependent's range; cloudformation-diff and cloud-assembly-schema are the releases last before the pin, by their tags, found through GitHub's API.
// It writes package.json and runs `npm install --package-lock-only --ignore-scripts`, which resolves the lockfile without installing anything, then checks the lockfile installs the pins.
// With --check it writes nothing, and fails if the harness differs from what it would write.
// The token comes from GITHUB_TOKEN, or GH_TOKEN, and is optional: it raises GitHub's rate limit.
type upstreamDifferentialCmd struct {
	Check bool `help:"Fail if the harness's package.json or lockfile differs from what would be written, instead of writing them."`
}

func (c *upstreamDifferentialCmd) Run(ctx context.Context, r *repo) error {
	fmt.Fprintf(os.Stderr, "==> downloading %s\n", upstream.TarballURL())
	body, err := upstream.Download(ctx, http.DefaultClient)
	if err != nil {
		return err
	}
	lock, err := upstream.ReadFile(body, spec.YarnLockPath)
	body.Close()
	if err != nil {
		return err
	}
	pins, err := differential.LockedPins(lock)
	if err != nil {
		return err
	}
	pins[differential.ToolkitLib] = upstream.ToolkitLibVersion

	gh := differential.GitHub{API: "https://api.github.com", Token: cmp.Or(os.Getenv("GITHUB_TOKEN"), os.Getenv("GH_TOKEN")), Client: http.DefaultClient}
	for _, p := range []string{differential.CloudFormationDiff, differential.CloudAssemblySchema} {
		fmt.Fprintf(os.Stderr, "==> finding the release of %s at %s\n", p, upstream.Commit[:12])
		rel, err := gh.ReleaseAt(ctx, upstream.Repository, p, "packages/"+p, upstream.Commit)
		if err != nil {
			return err
		}
		if len(rel.Changed) > 0 {
			fmt.Fprintf(os.Stderr, "walle: warning: the source of %s changed between its release %s and %s, so the release isn't quite the pinned source: %v\n", p, rel.Version, upstream.Commit[:12], rel.Changed)
		}
		pins[p] = rel.Version
	}

	want, err := differential.PackageJSON(pins, upstream.Repository, upstream.Commit)
	if err != nil {
		return err
	}
	dir := filepath.Join(r.root, filepath.FromSlash(differential.HarnessDir))
	pkgPath, lockPath := filepath.Join(dir, differential.PackageJSONFile), filepath.Join(dir, differential.LockFile)
	if c.Check {
		got, err := os.ReadFile(pkgPath)
		if err != nil {
			return err
		}
		if !bytes.Equal(got, want) {
			return fmt.Errorf("%s differs from what the baseline gives, %v; run ./walle upstream differential", differential.PackageJSONFile, pins)
		}
	} else {
		if err := os.WriteFile(pkgPath, want, 0o644); err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "==> npm install --package-lock-only --ignore-scripts")
		if err := runWithoutAWS(dir, "npm", "install", "--package-lock-only", "--ignore-scripts", "--no-audit", "--no-fund"); err != nil {
			return err
		}
	}
	lockFile, err := os.ReadFile(lockPath)
	if err != nil {
		return err
	}
	baseline, err := harnessBaseline(r)
	if err != nil {
		return err
	}
	if _, err := differential.CheckHarness(want, lockFile, baseline); err != nil {
		return err
	}
	verb := "wrote"
	if c.Check {
		verb = "checked"
	}
	fmt.Fprintf(os.Stderr, "walle: %s %s and %s, pinning %v, from %s@%s\n", verb, differential.PackageJSONFile, differential.LockFile, pins, upstream.Repository, upstream.Commit[:12])
	return nil
}
