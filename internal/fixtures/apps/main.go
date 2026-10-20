// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

// Command apps synthesizes the cloud assembly fixtures in internal/fixtures/synth: Go translations of the toolkit-lib fixtures upstream keeps only as TypeScript builders, and scenarios of our own.
//
// Run it through walle, which needs Node on the PATH because aws-cdk-go runs aws-cdk-lib through jsii:
//
//	./walle fixtures synth
//	./walle fixtures synth stack-with-stage
//
// Each fixture is written to <out>/<name>/cdk.out, replacing what was there.
// The output is stable for a given aws-cdk-go version.
// Version reporting, which embeds runtime details, is off, and the construct stack traces aws-cdk-lib records hold no file paths: it abbreviates every frame outside user code, and a jsii app has none.
// Warnings are the exception: their stack traces keep every frame, with the jsii runtime's temporary directories, which differ on every run, so no fixture may raise one.
//
// This is its own Go module so that aws-cdk-go never reaches the library's go.mod.
//
// The jsii runtime sometimes prints "Runtime process exited abnormally: wait: no child processes" at exit.
// It is a race inside jsii-runtime-go between its own two waits on the Node process, after all output is written, and the exit status is still 0.
package main

import (
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aws/aws-cdk-go/awscdk/v2"
	"github.com/aws/jsii-runtime-go"
)

// A builder adds a fixture's stacks to app.
type builder func(app awscdk.App)

// fixtures maps each fixture's name to its builder.
var fixtures = map[string]builder{}

// synthContext is the context toolkit-lib passes to every app it synthesizes (contextFromSettings in toolkit-lib's api/cloud-assembly/environment.ts), with version reporting off.
// aws-cdk-go does not export the key constants, so they are spelled out as aws-cdk-lib's cx-api defines them.
var synthContext = map[string]any{
	"aws:cdk:enable-path-metadata":              true,
	"aws:cdk:enable-asset-metadata":             true,
	"aws:cdk:disable-version-reporting":         true,
	"aws:cdk:bundling-stacks":                   []string{"**"},
	"@aws-cdk/core:failSynthOnValidationErrors": false,
}

func main() {
	out := flag.String("out", "", "directory to write each fixture's <name>/cdk.out into (required)")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "usage: apps -out dir [fixture ...]\n\nFixtures: %s\n", strings.Join(slices.Sorted(maps.Keys(fixtures)), ", "))
		flag.PrintDefaults()
	}
	flag.Parse()
	if dir := os.Getenv("CDK_OUTDIR"); dir != "" && *out == "" {
		// Run by a toolkit, as `go run . <fixture>`: synthesize the one fixture where the toolkit asks, with the context it sends.
		err := runForToolkit(flag.Args())
		jsii.Close()
		if err != nil {
			fmt.Fprintln(os.Stderr, "apps:", err)
			os.Exit(1)
		}
		return
	}
	if *out == "" {
		flag.Usage()
		os.Exit(2)
	}
	names := flag.Args()
	if len(names) == 0 {
		names = slices.Sorted(maps.Keys(fixtures))
	}

	err := run(*out, names)
	jsii.Close()
	if err != nil {
		fmt.Fprintln(os.Stderr, "apps:", err)
		os.Exit(1)
	}
}

func run(out string, names []string) error {
	for _, name := range names {
		if _, ok := fixtures[name]; !ok {
			return fmt.Errorf("no fixture named %q", name)
		}
	}
	for _, name := range names {
		if err := synth(fixtures[name], filepath.Join(out, name, "cdk.out")); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		fmt.Fprintf(os.Stderr, "apps: wrote %s\n", name)
	}
	return nil
}

// runForToolkit synthesizes the one named fixture as a CDK app run by a toolkit: aws-cdk-lib reads the output directory and context from the environment the toolkit sets.
func runForToolkit(names []string) error {
	if len(names) != 1 {
		return fmt.Errorf("run by a toolkit, name exactly one fixture, not %d", len(names))
	}
	build, ok := fixtures[names[0]]
	if !ok {
		return fmt.Errorf("no fixture named %q", names[0])
	}
	app := awscdk.NewApp(&awscdk.AppProps{AnalyticsReporting: jsii.Bool(false)})
	build(app)
	app.Synth(nil)
	return nil
}

// synth synthesizes one fixture into dir, as upstream's gen-fixture script does: into a fresh directory, without the lock files synthesis leaves behind.
func synth(build builder, dir string) error {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	app := awscdk.NewApp(&awscdk.AppProps{
		Outdir:             jsii.String(dir),
		Context:            &synthContext,
		AnalyticsReporting: jsii.Bool(false),
	})
	build(app)
	app.Synth(nil)

	locks, err := filepath.Glob(filepath.Join(dir, "*.lock"))
	if err != nil {
		return err
	}
	for _, l := range locks {
		if err := os.Remove(l); err != nil {
			return err
		}
	}
	return nil
}

// env is the environment of every environment-specific fixture stack, in one of two regions.
func env(region string) *awscdk.Environment {
	return &awscdk.Environment{Account: jsii.String("123456789012"), Region: jsii.String(region)}
}
