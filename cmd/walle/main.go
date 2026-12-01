// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

// Command walle is the developer task runner for the aws-cdk-toolkit repository.
//
// It is its own Go module, nested in the repository, so that the task runner's dependencies stay out of the library's go.mod and therefore out of every consumer's module graph.
// The `./walle` wrapper at the repository root runs it with `go -C cmd/walle run .`, so it needs nothing but the Go toolchain:
//
//	./walle --help            # every command, under its heading
//	./walle check             # the pre-commit gate CI also runs
//	./walle test --race       # the test suites
//	./walle docs              # preview the package docs as pkg.go.dev shows them
//	./walle upstream fixtures # refresh the fixture corpus from the pinned upstream commit
//
// Every command acts on the whole repository — the library module at the root and this module — wherever it is invoked from; see [findRepo].
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"

	"github.com/alecthomas/kong"
)

// CLI is the root command tree.
//
// The group tags bucket commands under the headings passed to kong.Groups in main, and the order of the fields within a group is the order they appear beneath it.
type CLI struct {
	Check   checkCmd   `cmd:"" group:"develop" help:"Pre-commit gate: gofmt, generated code and licence headers, then go vet (also for Windows), staticcheck, race tests and go mod tidy across both modules. CI runs exactly this."`
	Test    testCmd    `cmd:"" group:"develop" help:"Run the test suites of both modules."`
	Fmt     fmtCmd     `cmd:"" group:"develop" help:"Format every Go source file (go fmt) in both modules."`
	Vet     vetCmd     `cmd:"" group:"develop" help:"Run go vet on both modules."`
	Headers headersCmd `cmd:"" group:"develop" help:"Add the licence header to Go files that lack it; with --derived, the derivation line too, to the files named."`
	Docs    docsCmd    `cmd:"" group:"develop" help:"Serve the package documentation of the working tree as pkg.go.dev shows it."`

	Upstream upstreamCmd `cmd:"" group:"upstream" help:"Work with the pinned aws/aws-cdk-cli commit the port is translated from."`
	Fixtures fixturesCmd `cmd:"" group:"fixtures" help:"Work with the fixtures our own Go CDK app synthesizes."`
	Release  releaseCmd  `cmd:"" group:"release" help:"Check the release pull request: the pre-release checklist and API compatibility."`
	Compare  compareCmd  `cmd:"" group:"compare" help:"Compare the toolkit with the TypeScript CDK CLI against a real AWS account."`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	r, err := findRepo()
	if err != nil {
		fmt.Fprintln(os.Stderr, "walle:", err)
		os.Exit(1)
	}

	var cli CLI
	kctx := kong.Parse(&cli,
		kong.Name("walle"),
		kong.Description("Developer task runner for aws-cdk-toolkit. Run from anywhere in the repository as ./walle <command>."),
		kong.Groups{
			"develop":  "Develop",
			"upstream": "Upstream",
			"fixtures": "Fixtures",
			"release":  "Release",
			"compare":  "Compare",
		},
		kong.UsageOnError(),
		kong.BindTo(ctx, (*context.Context)(nil)),
		kong.Bind(r),
	)
	kctx.FatalIfErrorf(kctx.Run())
}
