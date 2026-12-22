// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/contextprovider"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/jsonjs"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/synth"
)

// Source produces the cloud assembly an action works on: upstream's ICloudAssemblySource.
// Make one with [FromAssemblyDirectory], [FromCdkApp], [FromCdkAppDirectory] or [FromAssemblyBuilder]; the [*Assembly] that [Toolkit.Synth] returns is one too.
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

	// BundlingStacks are patterns for the stacks whose assets are bundled; empty means every stack, where upstream's empty list means none.
	BundlingStacks []string
}

func (o AppSynthOptions) internal() synth.SynthOptions {
	s := synth.SynthOptions(o)
	if len(s.BundlingStacks) == 0 {
		s.BundlingStacks = nil
	}
	return s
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

// SynthOverrides are synthesis settings that override those of an app directory's cdk.json, as the CDK CLI's command line overrides them: upstream's AppSynthOptions, as fromCdkAppDirectory applies them.
// A nil field leaves cdk.json's setting in place, or, when cdk.json has none, the default.
type SynthOverrides struct {
	// Debug overrides cdk.json's "debugApp"; true sets CDK_DEBUG, as [AppSynthOptions].Debug does.
	Debug *bool

	// PathMetadata overrides cdk.json's "pathMetadata": whether the templates hold each resource's aws:cdk:path metadata.
	PathMetadata *bool

	// VersionReporting overrides cdk.json's "versionReporting": whether the app reports the library versions it uses.
	VersionReporting *bool

	// AssetMetadata overrides cdk.json's "assetMetadata": whether resources that use assets get aws:asset:* metadata.
	AssetMetadata *bool

	// AssetStaging overrides cdk.json's "staging": whether assets are copied into the output directory.
	AssetStaging *bool

	// Validation overrides cdk.json's "validation": false sets CDK_VALIDATION=false, so the app skips its own validation of the stacks.
	Validation *bool

	// BundlingStacks overrides cdk.json's "bundlingStacks", the patterns for the stacks whose assets are bundled.
	// Nil leaves cdk.json's; an empty, non-nil slice bundles no stack's assets.
	BundlingStacks []string
}

// CdkAppDirectoryOptions are the options for [FromCdkAppDirectory].
// The zero value is upstream's default.
type CdkAppDirectoryOptions struct {
	// Env holds environment variables to set for the app, on top of the process's own, as [CdkAppOptions].Env does.
	Env map[string]string

	// UnsetEnv names environment variables of the process's that the app must not see.
	UnsetEnv []string

	// UserFile is the user's own settings file, such as ~/.cdk.json, whose "context" member applies under the app's, as [AppContextOptions].UserFile does.
	// Its settings other than context are not read, as upstream reads none.
	UserFile string

	// DisableLookups fails a synthesis that needs context the app's context lacks, rather than looking it up and synthesizing again.
	DisableLookups bool

	// DisableDefaultEnvironment leaves out CDK_DEFAULT_REGION and CDK_DEFAULT_ACCOUNT, as [CdkAppOptions].DisableDefaultEnvironment does.
	DisableDefaultEnvironment bool

	// SkipVersionCheck loads an assembly whose schema version is newer than this module reads.
	SkipVersionCheck bool

	Synth SynthOverrides
}

// FromCdkAppDirectory returns a source that synthesizes the CDK app in dir as the CDK CLI does, from its cdk.json: upstream's fromCdkAppDirectory.
//
// Each time it produces, it reads dir/cdk.json, runs its "app" command in dir as [FromCdkApp] runs one, and synthesizes into dir/cdk.out, or into cdk.json's "output", relative to dir, which is kept when the assembly is closed.
// The app's context is [AppContext](dir), which saves the values lookups find to dir/cdk.context.json.
// Its synthesis settings are cdk.json's "pathMetadata", "assetMetadata", "versionReporting", "staging", "bundlingStacks", "debugApp" and "validation", with the CLI's defaults where cdk.json has none, and with opts.Synth's over them.
// cdk.json's "build" command is not run, as upstream doesn't run it; a caller whose app needs building builds it first.
//
// Producing the assembly fails with a [cdkerr.Error] of Kind [cdkerr.KindToolkit] and Code "CdkJsonMissing" when dir has no cdk.json, "CdkJsonInvalid" when it can't be read or parsed or a setting has the wrong type, and "CdkJsonIncomplete" when it has no "app", and with the errors of [FromCdkApp] otherwise.
func FromCdkAppDirectory(dir string, opts CdkAppDirectoryOptions) Source {
	return appDirectorySource{dir: dir, opts: opts}
}

type appDirectorySource struct {
	dir  string
	opts CdkAppDirectoryOptions
}

func (s appDirectorySource) produce(ctx context.Context, sv services) (*Assembly, error) {
	cfg, err := readCdkJSON(s.dir, s.opts.Synth)
	if err != nil {
		return nil, err
	}
	store := AppContext(s.dir, AppContextOptions{UserFile: s.opts.UserFile})
	defaultEnv, err := appEnv(ctx, sv, s.opts.DisableDefaultEnvironment)
	if err != nil {
		return nil, err
	}
	produce := func(ctx context.Context) (*synth.Assembly, error) {
		return synth.FromApp(ctx, sv.io, synth.AppOptions{
			App:              cfg.app,
			WorkingDir:       s.dir,
			Outdir:           cfg.outdir,
			DefaultEnv:       defaultEnv,
			Env:              s.opts.Env,
			UnsetEnv:         s.opts.UnsetEnv,
			ReadContext:      store.Read,
			Synth:            cfg.synth,
			SkipVersionCheck: s.opts.SkipVersionCheck,
		})
	}
	a, err := synth.WithLookups(ctx, sv.io, produce, lookupOptions(sv, store, s.opts.DisableLookups))
	if err != nil {
		return nil, err
	}
	return newAssembly(a), nil
}

// cdkJSON is what an app directory's cdk.json says about synthesizing the app.
type cdkJSON struct {
	app    string
	outdir string
	synth  synth.SynthOptions
}

// readCdkJSON reads dir/cdk.json, with overrides over its synthesis settings, as upstream's fromCdkAppDirectory reads it.
func readCdkJSON(dir string, overrides SynthOverrides) (cdkJSON, error) {
	file := filepath.Join(dir, "cdk.json")
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return cdkJSON{}, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "CdkJsonMissing", Msg: "cdk.json not found at " + file, Err: err}
	}
	if err != nil {
		return cdkJSON{}, cdkJSONInvalid("error reading "+file, err)
	}
	// A file that holds JSON but not an object has no settings, as JavaScript reads a member of such a value.
	settings := &jsonjs.Object{}
	if v := jsontext.Value(b); v.Kind() == '{' || !v.IsValid(jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true)) {
		if settings, err = jsonjs.ParseObject(b); err != nil {
			return cdkJSON{}, cdkJSONInvalid("error reading "+file, err)
		}
	}
	get := func(key string, into any) (bool, error) {
		v, ok := settings.Get(key)
		if !ok || v.Kind() == 'n' {
			return false, nil
		}
		if err := json.Unmarshal(v, into); err != nil {
			return false, cdkJSONInvalid(fmt.Sprintf("%q in %s has the wrong type", key, file), err)
		}
		return true, nil
	}
	truthy := func(key string) (value, set bool) {
		v, ok := settings.Get(key)
		if !ok || v.Kind() == 'n' {
			return false, false
		}
		return jsonjs.Truthy(v), true
	}
	enabled := func(key string, override *bool) bool {
		if override != nil {
			return *override
		}
		if v, set := truthy(key); set {
			return v
		}
		return true
	}

	var cfg cdkJSON
	if v, _ := truthy("app"); !v {
		return cdkJSON{}, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "CdkJsonIncomplete", Msg: fmt.Sprintf(`missing "app" field in %s`, file)}
	}
	if _, err := get("app", &cfg.app); err != nil {
		return cdkJSON{}, err
	}
	output := "cdk.out"
	if _, err := get("output", &output); err != nil {
		return cdkJSON{}, err
	}
	cfg.outdir = output
	// A path that starts with a separator is rooted, as path.resolve takes it, though on Windows filepath.IsAbs also wants a drive.
	if !filepath.IsAbs(output) && !(output != "" && os.IsPathSeparator(output[0])) {
		cfg.outdir = filepath.Join(dir, output)
	}

	cfg.synth = synth.SynthOptions{
		DisablePathMetadata:     !enabled("pathMetadata", overrides.PathMetadata),
		DisableVersionReporting: !enabled("versionReporting", overrides.VersionReporting),
		DisableAssetMetadata:    !enabled("assetMetadata", overrides.AssetMetadata),
		DisableAssetStaging:     !enabled("staging", overrides.AssetStaging),
		BundlingStacks:          overrides.BundlingStacks,
	}
	cfg.synth.Debug, _ = truthy("debugApp")
	if overrides.Debug != nil {
		cfg.synth.Debug = *overrides.Debug
	}
	// Only an explicit false turns validation off, so a setting of any other value leaves it on.
	if v, ok := settings.Get("validation"); ok && v.Kind() == 'f' {
		cfg.synth.DisableValidation = true
	}
	if overrides.Validation != nil {
		cfg.synth.DisableValidation = !*overrides.Validation
	}
	if overrides.BundlingStacks == nil {
		var patterns []*string
		set, err := get("bundlingStacks", &patterns)
		if err != nil {
			return cdkJSON{}, err
		}
		if set {
			stacks := make([]string, len(patterns))
			for i, p := range patterns {
				if p == nil {
					return cdkJSON{}, cdkJSONInvalid(fmt.Sprintf("%q in %s has the wrong type", "bundlingStacks", file), errors.New("a pattern is null"))
				}
				stacks[i] = *p
			}
			cfg.synth.BundlingStacks = stacks
		}
	}
	return cfg, nil
}

func cdkJSONInvalid(msg string, err error) error {
	return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "CdkJsonInvalid", Msg: msg, Err: err}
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
