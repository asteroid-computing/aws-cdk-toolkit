// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

// Command lookupcheck synthesizes a CDK app with the toolkit's context providers and real AWS access, and prints the context values the lookups found, to compare with what the CDK CLI writes to cdk.context.json (Epic D's D.2-D6).
//
// Run it from the repository root, with credentials for an account the app looks things up in:
//
//	go run ./internal/tools/lookupcheck [-profile name] [-region name] [-v] <app dir>
//
// The app directory needs a cdk.json naming the app.
// Its cdk.context.json is not read, so every lookup runs; cdk.json's own context is.
// Values the CLI wouldn't save, such as failed lookups, are reported on stderr instead of printed.
// Nothing in the app directory is written, except by the app itself.
//
// To compare, move cdk.context.json aside, run cdk synth, and compare the cdk.context.json it writes with this command's output.
package main

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/contextprovider"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/synth"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost/console"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkit"
)

func main() {
	profile := flag.String("profile", "", "AWS profile to use")
	region := flag.String("region", "", "AWS region to use instead of the profile's")
	verbose := flag.Bool("v", false, "show debug messages")
	flag.Parse()
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: lookupcheck [-profile name] [-region name] [-v] <app dir>")
		os.Exit(2)
	}
	if err := run(context.Background(), flag.Arg(0), *profile, *region, *verbose); err != nil {
		fmt.Fprintln(os.Stderr, "lookupcheck:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, dir, profile, region string, verbose bool) error {
	var settings struct {
		App     string                    `json:"app"`
		Context map[string]jsontext.Value `json:"context"`
	}
	b, err := os.ReadFile(filepath.Join(dir, "cdk.json"))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, &settings); err != nil {
		return fmt.Errorf("cdk.json: %w", err)
	}
	if settings.App == "" {
		return fmt.Errorf("cdk.json names no app")
	}

	host := console.Default()
	if verbose {
		host.Level = iohost.LevelDebug
	}
	io := iohelper.New(host, iohost.ActionSynth)
	p, err := awsauth.NewProvider(ctx, io, awsauth.Options{Profile: profile, Region: region})
	if err != nil {
		return err
	}
	env, err := p.AppEnv(ctx)
	if err != nil {
		return err
	}

	store := toolkit.MemoryContext(settings.Context)
	outdir, err := os.MkdirTemp("", "lookupcheck")
	if err != nil {
		return err
	}
	produce := func(ctx context.Context) (*synth.Assembly, error) {
		return synth.FromApp(ctx, io, synth.AppOptions{App: settings.App, WorkingDir: dir, Outdir: outdir, DisposeOutdir: true, DefaultEnv: env, ReadContext: store.Read})
	}
	a, err := synth.WithLookups(ctx, io, produce, synth.LookupOptions{
		UpdateContext: func(ctx context.Context, updates []contextprovider.Update) error {
			u := make([]toolkit.ContextUpdate, len(updates))
			for i, v := range updates {
				u[i] = toolkit.ContextUpdate{Key: v.Key, Value: v.Value}
			}
			return store.Update(ctx, u)
		},
		Providers: contextprovider.Options{Providers: contextprovider.Builtin(), AWS: p.Lookups()},
	})
	if err != nil {
		os.RemoveAll(outdir)
		return err
	}
	if err := a.Close(); err != nil {
		return err
	}

	found, err := store.Read(ctx)
	if err != nil {
		return err
	}
	maps.DeleteFunc(found, func(k string, _ jsontext.Value) bool { _, ok := settings.Context[k]; return ok })
	// Values the CLI wouldn't save, such as a lookup that failed, are reported rather than printed, so the output compares with cdk.context.json.
	// A lookup that fails in one round and succeeds in the next is normal: a construct may look something up with a placeholder until another lookup answers.
	for k, v := range found {
		var transient struct {
			Transient bool   `json:"$dontSaveContext"`
			Error     string `json:"$providerError"`
		}
		if json.Unmarshal(v, &transient) == nil && transient.Transient {
			fmt.Fprintf(os.Stderr, "lookupcheck: not saved: %s: %s\n", k, transient.Error)
			delete(found, k)
		}
	}
	out, err := json.Marshal(found, json.Deterministic(true), jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	fmt.Println(string(out))
	return nil
}
