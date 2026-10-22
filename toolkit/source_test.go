// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/contextprovider"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/lock"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

type providerFunc func(ctx context.Context, q contextprovider.Query) (any, error)

func (f providerFunc) Value(ctx context.Context, q contextprovider.Query) (any, error) {
	return f(ctx, q)
}

func testServices() (services, *toolkittest.Recorder) {
	rec := &toolkittest.Recorder{}
	return services{io: iohelper.New(rec, iohost.ActionSynth)}, rec
}

func TestFromAssemblyDirectory(t *testing.T) {
	dir := fixtures.CloudAssembly(t, "stages")
	sv, _ := testServices()
	a, err := FromAssemblyDirectory(dir, AssemblyDirectoryOptions{}).produce(t.Context(), sv)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(a.StacksRecursively()); got != 4 {
		t.Errorf("stages has %d stacks, want 4", got)
	}
	if _, err := lock.Write(dir); err == nil {
		t.Error("the assembly is not read-locked")
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	l, err := lock.Write(dir)
	if err != nil {
		t.Fatalf("still locked after Close: %v", err)
	}
	l.Release()

	if _, err := FromAssemblyDirectory(fixtures.CloudAssembly(t, "assembly-missing-context"), AssemblyDirectoryOptions{}).produce(t.Context(), sv); err == nil {
		t.Error("an assembly with missing context loaded")
	}
	a, err = FromAssemblyDirectory(fixtures.CloudAssembly(t, "assembly-missing-context"), AssemblyDirectoryOptions{AllowMissingContext: true}).produce(t.Context(), sv)
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
}

// lookupBuilder returns a builder that reports the context key "found" missing until it is given it, and counts its calls.
func lookupBuilder(t *testing.T, calls *int) AssemblyBuilder {
	return func(_ context.Context, p BuilderProps) (string, error) {
		*calls++
		manifest := `{"version": "54.0.0", "artifacts": {}, "missing": [{"key": "found", "provider": "testprovider", "props": {}}]}`
		if p.Context["found"] == "value" {
			manifest = `{"version": "54.0.0", "artifacts": {}}`
		}
		writeTestFile(t, filepath.Join(p.Outdir, "manifest.json"), manifest)
		return p.Outdir, nil
	}
}

func TestFromAssemblyBuilder(t *testing.T) {
	sv, _ := testServices()
	sv.providers.Providers = contextprovider.Registry{"testprovider": providerFunc(func(context.Context, contextprovider.Query) (any, error) {
		return "value", nil
	})}
	calls := 0
	src := FromAssemblyBuilder(lookupBuilder(t, &calls), AssemblyBuilderOptions{})
	a, err := src.produce(t.Context(), sv)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Manifest.Missing) != 0 || calls != 2 {
		t.Errorf("after %d builds, still missing %v", calls, a.Manifest.Missing)
	}
	a.Close()

	// The source's own store keeps the value, so the next synthesis needs no lookup.
	a, err = src.produce(t.Context(), sv)
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	if calls != 3 {
		t.Errorf("built %d times in all, want 3", calls)
	}

	// A store passed in receives the value.
	store := MemoryContext(nil)
	a, err = FromAssemblyBuilder(lookupBuilder(t, &calls), AssemblyBuilderOptions{ContextStore: store}).produce(t.Context(), sv)
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	got, _ := store.Read(t.Context())
	wantValue(t, got, "found", `"value"`)

	if _, err := FromAssemblyBuilder(lookupBuilder(t, &calls), AssemblyBuilderOptions{DisableLookups: true}).produce(t.Context(), sv); !errors.Is(err, cdkerr.ErrContextLookupsDisabled) {
		t.Errorf("lookups disabled: error = %v", err)
	}
}

// awsServices returns services with AWS access through the fake, whose default credentials are for account 11111 in region eu-west-3.
func awsServices(t *testing.T) (services, *awsfake.Server) {
	t.Helper()
	sv, _ := testServices()
	f := awsfake.New(t)
	f.RegisterUser("11111", "AKIDEXAMPLE", "")
	cfg := f.ConfigFor("eu-west-3")
	p, err := awsauth.NewProvider(t.Context(), sv.io, awsauth.Options{Config: &cfg})
	if err != nil {
		t.Fatal(err)
	}
	sv.aws = func(context.Context) (*awsauth.Provider, error) { return p, nil }
	return sv, f
}

func TestFromAssemblyBuilderDefaultEnvironment(t *testing.T) {
	sv, f := awsServices(t)
	var env map[string]string
	builder := func(_ context.Context, p BuilderProps) (string, error) {
		env = p.Env
		writeTestFile(t, filepath.Join(p.Outdir, "manifest.json"), `{"version": "54.0.0", "artifacts": {}}`)
		return p.Outdir, nil
	}
	a, err := FromAssemblyBuilder(builder, AssemblyBuilderOptions{}).produce(t.Context(), sv)
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	if env["CDK_DEFAULT_REGION"] != "eu-west-3" || env["CDK_DEFAULT_ACCOUNT"] != "11111" || env["CDK_OUTDIR"] == "" {
		t.Errorf("env = %v", env)
	}

	a, err = FromAssemblyBuilder(builder, AssemblyBuilderOptions{DisableDefaultEnvironment: true}).produce(t.Context(), sv)
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	if _, ok := env["CDK_DEFAULT_REGION"]; ok {
		t.Errorf("disabled: env = %v", env)
	}
	if n := len(f.CallsTo("GetCallerIdentity")); n != 1 {
		t.Errorf("GetCallerIdentity called %d times, want 1", n)
	}
}
