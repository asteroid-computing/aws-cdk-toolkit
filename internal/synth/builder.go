// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package synth

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/lock"
)

// BuildFunc synthesizes an app in process into outdir, with context and the environment variables in env, and returns the directory it wrote the assembly to.
type BuildFunc func(ctx context.Context, outdir string, context map[string]any, env map[string]string) (string, error)

// BuilderOptions are the options for [FromBuilder].
type BuilderOptions struct {
	// Build synthesizes the app.
	Build BuildFunc

	// Outdir is the directory the app synthesizes into; empty means a new temporary directory, which is removed when the assembly is closed or the build fails.
	Outdir string

	// DisposeOutdir removes Outdir when the assembly is closed.
	DisposeOutdir bool

	// ReadContext returns the stored context, which the synthesis settings' context overrides.
	ReadContext func(ctx context.Context) (map[string]jsontext.Value, error)

	// DefaultEnv holds CDK_DEFAULT_REGION and CDK_DEFAULT_ACCOUNT, which the build receives with the toolkit's other variables.
	DefaultEnv map[string]string

	Synth SynthOptions

	SkipVersionCheck bool
}

// FromBuilder calls opts.Build to synthesize an app in process, under a write lock on its output directory, and loads the result under a read lock: one round of upstream's fromAssemblyBuilder.
//
// Unlike upstream, it never sets the process's environment variables, which other goroutines share: the build receives the output directory, context and environment variables as arguments, and must pass them to the app itself.
// A temporary output directory is always removed when the assembly is closed, where upstream's caller can ask to keep it; here a caller that wants to keep the directory names one.
//
// A [cdkerr.Error] from the build is returned as it is; any other error is wrapped in one of Kind [cdkerr.KindAssembly] and Code "AssemblyError".
// A build that returns successfully once ctx is done fails too, as upstream's fails once the abort signal has fired: the build runs in process, so it can't be stopped, and must watch ctx itself.
// Its error has the same Kind and Code, wrapping ctx.Err(), the shape of a cancelled synthesis under G.10-D2, where upstream rethrows a bare AbortError.
func FromBuilder(ctx context.Context, io *iohelper.Helper, opts BuilderOptions) (*Assembly, error) {
	outdir, temporary := opts.Outdir, opts.Outdir == ""
	var err error
	if temporary {
		outdir, err = tempOutdir()
	} else {
		outdir, err = filepath.Abs(outdir)
	}
	if err != nil {
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "OutputDirectoryCreateFailed", Msg: "could not create output directory", Err: err}
	}
	w, err := lock.Write(outdir)
	if err != nil {
		if temporary {
			os.RemoveAll(outdir)
		}
		return nil, err
	}
	a, err := build(ctx, io, opts, outdir, w)
	if err != nil {
		w.Release()
		if temporary {
			os.RemoveAll(outdir)
		}
		return nil, err
	}
	if temporary || opts.DisposeOutdir {
		a.remove = outdir
	}
	return a, nil
}

// tempOutdir creates a temporary output directory, under the real path of the temporary directory, as upstream does.
func tempOutdir() (string, error) {
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return "", err
	}
	return os.MkdirTemp(tmp, "cdk.out")
}

// build calls the build function into outdir, which w write-locks, and loads the result; on success w has become a read lock the assembly holds.
func build(ctx context.Context, io *iohelper.Helper, opts BuilderOptions, outdir string, w *lock.Lock) (*Assembly, error) {
	stored := map[string]jsontext.Value{}
	if opts.ReadContext != nil {
		var err error
		if stored, err = opts.ReadContext(ctx); err != nil {
			return nil, err
		}
	}
	encoded := maps.Clone(stored)
	if encoded == nil {
		encoded = map[string]jsontext.Value{}
	}
	maps.Copy(encoded, opts.Synth.context())
	if err := io.Debugf(ctx, "context: %s", encodeContext(encoded)); err != nil {
		return nil, err
	}
	fullContext := make(map[string]any, len(encoded))
	for k, v := range encoded {
		var x any
		if err := json.Unmarshal(v, &x); err != nil {
			return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("decoding the context value %q", k), Err: err}
		}
		fullContext[k] = x
	}

	env := maps.Clone(opts.DefaultEnv)
	if env == nil {
		env = map[string]string{}
	}
	toolkitEnv := versionEnv(outdir)
	if err := notifyEnv(ctx, io, outdir, toolkitEnv); err != nil {
		return nil, err
	}
	maps.Copy(env, toolkitEnv)
	opts.Synth.env(env)

	dir, err := opts.Build(ctx, outdir, fullContext, env)
	if err != nil {
		if _, ok := errors.AsType[*cdkerr.Error](err); ok {
			return nil, err
		}
		return nil, &cdkerr.Error{Kind: cdkerr.KindAssembly, Code: "AssemblyError", Msg: "assembly builder failed", Err: err}
	}
	// A build that ignored the cancellation still fails, as upstream's fails when the signal fired, with G.10-D2's AssemblyError rather than upstream's bare AbortError.
	if ctx.Err() != nil {
		return nil, &cdkerr.Error{Kind: cdkerr.KindAssembly, Code: "AssemblyError", Msg: "synthesis was cancelled", Err: ctx.Err()}
	}

	r, err := w.ToRead()
	if err != nil {
		return nil, err
	}
	return load(ctx, io, dir, r, cloudassembly.LoadOptions{SkipVersionCheck: opts.SkipVersionCheck})
}
