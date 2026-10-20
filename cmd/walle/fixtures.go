// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

const (
	// fixtureAppDir is the Go CDK app that synthesizes our own fixtures, relative to the repository root.
	// It is its own module, so that aws-cdk-go stays out of the library's go.mod, and the gate does not build it: aws-cdk-go is an 80 MB module.
	fixtureAppDir = "internal/fixtures/apps"

	// synthDir is where the fixture app's assemblies go, relative to the repository root.
	// The library's internal/fixtures package embeds it beside the upstream corpus.
	synthDir = "internal/fixtures/synth"
)

// fixturesCmd groups the commands that work with our own fixtures.
type fixturesCmd struct {
	Synth fixturesSynthCmd `cmd:"" help:"Synthesize the fixture app's cloud assemblies into internal/fixtures/synth. Needs Node, because aws-cdk-go runs aws-cdk-lib through jsii."`
}

// fixturesSynthCmd synthesizes the fixture app's assemblies.
//
// With no names it rebuilds the whole tree, staged beside the old one and swapped in only once every fixture has synthesized, so a fixture removed from the app is removed here too and a failure leaves the old tree intact.
// With names it replaces just those fixtures in place.
type fixturesSynthCmd struct {
	Names []string `arg:"" optional:"" help:"Fixtures to synthesize; all of them when none are given."`
}

func (c *fixturesSynthCmd) Run(r *repo) error {
	if _, err := exec.LookPath("node"); err != nil {
		return errors.New("synthesizing needs Node on the PATH, because aws-cdk-go runs aws-cdk-lib through jsii; run mise install")
	}
	app := filepath.Join(r.root, fixtureAppDir)
	dst := filepath.Join(r.root, filepath.FromSlash(synthDir))
	fmt.Fprintf(os.Stderr, "==> %s: synthesizing\n", fixtureAppDir)

	if len(c.Names) > 0 {
		return run(app, "go", append([]string{"run", ".", "-out", dst}, c.Names...)...)
	}

	staging, err := os.MkdirTemp(filepath.Dir(dst), ".synth-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging) // a no-op once the rename below has moved it
	if err := run(app, "go", "run", ".", "-out", staging); err != nil {
		return err
	}
	// MkdirTemp creates 0o700; the fixtures are ordinary checked-in content.
	if err := os.Chmod(staging, 0o755); err != nil {
		return err
	}
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	if err := os.Rename(staging, dst); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "walle: wrote the fixture app's assemblies to %s\n", synthDir)
	return nil
}
