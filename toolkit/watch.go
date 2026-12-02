// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	awsmiddleware "github.com/aws/aws-sdk-go-v2/aws/middleware"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/logsmonitor"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/watch"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// WatchFileOptions say which files a watch action observes: upstream's WatchFileOptions.
// The zero value observes every file under the process's working directory but the default excludes.
type WatchFileOptions struct {
	// Include are glob patterns of the files to observe, relative to WatchDir; empty means every file, "**".
	Include []string

	// Exclude are glob patterns of the files and directories to ignore, relative to WatchDir, in place of the default excludes; empty means the defaults.
	// The defaults name files that are seldom an app's source in any language CDK supports, such as README.md, cdk*.json, package*.json, go.mod, go.sum and **/*test.go, and they may change from one release to the next, as upstream's do.
	// Whatever Exclude says, the assembly's output directory, when it is under WatchDir, files and directories whose names start with ".", and node_modules directories are ignored.
	Exclude []string

	// NoDefaultExcludes ignores none of the default excludes when Exclude is empty, as upstream's empty exclude list does.
	NoDefaultExcludes bool

	// WatchDir is the directory observed; empty means the process's working directory.
	WatchDir string
}

// WatchSynthOptions are the options for [Toolkit.WatchSynth].
type WatchSynthOptions struct {
	WatchFileOptions
	SynthOptions
}

// WatchValidateOptions are the options for [Toolkit.WatchValidate].
type WatchValidateOptions struct {
	WatchFileOptions
	ValidateOptions
}

// WatchDeployOptions are the options for [Toolkit.WatchDeploy]: upstream's WatchOptions, without reuseAssets.
// The zero value deploys every stack by a hotswap, without a fallback.
type WatchDeployOptions struct {
	WatchFileOptions

	// Stacks selects the stacks to deploy; the zero Selector selects every stack, those in nested assemblies included, with no expansion.
	Stacks cloudassembly.Selector

	// Method is how each stack is deployed, as [DeployOptions.Method] says; nil means a hotswap without a fallback, &HotswapDeployment{}.
	Method DeploymentMethod

	// RoleARN is the role CloudFormation deploys the stacks with, as [DeployOptions.RoleARN] says.
	RoleARN string

	// Force deploys a stack even when nothing changed: upstream's forceDeployment.
	Force bool

	// Rollback is whether a failed deployment rolls back.
	Rollback RollbackMode

	// OrphanFailedResourcesDuringRollback skips the resources that fail a rollback the deployment performs first, as [DeployOptions.OrphanFailedResourcesDuringRollback] says.
	OrphanFailedResourcesDuringRollback bool

	// ForceAssetPublishing publishes every file asset, even those whose destinations have them already: upstream's forceAssetPublishing.
	ForceAssetPublishing bool

	// Concurrency is how many stacks are deployed at once; zero means 1, and a negative value is refused.
	Concurrency int

	// Express deploys the stacks in CloudFormation's express mode.
	Express bool

	// StackEventPollingInterval is how long to wait between reads of a stack's events, and of its status; zero means each one's default.
	StackEventPollingInterval time.Duration

	// TraceLogs tails the CloudWatch Logs log groups of the stacks deployed while the watch waits for a change: upstream's traceLogs.
	TraceLogs bool
}

// watchExcludeDefaults are the files a watch ignores unless WatchFileOptions.Exclude says otherwise: upstream's WATCH_EXCLUDE_DEFAULTS.
var watchExcludeDefaults = []string{
	// CDK
	"README.md",
	"cdk*.json",
	// JavaScript
	"package*.json",
	"yarn.lock",
	"pnpm-lock.yaml",
	"bun.lockb",
	"bun.lock",
	"deno.lock",
	// TypeScript
	"tsconfig*.json",
	"**/*.d.ts",
	"test",
	// Python
	"requirements*.txt",
	"source.bat",
	"**/__init__.py",
	"**/__pycache__",
	"tests",
	// C# and F#
	"**/*.sln",
	"**/*.csproj",
	"**/*.fsproj",
	// Go
	"go.mod",
	"go.sum",
	"**/*test.go",
}

// WatchSynth produces the cloud assembly from src and reports it as [Toolkit.Synth] does, then does so again each time a file under the watch directory changes, until ctx is done: upstream's watchSynth.
// It never deploys.
//
// How it watches is the toolkit's Watch section; each synthesis's messages carry the synth action, and the loop's carry the watch action.
//
// It returns once ctx is done, after the synthesis in progress returns, with an error that satisfies errors.Is(err, ctx.Err()).
// Before it watches, it fails with the errors of src, and with a [cdkerr.Error] of Kind [cdkerr.KindToolkit] when a pattern uses an extglob, or the watch directory can't be watched.
// A host's error ends it with that error.
func (t *Toolkit) WatchSynth(ctx context.Context, src Source, opts WatchSynthOptions) error {
	return t.watch(ctx, src, opts.WatchFileOptions, watchAction{
		command:  "cdk synth",
		activity: "synthesis",
		run: func(ctx context.Context, initial *Assembly) (err error) {
			sv := t.servicesOn(markingHost{t.host}, iohost.ActionSynth)
			a := initial
			if a == nil {
				if a, err = synthAndMeasure(ctx, sv, src, opts.Stacks); err != nil {
					return err
				}
				defer func() {
					err = errors.Join(err, a.Close())
				}()
			}
			return t.reportSynth(ctx, sv.io, a, opts.SynthOptions)
		},
	})
}

// WatchValidate produces the cloud assembly from src and validates it as [Toolkit.Validate] does, online unless opts.Offline is set, then does so again each time a file under the watch directory changes, until ctx is done: upstream's watchValidate.
// It never deploys, though online validation creates and deletes a change set in each selected stack's account, as Validate's does.
//
// How it watches is the toolkit's Watch section; each validation's messages carry the validate action, and the loop's carry the watch action.
// Each validation's report is sent as CDK_TOOLKIT_I9600 or CDK_TOOLKIT_E9600, as Validate sends it; a report that concludes in failure is no failed run, and only an error of the validation itself is sent as an error message of the watch action.
//
// It returns once ctx is done, after the validation in progress returns, with an error that satisfies errors.Is(err, ctx.Err()).
// Before it watches, it fails with the errors of src, and with a [cdkerr.Error] of Kind [cdkerr.KindToolkit] when a pattern uses an extglob, or the watch directory can't be watched.
// A host's error ends it with that error.
func (t *Toolkit) WatchValidate(ctx context.Context, src Source, opts WatchValidateOptions) error {
	return t.watch(ctx, src, opts.WatchFileOptions, watchAction{
		command:  "cdk validate",
		activity: "validation",
		run: func(ctx context.Context, initial *Assembly) (err error) {
			sv := t.servicesOn(markingHost{t.host}, iohost.ActionValidate)
			a := initial
			if a == nil {
				if a, err = synthAndMeasure(ctx, sv, src, opts.Stacks); err != nil {
					return err
				}
				defer func() {
					err = errors.Join(err, a.Close())
				}()
			}
			_, err = t.validate(ctx, sv, a.Assembly, opts.ValidateOptions)
			return err
		},
	})
}

// WatchDeploy deploys the selected stacks of the cloud assembly src produces, as [Toolkit.Deploy] does, by a hotswap unless opts.Method says otherwise, then deploys them again each time a file under the watch directory changes, until ctx is done: upstream's watchDeploy.
//
// How it watches is the toolkit's Watch section.
// Each deployment's messages, and the loop's, carry the watch action; the first deploys the assembly produced when the watch starts, and each later one produces the assembly again, outside a synthesis span, and counts no synthesis time in its total, as upstream's do.
// A deployment that fails is sent as an error message of the watch action, with the deployment's error, which carries a failed stack's diagnosis, and the next change deploys again.
// Each stack's CloudFormation calls carry the user agent cdk-watch/hotswap-on, or cdk-watch/hotswap-off when the method isn't a hotswap.
//
// It returns once ctx is done, after the deployment in progress returns, with an error that satisfies errors.Is(err, ctx.Err()); a CloudFormation operation already started goes on, as the toolkit's Cancellation section says.
// Before it watches, it fails with the errors of src, with a [cdkerr.Error] of Kind [cdkerr.KindToolkit] when a pattern uses an extglob, the watch directory can't be watched, or an option is refused, as [Toolkit.Deploy] refuses it.
// A host's error ends it with that error.
func (t *Toolkit) WatchDeploy(ctx context.Context, src Source, opts WatchDeployOptions) error {
	if opts.Concurrency < 0 {
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("the deploy concurrency must not be negative, got %d", opts.Concurrency)}
	}
	method := opts.Method
	if method == nil {
		method = &HotswapDeployment{}
	}
	hotswap, isHotswap := method.(*HotswapDeployment)
	if isHotswap {
		if err := hotswap.ECS.validate(); err != nil {
			return err
		}
	}
	dopts := DeployOptions{
		Stacks:                              opts.Stacks,
		Method:                              method,
		RoleARN:                             opts.RoleARN,
		Force:                               opts.Force,
		Rollback:                            opts.Rollback,
		OrphanFailedResourcesDuringRollback: opts.OrphanFailedResourcesDuringRollback,
		ForceAssetPublishing:                opts.ForceAssetPublishing,
		Concurrency:                         opts.Concurrency,
		Express:                             opts.Express,
		StackEventPollingInterval:           opts.StackEventPollingInterval,
		TraceLogs:                           opts.TraceLogs,
	}
	extra := deployExtras{cfn: []func(*cloudformation.Options){watchUserAgent(isHotswap)}}
	action := watchAction{
		command:  "cdk deploy",
		activity: "deployment",
		run: func(ctx context.Context, initial *Assembly) (err error) {
			sv := t.servicesOn(markingHost{t.host}, iohost.ActionWatch)
			a := initial
			if a == nil {
				if a, err = src.produce(ctx, sv); err != nil {
					return err
				}
				defer func() {
					err = errors.Join(err, a.Close())
				}()
			}
			_, err = t.deploy(ctx, sv, a.Assembly, 0, dopts, extra)
			return err
		},
	}
	if opts.TraceLogs {
		// One monitor for the whole watch, as upstream's: stopped while deployments run, which add their stacks' log groups to it, and started after them.
		m := logsmonitor.New(iohelper.New(markingHost{t.host}, iohost.ActionWatch), time.Time{})
		extra.monitor = m
		action.batchStart, action.batchEnd, action.dispose = m.Stop, m.Start, m.Stop
	}
	return t.watch(ctx, src, opts.WatchFileOptions, action)
}

// watchUserAgent returns the option that adds a watch deployment's user agent to a stack's CloudFormation calls: upstream's watch user-agent metadata, which says whether the method is a hotswap.
func watchUserAgent(hotswap bool) func(*cloudformation.Options) {
	value := "hotswap-off"
	if hotswap {
		value = "hotswap-on"
	}
	return func(o *cloudformation.Options) {
		o.APIOptions = append(slices.Clip(o.APIOptions), awsmiddleware.AddUserAgentKeyValue("cdk-watch", value))
	}
}

// fileWatcher is what the watch loop reads its events from: a [*watch.Watcher], or a test's fake.
type fileWatcher interface {
	Initial() []watch.Event
	Events() <-chan watch.Event
	Close() error
}

// watchAction is what a watch action runs on each change: upstream's _watch props.
type watchAction struct {
	command  string // the CLI command named in the loop's messages, such as "cdk synth"
	activity string // what a run is called in the loop's messages, such as "synthesis"

	// run runs the action once, with the assembly produced when the watch started for the first run, which the loop closes after it, and nil for each later run, which produces its own.
	// Its messages go through a [markingHost], so that the loop can tell its host's errors from the action's.
	run func(ctx context.Context, initial *Assembly) error

	// batchStart, batchEnd and dispose, when set, run before the first of each batch of runs, after its last, and once the watch is over: upstream's onBatchStart, onBatchEnd and onDispose.
	// An error they return ends the watch.
	batchStart, batchEnd, dispose func(ctx context.Context) error
}

// watch observes the files opts names and runs a's action on each change, one run at a time, until ctx is done: upstream's _watch.
func (t *Toolkit) watch(ctx context.Context, src Source, opts WatchFileOptions, a watchAction) (err error) {
	for _, patterns := range [][]string{opts.Include, opts.Exclude} {
		if err := watch.ValidatePatterns(patterns); err != nil {
			return err
		}
	}
	sv := t.services(iohost.ActionWatch)
	io := sv.io
	root := opts.WatchDir
	if root == "" {
		if root, err = os.Getwd(); err != nil {
			return &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: "finding the working directory to watch", Err: err}
		}
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: "resolving the watch directory " + root, Err: err}
	}

	// The assembly produced now gives the output directory to ignore, and is the first run's, since no file has changed yet.
	initial, err := src.produce(ctx, sv)
	if err != nil {
		return err
	}
	defer func() {
		if initial != nil {
			err = errors.Join(err, initial.Close())
		}
	}()

	includes := slices.Clone(opts.Include)
	if len(includes) == 0 {
		includes = []string{"**"}
	}
	excludes := slices.Clone(opts.Exclude)
	if len(excludes) == 0 && !opts.NoDefaultExcludes {
		excludes = slices.Clone(watchExcludeDefaults)
	}
	if outdir, err := filepath.Abs(initial.Dir); err == nil {
		// As upstream's check, which keeps an output directory that is the watch directory's parent, as "../**", a pattern that matches nothing.
		if rel, err := filepath.Rel(absRoot, outdir); err == nil && rel != "." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
			excludes = append(excludes, filepath.ToSlash(rel)+"/**")
		}
	}
	excludes = append(excludes, ".*", "**/.*", "**/.*/**", "**/node_modules/**")
	includesJSON, _ := json.Marshal(includes)
	excludesJSON, _ := json.Marshal(excludes)
	settings := fmt.Sprintf("root directory used for 'watch' is: %s\n'include' patterns for 'watch': %s\n'exclude' patterns for 'watch': %s", root, includesJSON, excludesJSON)
	if err := io.Notify(ctx, iohost.ToolkitI5310.Msg(settings, iohost.WatchSettings{WatchDir: root, Includes: includes, Excludes: excludes})); err != nil {
		return err
	}

	m, err := watch.NewMatcher(includes, excludes)
	if err != nil {
		return err
	}
	start := t.startWatcher
	if start == nil {
		start = func(root string, m *watch.Matcher) (fileWatcher, error) {
			return watch.Start(root, m)
		}
	}
	w, err := start(absRoot, m)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, w.Close())
	}()
	for _, e := range w.Initial() {
		kind := "the file"
		if e.Op == watch.AddDir {
			kind = "directory"
		}
		if err := io.Notify(ctx, iohost.ToolkitI5311.Msg(fmt.Sprintf("'watch' is observing %s '%s' for changes", kind, e.Path), fileWatchEvent(e))); err != nil {
			return err
		}
	}
	if err := io.Debugf(ctx, "'watch' received the 'ready' event. From now on, all file changes will trigger a %s", a.activity); err != nil {
		return err
	}
	if err := io.Notify(ctx, iohost.ToolkitI5314.Msg(fmt.Sprintf("Triggering initial '%s'", a.command), nil)); err != nil {
		return err
	}

	hook := func(ctx context.Context, f func(context.Context) error) error {
		if f == nil {
			return nil
		}
		err := f(ctx)
		if hf, ok := errors.AsType[hostFailure](err); ok {
			return hf.err
		}
		return err
	}
	if a.dispose != nil {
		defer func() {
			// After the run in progress has returned; under WithoutCancel, since it is cleanup.
			err = errors.Join(err, hook(context.WithoutCancel(ctx), a.dispose))
		}()
	}

	// Runs are made one at a time, each in a goroutine of its own so that changes are reported while it runs; the loop stops the run in progress, and waits for it, before it returns.
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	running, queued := false, false
	run := func(assembly *Assembly) {
		running = true
		go func() {
			err := a.run(runCtx, assembly)
			if assembly != nil {
				err = errors.Join(err, assembly.Close())
			}
			done <- err
		}()
	}
	defer func() {
		cancel()
		if running {
			<-done
		}
	}()
	if err := hook(ctx, a.batchStart); err != nil {
		return err
	}
	first := initial
	initial = nil
	run(first)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case e := <-w.Events():
			if !running {
				if err := io.Notify(ctx, iohost.ToolkitI5312.Msg(fmt.Sprintf("Detected change to '%s' (type: %s). Triggering '%s'", e.Path, e.Op, a.command), fileWatchEvent(e))); err != nil {
					return err
				}
				if err := hook(ctx, a.batchStart); err != nil {
					return err
				}
				run(nil)
				continue
			}
			queued = true
			if err := io.Notify(ctx, iohost.ToolkitI5313.Msg(fmt.Sprintf("Detected change to '%s' (type: %s) while '%s' is still running. Will queue for another %s after this one finishes", e.Path, e.Op, a.command, a.activity), fileWatchEvent(e))); err != nil {
				return err
			}
		case runErr := <-done:
			running = false
			if err := reportWatchRun(ctx, io, runErr); err != nil {
				return err
			}
			if queued {
				queued = false
				if err := io.Notify(ctx, iohost.ToolkitI5315.Msg(fmt.Sprintf("Detected file changes during %s. Invoking '%s' again", a.activity, a.command), nil)); err != nil {
					return err
				}
				run(nil)
				continue
			}
			if err := hook(ctx, a.batchEnd); err != nil {
				return err
			}
		}
	}
}

// reportWatchRun sends the error of a run that failed as an error message, as upstream's invokeSafe does, so that the watch goes on.
// It returns the error that ends the watch instead: ctx's, once ctx is done, whatever the run returned, and a host's, from the run or from sending the message.
func reportWatchRun(ctx context.Context, io *iohelper.Helper, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if hf, ok := errors.AsType[hostFailure](err); ok {
		return hf.err
	}
	return io.Errorf(ctx, "%s", formatErrorMessage(err))
}

// formatErrorMessage returns err's message as upstream's formatErrorMessage does: a toolkit error's message followed, on the next line, by its cause's, and an AWS error's message without its code or the SDK's wrapping.
// Errors joined, as a deployment's stacks' are, are each formatted, one after another.
func formatErrorMessage(err error) string {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		msgs := make([]string, 0, len(joined.Unwrap()))
		for _, e := range joined.Unwrap() {
			msgs = append(msgs, formatErrorMessage(e))
		}
		return strings.Join(msgs, "\n")
	}
	if e, ok := err.(*cdkerr.Error); ok && e.Err != nil && e.Msg != "" {
		return e.Msg + "\n" + formatErrorMessage(e.Err)
	}
	if _, ok := err.(*smithy.OperationError); ok {
		if e, ok := errors.AsType[smithy.APIError](err); ok && e.ErrorMessage() != "" {
			return e.ErrorMessage()
		}
	}
	if e, ok := err.(smithy.APIError); ok && e.ErrorMessage() != "" {
		return e.ErrorMessage()
	}
	// An error that adds a prefix to its cause, such as a stack's "<name> failed: ", keeps the prefix before its cause's message.
	if cause := errors.Unwrap(err); cause != nil {
		if prefix, ok := strings.CutSuffix(err.Error(), cause.Error()); ok {
			return prefix + formatErrorMessage(cause)
		}
	}
	return err.Error()
}

func fileWatchEvent(e watch.Event) iohost.FileWatchEvent {
	return iohost.FileWatchEvent{Event: string(e.Op), Path: e.Path}
}
