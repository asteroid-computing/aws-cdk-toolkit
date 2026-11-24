// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package synth

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/lock"
)

// call is what a build function was called with.
type call struct {
	outdir  string
	context map[string]any
	env     map[string]string

	// readErr is the error of taking a read lock on outdir during the build, which the write lock refuses.
	readErr error
}

// emptyBuild returns a build function that records its call and writes an empty assembly into the output directory.
func emptyBuild(t *testing.T, c *call) BuildFunc {
	return func(_ context.Context, outdir string, context map[string]any, env map[string]string) (string, error) {
		*c = call{outdir: outdir, context: context, env: env}
		if l, err := lock.Read(outdir); err == nil {
			l.Release()
		} else {
			c.readErr = err
		}
		writeTestFile(t, filepath.Join(outdir, cloudassembly.ManifestFile), `{"version": "54.0.0", "artifacts": {}}`)
		return outdir, nil
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFromBuilder(t *testing.T) {
	var c call
	io, _ := newHelper()
	a, err := FromBuilder(t.Context(), io, BuilderOptions{
		Build: emptyBuild(t, &c),
		ReadContext: func(context.Context) (map[string]jsontext.Value, error) {
			return map[string]jsontext.Value{"stored": jsontext.Value(`{"n": 1}`), "aws:cdk:enable-path-metadata": jsontext.Value(`"overridden"`)}, nil
		},
		Synth: SynthOptions{Debug: true, BundlingStacks: []string{"A*"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(c.outdir) || a.Dir != c.outdir {
		t.Errorf("built into %q, loaded %q", c.outdir, a.Dir)
	}
	if !errors.Is(c.readErr, cdkerr.ErrLock) {
		t.Errorf("the output directory was not write-locked during the build: %v", c.readErr)
	}

	// The context is the store's with the settings' over it, decoded.
	if v, ok := c.context["stored"].(map[string]any); !ok || v["n"] != float64(1) {
		t.Errorf("context[stored] = %#v", c.context["stored"])
	}
	if c.context["aws:cdk:enable-path-metadata"] != true {
		t.Errorf("the settings did not override the store: %#v", c.context["aws:cdk:enable-path-metadata"])
	}
	if v, ok := c.context["aws:cdk:bundling-stacks"].([]any); !ok || len(v) != 1 || v[0] != "A*" {
		t.Errorf("context[aws:cdk:bundling-stacks] = %#v", c.context["aws:cdk:bundling-stacks"])
	}

	// The environment is the toolkit's variables and the settings', and nothing of the process's.
	for k, want := range map[string]string{envOutdir: c.outdir, envAssemblyVersion: cloudassembly.SchemaVersion, "CDK_DEBUG": "true", "JSII_HOST_STACK_TRACES": "1"} {
		if c.env[k] != want {
			t.Errorf("env[%s] = %q, want %q", k, c.env[k], want)
		}
	}
	for _, k := range []string{"PATH", envContext, envErrorFile, envToolkitVersion} {
		if _, ok := c.env[k]; ok != (k == envToolkitVersion) {
			t.Errorf("env has %s = %v", k, ok)
		}
	}

	wantReadLocked(t, a.Dir)
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(c.outdir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Close left the temporary output directory: %v", err)
	}
}

func TestFromBuilderOutdir(t *testing.T) {
	for _, dispose := range []bool{false, true} {
		outdir := filepath.Join(t.TempDir(), "cdk.out")
		var c call
		io, _ := newHelper()
		a, err := FromBuilder(t.Context(), io, BuilderOptions{Build: emptyBuild(t, &c), Outdir: outdir, DisposeOutdir: dispose})
		if err != nil {
			t.Fatal(err)
		}
		if c.outdir != outdir {
			t.Errorf("built into %q, want %q", c.outdir, outdir)
		}
		a.Close()
		if _, err := os.Stat(outdir); (err == nil) == dispose {
			t.Errorf("DisposeOutdir = %v: after Close, stat error = %v", dispose, err)
		}
	}
}

// The build may write the assembly somewhere other than the output directory; the lock and Close still apply to the output directory.
func TestFromBuilderOtherDirectory(t *testing.T) {
	other := t.TempDir()
	writeTestFile(t, filepath.Join(other, cloudassembly.ManifestFile), `{"version": "54.0.0", "artifacts": {}}`)
	var outdir string
	io, _ := newHelper()
	a, err := FromBuilder(t.Context(), io, BuilderOptions{Build: func(_ context.Context, o string, _ map[string]any, _ map[string]string) (string, error) {
		outdir = o
		return other, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if a.Dir != other {
		t.Errorf("loaded %q, want %q", a.Dir, other)
	}
	wantReadLocked(t, outdir)
	a.Close()
	if _, err := os.Stat(other); err != nil {
		t.Errorf("Close removed the assembly's directory: %v", err)
	}
	if _, err := os.Stat(outdir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Close left the temporary output directory: %v", err)
	}
}

func TestFromBuilderErrors(t *testing.T) {
	toolkitErr := &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: "from the builder"}
	plainErr := errors.New("plain")
	for _, buildErr := range []error{toolkitErr, plainErr} {
		var outdir string
		io, _ := newHelper()
		_, err := FromBuilder(t.Context(), io, BuilderOptions{Build: func(_ context.Context, o string, _ map[string]any, _ map[string]string) (string, error) {
			outdir = o
			return "", buildErr
		}})
		switch buildErr {
		case toolkitErr:
			if err != toolkitErr {
				t.Errorf("error = %v, want the builder's own", err)
			}
		case plainErr:
			if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Kind != cdkerr.KindAssembly || e.Code != "AssemblyError" || !errors.Is(err, plainErr) {
				t.Errorf("error = %v, want an AssemblyError wrapping the builder's", err)
			}
		}
		if _, err := os.Stat(outdir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a failed build left the temporary output directory: %v", err)
		}
	}

	// A failed build into a given directory releases the lock and leaves the directory.
	outdir := t.TempDir()
	io, _ := newHelper()
	if _, err := FromBuilder(t.Context(), io, BuilderOptions{Outdir: outdir, Build: func(context.Context, string, map[string]any, map[string]string) (string, error) {
		return "", plainErr
	}}); err == nil {
		t.Fatal("the build failed, and FromBuilder did not")
	}
	wantUnlocked(t, outdir)

	// A failure to load releases the lock.
	if _, err := FromBuilder(t.Context(), io, BuilderOptions{Outdir: outdir, Build: func(_ context.Context, o string, _ map[string]any, _ map[string]string) (string, error) {
		return o, nil
	}}); !errors.Is(err, cdkerr.ErrAssembly) {
		t.Errorf("no manifest: error = %v", err)
	}
	wantUnlocked(t, outdir)
}

// From upstream's fromAssemblyBuilder abort tests: a build runs in process, so it is the build's job to watch ctx, and FromBuilder guarantees only the outcome.
func TestFromBuilderCancel(t *testing.T) {
	// A build that ignores the cancellation and returns normally still fails, removing a temporary directory.
	ctx, cancel := context.WithCancel(t.Context())
	var c call
	build := emptyBuild(t, &c)
	io, _ := newHelper()
	_, err := FromBuilder(ctx, io, BuilderOptions{Build: func(ctx context.Context, o string, cx map[string]any, env map[string]string) (string, error) {
		cancel()
		return build(ctx, o, cx, env)
	}})
	if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Kind != cdkerr.KindAssembly || e.Code != "AssemblyError" || !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want an AssemblyError wrapping context.Canceled", err)
	}
	if _, err := os.Stat(c.outdir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a cancelled build left the temporary output directory: %v", err)
	}

	// A given directory is left unlocked.
	ctx, cancel = context.WithCancel(t.Context())
	outdir := t.TempDir()
	if _, err := FromBuilder(ctx, io, BuilderOptions{Outdir: outdir, Build: func(ctx context.Context, o string, cx map[string]any, env map[string]string) (string, error) {
		cancel()
		return build(ctx, o, cx, env)
	}}); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want one wrapping context.Canceled", err)
	}
	wantUnlocked(t, outdir)

	// The build is handed the context, so that it can stop.
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	type key struct{}
	ctx = context.WithValue(ctx, key{}, "mine")
	var seen any
	a, err := FromBuilder(ctx, io, BuilderOptions{Build: func(ctx context.Context, o string, cx map[string]any, env map[string]string) (string, error) {
		seen = ctx.Value(key{})
		return build(ctx, o, cx, env)
	}})
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	if seen != "mine" {
		t.Errorf("the build saw %v, want the caller's context", seen)
	}

	// The build's own failure is still the error, an AssemblyError wrapping it, when the context is cancelled too.
	ctx, cancel = context.WithCancel(t.Context())
	wild := errors.New("a wild error appeared")
	_, err = FromBuilder(ctx, io, BuilderOptions{Build: func(context.Context, string, map[string]any, map[string]string) (string, error) {
		cancel()
		return "", wild
	}})
	if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Code != "AssemblyError" || e.Msg != "assembly builder failed" || !errors.Is(err, wild) {
		t.Errorf("error = %v, want the builder's failure", err)
	}
}
