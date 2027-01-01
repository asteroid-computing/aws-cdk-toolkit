// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit_test

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost/console"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkit"
)

// quiet is a host that discards every message, so that an example prints only what it chooses to.
func quiet() iohost.Host {
	return &console.NonInteractive{Stdout: io.Discard, Stderr: io.Discard}
}

// A toolkit runs an action on the cloud assembly a source produces, and sends what the action does to its host.
// Here the host writes warnings, errors and results to standard output, the source is a cloud assembly already on disk, and the action lists the app's stacks, which is its result.
func Example() {
	ctx := context.Background()

	tk, err := toolkit.New(toolkit.Options{
		Host: &console.NonInteractive{Stdout: os.Stdout, Stderr: os.Stdout, Level: iohost.LevelWarn},
	})
	if err != nil {
		log.Fatal(err)
	}

	src := toolkit.FromAssemblyDirectory("testdata/example/cdk.out", toolkit.AssemblyDirectoryOptions{})
	if _, err := tk.List(ctx, src, toolkit.ListOptions{}); err != nil {
		log.Fatal(err)
	}
	// Output:
	// Network
	// Service
}

// New makes a toolkit, and does no I/O: it reaches AWS only when an action needs to.
// Its options choose the host that receives the toolkit's messages, whether their text keeps emojis and colour, and how the toolkit reaches AWS.
func ExampleNew() {
	tk, err := toolkit.New(toolkit.Options{
		Host:     &console.NonInteractive{Stdout: os.Stdout, Stderr: os.Stderr, Level: iohost.LevelWarn},
		NoEmojis: true,
		AWS:      toolkit.AWSOptions{Profile: "deploy", Region: "eu-west-2"},
	})
	if err != nil {
		log.Fatal(err)
	}
	_ = tk
}

// A source made from a directory reads a cloud assembly that was synthesized earlier, such as a cdk.out, without running an app or needing Node.
func ExampleFromAssemblyDirectory() {
	ctx := context.Background()
	tk, err := toolkit.New(toolkit.Options{Host: quiet()})
	if err != nil {
		log.Fatal(err)
	}

	src := toolkit.FromAssemblyDirectory("testdata/example/cdk.out", toolkit.AssemblyDirectoryOptions{})

	// Synth returns the assembly, which holds a lock on its directory until it is closed.
	asm, err := tk.Synth(ctx, src, toolkit.SynthOptions{})
	if err != nil {
		log.Fatal(err)
	}
	defer asm.Close()

	// The assembly is itself a source, so another action can work on it without synthesizing again.
	stacks, err := tk.List(ctx, asm, toolkit.ListOptions{})
	if err != nil {
		log.Fatal(err)
	}
	for _, s := range stacks {
		fmt.Println(s.ID, s.Environment.Account, s.Environment.Region)
	}
	// Output:
	// Network 123456789012 us-east-1
	// Service 123456789012 us-east-1
}

// A source made from a command runs a CDK app as cdk.json's "app" would, and reads the assembly it writes.
// The app runs in its working directory, and when it needs context it doesn't have, such as a VPC lookup, the toolkit looks it up in AWS and runs the app again.
func ExampleFromCdkApp() {
	ctx := context.Background()
	tk, err := toolkit.New(toolkit.Options{})
	if err != nil {
		log.Fatal(err)
	}

	src := toolkit.FromCdkApp("go run .", toolkit.CdkAppOptions{
		WorkingDir: "infra",
		Env:        map[string]string{"STAGE": "dev"},
		Synth:      toolkit.AppSynthOptions{Debug: true},
	})
	asm, err := tk.Synth(ctx, src, toolkit.SynthOptions{})
	if err != nil {
		log.Fatal(err)
	}
	defer asm.Close()
}

// A source made from a builder synthesizes an app in the caller's own process, as an aws-cdk-go app does with awscdk.NewApp and App.Synth.
// The builder passes p.Outdir and p.Context to the app and returns the directory it wrote the assembly to.
func ExampleFromAssemblyBuilder() {
	ctx := context.Background()
	tk, err := toolkit.New(toolkit.Options{})
	if err != nil {
		log.Fatal(err)
	}

	builder := func(ctx context.Context, p toolkit.BuilderProps) (string, error) {
		manifest := `{"version": "56.0.0", "artifacts": {}}`
		return p.Outdir, os.WriteFile(filepath.Join(p.Outdir, "manifest.json"), []byte(manifest), 0o644)
	}
	asm, err := tk.Synth(ctx, toolkit.FromAssemblyBuilder(builder, toolkit.AssemblyBuilderOptions{}), toolkit.SynthOptions{})
	if err != nil {
		log.Fatal(err)
	}
	defer asm.Close()
}

// Synth produces the cloud assembly and reports the stacks it selects.
// The assembly it returns holds a lock on its directory, and its caller closes it.
func ExampleToolkit_Synth() {
	ctx := context.Background()
	tk, err := toolkit.New(toolkit.Options{Host: quiet()})
	if err != nil {
		log.Fatal(err)
	}

	src := toolkit.FromAssemblyDirectory("testdata/example/cdk.out", toolkit.AssemblyDirectoryOptions{})
	asm, err := tk.Synth(ctx, src, toolkit.SynthOptions{})
	if err != nil {
		log.Fatal(err)
	}
	defer asm.Close()

	for _, s := range asm.Stacks() {
		fmt.Print(s.StackName, ":")
		for _, d := range s.Dependencies {
			fmt.Print(" ", d.Info().ID)
		}
		fmt.Println()
	}
	// Output:
	// Network:
	// Service: Network
}

// List reports the selected stacks, each with the stacks it depends on.
// A selector that names patterns names its strategy too, and its expansion adds the stacks the selection depends on.
func ExampleToolkit_List() {
	ctx := context.Background()
	tk, err := toolkit.New(toolkit.Options{Host: quiet()})
	if err != nil {
		log.Fatal(err)
	}

	src := toolkit.FromAssemblyDirectory("testdata/example/cdk.out", toolkit.AssemblyDirectoryOptions{})
	stacks, err := tk.List(ctx, src, toolkit.ListOptions{
		Stacks: cloudassembly.Selector{
			Strategy: cloudassembly.StrategyPatternMustMatch,
			Patterns: []string{"Service"},
			Expand:   cloudassembly.ExpandNone,
		},
	})
	if err != nil {
		log.Fatal(err)
	}
	for _, s := range stacks {
		fmt.Print(s.ID, ":")
		for _, d := range s.Dependencies {
			fmt.Print(" ", d.ID)
		}
		fmt.Println()
	}
	// Output:
	// Service: Network
}

// Diff compares each selected stack's new template with its deployed one.
// A diff against a local file needs no AWS credentials, and diffs exactly one stack.
func ExampleToolkit_Diff_localFile() {
	ctx := context.Background()
	tk, err := toolkit.New(toolkit.Options{Host: quiet()})
	if err != nil {
		log.Fatal(err)
	}

	src := toolkit.FromAssemblyDirectory("testdata/example/cdk.out", toolkit.AssemblyDirectoryOptions{})
	res, err := tk.Diff(ctx, src, toolkit.DiffOptions{
		Stacks: cloudassembly.Selector{Strategy: cloudassembly.StrategyPatternMustMatchSingle, Patterns: []string{"Network"}},
		Method: &toolkit.LocalFileDiff{Path: "testdata/example/deployed/Network.template.json"},
	})
	if err != nil {
		log.Fatal(err)
	}
	for _, d := range res.Stacks {
		fmt.Println(d.FormattedDiff.Diff)
	}
	// Output:
	// Stack Network
	// Resources
	// [~] AWS::S3::Bucket LogsBucket
	//  └─ [+] VersioningConfiguration
	//      └─ {"Status":"Enabled"}
}

// Diff, without a method, asks CloudFormation to compute a change set, and falls back to the templates when it can't create one.
func ExampleToolkit_Diff_changeSet() {
	ctx := context.Background()
	tk, err := toolkit.New(toolkit.Options{})
	if err != nil {
		log.Fatal(err)
	}

	src := toolkit.FromCdkApp("go run .", toolkit.CdkAppOptions{WorkingDir: "infra"})
	res, err := tk.Diff(ctx, src, toolkit.DiffOptions{
		Method: &toolkit.ChangeSetDiff{},
		Strict: true,
	})
	if err != nil {
		log.Fatal(err)
	}
	for _, d := range res.Stacks {
		fmt.Println(d.Stack.DisplayName, "changes:", d.NumStacksWithChanges, "destructive:", len(d.DestructiveChanges))
	}
}

// Bootstrap deploys the bootstrap stack to each environment, as cdk bootstrap does.
func ExampleToolkit_Bootstrap() {
	ctx := context.Background()
	tk, err := toolkit.New(toolkit.Options{})
	if err != nil {
		log.Fatal(err)
	}

	envs, err := toolkit.BootstrapEnvironmentsFromList("aws://123456789012/us-east-1", "aws://123456789012/eu-west-2")
	if err != nil {
		log.Fatal(err)
	}
	res, err := tk.Bootstrap(ctx, envs, toolkit.BootstrapOptions{})
	if err != nil {
		log.Fatal(err)
	}
	for _, e := range res.Environments {
		fmt.Println(e.Environment)
	}
}

// Deploy deploys each selected stack after the stacks it depends on, and asks its host to approve the changes first.
// A deployment goes through a change set unless its method says otherwise, and its outputs can be written to a file.
func ExampleToolkit_Deploy() {
	ctx := context.Background()
	tk, err := toolkit.New(toolkit.Options{})
	if err != nil {
		log.Fatal(err)
	}

	src := toolkit.FromCdkApp("go run .", toolkit.CdkAppOptions{WorkingDir: "infra"})
	res, err := tk.Deploy(ctx, src, toolkit.DeployOptions{
		Stacks:      cloudassembly.Selector{Strategy: cloudassembly.StrategyPatternMustMatch, Patterns: []string{"Service"}, Expand: cloudassembly.ExpandUpstream},
		Method:      &toolkit.ChangeSetDeployment{},
		OutputsFile: "outputs.json",
	})
	if err != nil {
		log.Fatal(err)
	}
	for _, s := range res.Stacks {
		fmt.Println(s.StackName, s.StackARN, s.Outputs)
	}
}

// Rollback rolls back stacks that a failed deployment left paused, or whose rollback failed.
func ExampleToolkit_Rollback() {
	ctx := context.Background()
	tk, err := toolkit.New(toolkit.Options{})
	if err != nil {
		log.Fatal(err)
	}

	src := toolkit.FromCdkApp("go run .", toolkit.CdkAppOptions{WorkingDir: "infra"})
	res, err := tk.Rollback(ctx, src, toolkit.RollbackOptions{OrphanFailedResources: true})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("rolled back", len(res.Stacks), "stacks")
}

// Destroy deletes each selected stack after the stacks that depend on it, and asks its host to confirm first.
func ExampleToolkit_Destroy() {
	ctx := context.Background()
	tk, err := toolkit.New(toolkit.Options{})
	if err != nil {
		log.Fatal(err)
	}

	src := toolkit.FromCdkApp("go run .", toolkit.CdkAppOptions{WorkingDir: "infra"})
	res, err := tk.Destroy(ctx, src, toolkit.DestroyOptions{})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("destroyed", len(res.Stacks), "stacks")
}

// Drift checks each selected stack for resources that were changed outside CloudFormation.
func ExampleToolkit_Drift() {
	ctx := context.Background()
	tk, err := toolkit.New(toolkit.Options{})
	if err != nil {
		log.Fatal(err)
	}

	src := toolkit.FromCdkApp("go run .", toolkit.CdkAppOptions{WorkingDir: "infra"})
	res, err := tk.Drift(ctx, src, toolkit.DriftOptions{})
	if err != nil {
		log.Fatal(err)
	}
	for _, s := range res.Stacks {
		fmt.Println(s.StackName)
	}
}

// PublishAssets builds and publishes the assets of the selected stacks, without deploying the stacks.
func ExampleToolkit_PublishAssets() {
	ctx := context.Background()
	tk, err := toolkit.New(toolkit.Options{})
	if err != nil {
		log.Fatal(err)
	}

	src := toolkit.FromCdkApp("go run .", toolkit.CdkAppOptions{WorkingDir: "infra"})
	res, err := tk.PublishAssets(ctx, src, toolkit.PublishAssetsOptions{Concurrency: 4})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("published", len(res.Assets), "assets")
}

// Validate returns the selected stacks' validation report, and by default asks CloudFormation to validate each stack's template too.
// With Offline set it reaches no AWS account.
func ExampleToolkit_Validate() {
	ctx := context.Background()
	tk, err := toolkit.New(toolkit.Options{})
	if err != nil {
		log.Fatal(err)
	}

	src := toolkit.FromAssemblyDirectory("cdk.out", toolkit.AssemblyDirectoryOptions{})
	report, err := tk.Validate(ctx, src, toolkit.ValidateOptions{Offline: true})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%+v\n", report)
}

func ExampleToolkit_Refactor() {
	ctx := context.Background()
	tk, err := toolkit.New(toolkit.Options{})
	if err != nil {
		log.Fatal(err)
	}

	// The two buckets that were renamed are the same, so an override says which became which.
	res, err := tk.Refactor(ctx, toolkit.FromCdkApp("go run .", toolkit.CdkAppOptions{}), toolkit.RefactorOptions{
		Overrides: []toolkit.MappingGroup{{
			Account:   "123456789012",
			Region:    "eu-west-2",
			Resources: map[string]string{"Media/CatPhotos/Resource": "Media/Cats/Bucket/Resource"},
		}},
	})
	// An environment that failed is named in the error, and the others are in the result.
	if err != nil {
		log.Print(err)
	}
	if res != nil {
		for _, env := range res.Environments {
			fmt.Printf("%s: %d resources moved, refactored: %t\n", env.Environment.Name, len(env.Mappings), env.Refactored)
		}
	}
}
