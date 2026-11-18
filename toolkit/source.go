// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/contextprovider"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/synth"
)

// Source produces the cloud assembly an action works on: upstream's ICloudAssemblySource.
// Make one with [FromAssemblyDirectory], [FromCdkApp] or [FromAssemblyBuilder]; the [*Assembly] that [Toolkit.Synth] returns is one too.
//
// Its one method is unexported, so code outside this package cannot implement it; a source of one's own is a builder.
type Source interface {
	produce(ctx context.Context, s services) (*Assembly, error)
}

// services are what a source needs from the toolkit to produce an assembly.
type services struct {
	io *iohelper.Helper

	// providers look up missing context.
	providers contextprovider.Options

	// aws returns the toolkit's AWS access, which gives apps their default environment, building it on first use; nil means none.
	aws func(ctx context.Context) (*awsauth.Provider, error)
}

// Assembly is a cloud assembly a [Source] produced, which [Toolkit.Synth] returns: upstream's CachedCloudAssembly.
// It holds a read lock on its directory, so that nothing synthesizes into the directory while it is in use, until Close.
//
// An Assembly is itself a Source, so other actions can work on what Synth produced without synthesizing again.
// Those actions borrow it: they never close it, and closing it while one is using it is a bug in the caller.
// An action given an Assembly that is already closed fails.
type Assembly struct {
	*cloudassembly.Assembly

	a      *synth.Assembly // nil for a borrowed view, whose Close does nothing
	closed atomic.Bool
}

func newAssembly(a *synth.Assembly) *Assembly {
	return &Assembly{Assembly: a.Assembly, a: a}
}

// Close releases the assembly's lock, and removes its directory if it was a temporary one.
// Closing again does nothing.
func (a *Assembly) Close() error {
	if a.a == nil {
		return nil
	}
	a.closed.Store(true)
	return a.a.Close()
}

// produce lends a view of the assembly whose Close does nothing, as upstream's BorrowedAssembly.
func (a *Assembly) produce(context.Context, services) (*Assembly, error) {
	if a.closed.Load() {
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("the cloud assembly in %s is closed", a.Dir)}
	}
	return &Assembly{Assembly: a.Assembly}, nil
}

// AssemblyDirectoryOptions are the options for [FromAssemblyDirectory].
// The zero value is upstream's default.
type AssemblyDirectoryOptions struct {
	// SkipVersionCheck loads an assembly whose schema version is newer than this module reads, which it may then not fully understand.
	SkipVersionCheck bool

	// AllowMissingContext accepts an assembly whose manifest still lists missing context, which would otherwise fail.
	AllowMissingContext bool
}

// FromAssemblyDirectory returns a source that reads the cloud assembly already in dir, such as a cdk.out, without synthesizing: upstream's fromAssemblyDirectory.
// It runs no lookups and needs no Node.
//
// Producing the assembly fails with a [cdkerr.Error] of Kind [cdkerr.KindLock] if something is synthesizing into dir, of Code [cdkerr.CodeAssemblyVersionMismatch] if the assembly is newer than this module reads, and of Kind [cdkerr.KindAssembly] if it cannot be loaded or still lists missing context.
func FromAssemblyDirectory(dir string, opts AssemblyDirectoryOptions) Source {
	return directorySource{dir: dir, opts: opts}
}

type directorySource struct {
	dir  string
	opts AssemblyDirectoryOptions
}

func (s directorySource) produce(ctx context.Context, sv services) (*Assembly, error) {
	a, err := synth.FromDirectory(ctx, sv.io, s.dir, synth.DirectoryOptions{SkipVersionCheck: s.opts.SkipVersionCheck, AllowMissingContext: s.opts.AllowMissingContext})
	if err != nil {
		return nil, err
	}
	return newAssembly(a), nil
}

// AppSynthOptions are the settings an app is synthesized with, which reach it through context and environment variables: upstream's AppSynthOptions.
// The zero value is upstream's default.
type AppSynthOptions struct {
	// Debug sets CDK_DEBUG, so the app records more, such as the stack traces that created tokens, and runs slower.
	// It also sets JSII_HOST_STACK_TRACES=1, unless the app's environment sets it already.
	Debug bool

	// DisablePathMetadata leaves out the aws:cdk:path metadata of each resource in the templates.
	DisablePathMetadata bool

	// DisableVersionReporting turns off the reporting of the library versions an app uses.
	DisableVersionReporting bool

	// DisableAssetMetadata leaves out the aws:asset:* metadata of resources that use assets.
	DisableAssetMetadata bool

	// DisableAssetStaging turns off copying assets into the output directory; their metadata then holds absolute paths.
	DisableAssetStaging bool

	// DisableValidation sets CDK_VALIDATION=false, so the app skips its own validation of the stacks.
	DisableValidation bool

	// BundlingStacks are patterns for the stacks whose assets are bundled; empty means every stack.
	BundlingStacks []string
}

func (o AppSynthOptions) internal() synth.SynthOptions {
	return synth.SynthOptions(o)
}

// CdkAppOptions are the options for [FromCdkApp].
// The zero value is upstream's default.
type CdkAppOptions struct {
	// WorkingDir is the app's directory, which it runs in; empty means the process's directory.
	WorkingDir string

	// Outdir is the directory the app synthesizes into; empty means WorkingDir/cdk.out.
	// A relative Outdir is relative to the process's directory, as upstream resolves it.
	Outdir string

	// DisposeOutdir removes Outdir when the assembly is closed.
	DisposeOutdir bool

	// Env holds environment variables to set for the app.
	// The app also inherits the process's environment, which it needs for PATH, HOME and AWS credentials; ADR 0001 names this as one of the two places the toolkit reads process globals, with AWS credential resolution.
	// Env overrides the CDK_DEFAULT_REGION and CDK_DEFAULT_ACCOUNT the toolkit sets.
	Env map[string]string

	// UnsetEnv names environment variables of the process's that the app must not see.
	UnsetEnv []string

	// ContextStore holds the app's context; nil means AppContext(WorkingDir), as the CLI keeps it.
	ContextStore ContextStore

	// DisableLookups fails a synthesis that needs context the store lacks, rather than looking it up and synthesizing again.
	DisableLookups bool

	// DisableDefaultEnvironment leaves out CDK_DEFAULT_REGION and CDK_DEFAULT_ACCOUNT, which otherwise give the app the default region and account of the toolkit's AWS access, and saves the STS call that finds the account: upstream's resolveDefaultEnvironment false.
	DisableDefaultEnvironment bool

	// SkipVersionCheck loads an assembly whose schema version is newer than this module reads.
	SkipVersionCheck bool

	Synth AppSynthOptions
}

// FromCdkApp returns a source that synthesizes the CDK app the command app runs, such as "go run ." or cdk.json's "app": upstream's fromCdkApp.
//
// The command runs in a shell, /bin/sh or cmd.exe, in opts.WorkingDir.
// If app, or its first word, names a file there, the file is quoted for the shell, and a JavaScript file that is not executable is run with node.
//
// The app receives its context and output directory through the environment variables aws-cdk-lib reads; context too large for the environment goes to a temporary file.
// While the app reports context missing, the toolkit looks it up, saves it in the context store, and runs the app again, unless opts.DisableLookups is set.
// Each line of its output is sent to the host as it comes, standard output as CDK_ASSEMBLY_I1001 and standard error as CDK_ASSEMBLY_E1002.
// Cancelling the context kills the app and everything it started.
//
// Producing the assembly fails with a [cdkerr.Error] of Kind [cdkerr.KindAssembly] and Code "AssemblyError" when the app cannot be run or fails, with the app's error code, if it wrote one, as its SynthesisCode, and with the other errors of [FromAssemblyDirectory] when the result cannot be loaded.
func FromCdkApp(app string, opts CdkAppOptions) Source {
	return appSource{app: app, opts: opts}
}

type appSource struct {
	app  string
	opts CdkAppOptions
}

func (s appSource) produce(ctx context.Context, sv services) (*Assembly, error) {
	store := s.opts.ContextStore
	if store == nil {
		store = AppContext(s.opts.WorkingDir, AppContextOptions{})
	}
	defaultEnv, err := appEnv(ctx, sv, s.opts.DisableDefaultEnvironment)
	if err != nil {
		return nil, err
	}
	produce := func(ctx context.Context) (*synth.Assembly, error) {
		return synth.FromApp(ctx, sv.io, synth.AppOptions{
			App:              s.app,
			WorkingDir:       s.opts.WorkingDir,
			Outdir:           s.opts.Outdir,
			DisposeOutdir:    s.opts.DisposeOutdir,
			DefaultEnv:       defaultEnv,
			Env:              s.opts.Env,
			UnsetEnv:         s.opts.UnsetEnv,
			ReadContext:      store.Read,
			Synth:            s.opts.Synth.internal(),
			SkipVersionCheck: s.opts.SkipVersionCheck,
		})
	}
	a, err := synth.WithLookups(ctx, sv.io, produce, lookupOptions(sv, store, s.opts.DisableLookups))
	if err != nil {
		return nil, err
	}
	return newAssembly(a), nil
}

// AssemblyBuilder synthesizes a CDK app in process, as an aws-cdk-go app does with awscdk.NewApp and App.Synth, and returns the directory it wrote the cloud assembly to.
//
// It must pass p.Outdir and p.Context to the app, as awscdk.AppProps's Outdir and Context, because the toolkit does not set them in the process's environment.
// A [cdkerr.Error] it returns is passed on as it is; any other error is wrapped in one of Kind [cdkerr.KindAssembly] and Code "AssemblyError".
// It runs in process, so the toolkit can't stop it: it should watch ctx and return early once ctx is done, as upstream's builder watches its abort signal.
// One that returns successfully once ctx is done fails all the same, as upstream's does, with an error of Kind [cdkerr.KindAssembly] and Code "AssemblyError" wrapping ctx.Err(), the shape of a cancelled synthesis under G.10-D2, where upstream rethrows a bare AbortError.
// It isn't called for a round of synthesis that would start once ctx is done; producing then fails with the bare ctx.Err().
type AssemblyBuilder func(ctx context.Context, p BuilderProps) (dir string, err error)

// BuilderProps are what an [AssemblyBuilder] synthesizes with: upstream's AssemblyBuilderProps.
type BuilderProps struct {
	// Outdir is the directory to synthesize into, which the toolkit holds a write lock on.
	Outdir string

	// Context is the app's context: the context store's, with the synthesis settings' over it.
	Context map[string]any

	// Env holds the environment variables a CDK app run by a toolkit would see on top of the process's own, such as CDK_OUTDIR and those the synthesis settings call for.
	Env map[string]string
}

// AssemblyBuilderOptions are the options for [FromAssemblyBuilder].
// The zero value is upstream's default.
type AssemblyBuilderOptions struct {
	// Outdir is the directory the builder synthesizes into; empty means a new temporary directory, which is removed when the assembly is closed.
	Outdir string

	// DisposeOutdir removes Outdir when the assembly is closed.
	DisposeOutdir bool

	// ContextStore holds the app's context; nil means a MemoryContext of the source's own, which starts empty and keeps the values lookups find for as long as the source is used.
	ContextStore ContextStore

	// DisableLookups fails a synthesis that needs context the store lacks, rather than looking it up and building again.
	DisableLookups bool

	// DisableDefaultEnvironment leaves CDK_DEFAULT_REGION and CDK_DEFAULT_ACCOUNT out of [BuilderProps].Env, and saves the STS call that finds the account: upstream's resolveDefaultEnvironment false.
	DisableDefaultEnvironment bool

	// SkipVersionCheck loads an assembly whose schema version is newer than this module reads.
	SkipVersionCheck bool

	Synth AppSynthOptions
}

// FromAssemblyBuilder returns a source that synthesizes an app in process by calling builder: upstream's fromAssemblyBuilder.
// An aws-cdk-go builder still needs Node, which aws-cdk-go runs aws-cdk-lib in through jsii.
//
// Unlike upstream, it never sets the process's environment variables, which other goroutines share, so builders may run concurrently; upstream's clobberEnv is always false.
// While the assembly reports context missing, the toolkit looks it up, saves it in the context store, and calls the builder again, unless opts.DisableLookups is set.
//
// Producing the assembly fails with the builder's error, wrapped as [AssemblyBuilder] describes, or with the errors of [FromAssemblyDirectory] when the result cannot be loaded.
func FromAssemblyBuilder(builder AssemblyBuilder, opts AssemblyBuilderOptions) Source {
	if opts.ContextStore == nil {
		opts.ContextStore = MemoryContext(nil)
	}
	return builderSource{builder: builder, opts: opts}
}

type builderSource struct {
	builder AssemblyBuilder
	opts    AssemblyBuilderOptions
}

func (s builderSource) produce(ctx context.Context, sv services) (*Assembly, error) {
	store := s.opts.ContextStore
	defaultEnv, err := appEnv(ctx, sv, s.opts.DisableDefaultEnvironment)
	if err != nil {
		return nil, err
	}
	build := func(ctx context.Context, outdir string, context map[string]any, env map[string]string) (string, error) {
		return s.builder(ctx, BuilderProps{Outdir: outdir, Context: context, Env: env})
	}
	produce := func(ctx context.Context) (*synth.Assembly, error) {
		return synth.FromBuilder(ctx, sv.io, synth.BuilderOptions{
			Build:            build,
			Outdir:           s.opts.Outdir,
			DisposeOutdir:    s.opts.DisposeOutdir,
			DefaultEnv:       defaultEnv,
			ReadContext:      store.Read,
			Synth:            s.opts.Synth.internal(),
			SkipVersionCheck: s.opts.SkipVersionCheck,
		})
	}
	a, err := synth.WithLookups(ctx, sv.io, produce, lookupOptions(sv, store, s.opts.DisableLookups))
	if err != nil {
		return nil, err
	}
	return newAssembly(a), nil
}

// lookupOptions returns the options for the lookup loop around a source that synthesizes into store.
func lookupOptions(sv services, store ContextStore, disable bool) synth.LookupOptions {
	return synth.LookupOptions{
		DisableLookups: disable,
		UpdateContext: func(ctx context.Context, updates []contextprovider.Update) error {
			u := make([]ContextUpdate, len(updates))
			for i, v := range updates {
				u[i] = ContextUpdate{Key: v.Key, Value: v.Value}
			}
			return store.Update(ctx, u)
		},
		Providers: sv.providers,
	}
}

// appEnv returns the default environment an app gets from the toolkit's AWS access, unless disabled.
func appEnv(ctx context.Context, sv services, disable bool) (map[string]string, error) {
	if disable || sv.aws == nil {
		return nil, nil
	}
	p, err := sv.aws(ctx)
	if err != nil {
		return nil, err
	}
	return p.AppEnv(ctx)
}
