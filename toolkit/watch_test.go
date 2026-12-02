// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/watch"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// fakeWatcher stands in for the file watcher: a test sends its events, and sees the root and matcher the watch started it with.
type fakeWatcher struct {
	initial []watch.Event
	events  chan watch.Event
	root    string
	matcher *watch.Matcher
	closed  atomic.Bool
}

func (f *fakeWatcher) start(root string, m *watch.Matcher) (fileWatcher, error) {
	f.root, f.matcher = root, m
	return f, nil
}

func (f *fakeWatcher) Initial() []watch.Event     { return f.initial }
func (f *fakeWatcher) Events() <-chan watch.Event { return f.events }
func (f *fakeWatcher) Close() error {
	f.closed.Store(true)
	return nil
}

// change sends a change to path and waits until the watch has handled it, and the run it starts, if any, has finished or is blocked.
func (f *fakeWatcher) change(path string) {
	f.events <- watch.Event{Op: watch.Change, Path: path}
	settle()
}

// settle waits until every goroutine of the synctest bubble is blocked for good.
// A goroutine waiting on the network, as a deployment's calls to the AWS fake do, isn't durably blocked, so synctest.Wait alone can return while it waits; time stands still until it is done, so a long sleep in the bubble returns only once every wait on the network, and every poll a deployment sleeps for, is over.
func settle() {
	time.Sleep(time.Hour)
	synctest.Wait()
}

// countingBuilder is a builder of the named fixture that counts its calls, and lets a test make a call fail or block.
type countingBuilder struct {
	build AssemblyBuilder
	mu    sync.Mutex
	calls int
	fail  map[int]error         // the error each numbered call, from 1, returns
	block map[int]chan struct{} // the channel each numbered call waits on before it builds
}

func newCountingBuilder(t *testing.T, fixture string) *countingBuilder {
	dir := fixtures.CloudAssembly(t, fixture)
	// Unlike fixtureBuilder, it overwrites what an earlier call wrote, since a watch synthesizes into one directory again and again.
	build := func(_ context.Context, p BuilderProps) (string, error) {
		return p.Outdir, fs.WalkDir(os.DirFS(dir), ".", func(rel string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := os.ReadFile(filepath.Join(dir, rel))
			if err != nil {
				return err
			}
			dst := filepath.Join(p.Outdir, rel)
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			return os.WriteFile(dst, data, 0o644)
		})
	}
	return &countingBuilder{build: build, fail: map[int]error{}, block: map[int]chan struct{}{}}
}

func (b *countingBuilder) builder(ctx context.Context, p BuilderProps) (string, error) {
	b.mu.Lock()
	b.calls++
	n := b.calls
	fail, block := b.fail[n], b.block[n]
	b.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if fail != nil {
		return "", fail
	}
	return b.build(ctx, p)
}

func (b *countingBuilder) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

// watching is a watch action running in a goroutine of a synctest bubble.
type watching struct {
	tk      *Toolkit
	rec     *toolkittest.Recorder
	watcher *fakeWatcher
	cancel  context.CancelFunc
	errc    chan error
}

// startWatch starts a watch action with a fake watcher in a synctest bubble, and waits until it is idle.
func startWatch(t *testing.T, action func(ctx context.Context, tk *Toolkit) error) *watching {
	t.Helper()
	tk, rec := testToolkit(t)
	return startWatchWith(t, tk, rec, action)
}

func startWatchWith(t *testing.T, tk *Toolkit, rec *toolkittest.Recorder, action func(ctx context.Context, tk *Toolkit) error) *watching {
	t.Helper()
	fw := &fakeWatcher{events: make(chan watch.Event)}
	tk.startWatcher = fw.start
	ctx, cancel := context.WithCancel(t.Context())
	w := &watching{tk: tk, rec: rec, watcher: fw, cancel: cancel, errc: make(chan error, 1)}
	go func() {
		w.errc <- action(ctx, tk)
	}()
	settle()
	return w
}

// stop cancels the watch and returns its error, which must be the cancellation's.
func (w *watching) stop(t *testing.T) {
	t.Helper()
	w.cancel()
	if err := <-w.errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("the watch returned %v, want the cancellation", err)
	}
	if !w.watcher.closed.Load() {
		t.Error("the watcher wasn't closed")
	}
}

// synths returns how many times the watch reported a synthesis.
func (w *watching) synths() int {
	return len(w.rec.WithCode("CDK_TOOLKIT_I1901")) + len(w.rec.WithCode("CDK_TOOLKIT_I1902"))
}

func (w *watching) errorMessages() []iohost.Message {
	var errs []iohost.Message
	for _, m := range w.rec.Messages() {
		if m.Level == iohost.LevelError {
			errs = append(errs, m)
		}
	}
	return errs
}

func countingSource(b *countingBuilder, outdir string) Source {
	return FromAssemblyBuilder(b.builder, AssemblyBuilderOptions{Outdir: outdir, DisableDefaultEnvironment: true})
}

func watchSynth(src Source, opts WatchSynthOptions) func(ctx context.Context, tk *Toolkit) error {
	return func(ctx context.Context, tk *Toolkit) error {
		return tk.WatchSynth(ctx, src, opts)
	}
}

// Upstream's watch-synth.test.ts: "runs an initial synthesis on the ready event".
func TestWatchSynthInitialSynthesis(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCountingBuilder(t, "two-empty-stacks")
		w := startWatch(t, watchSynth(countingSource(b, ""), WatchSynthOptions{}))
		if got := w.synths(); got != 1 {
			t.Errorf("synthesized %d times, want 1", got)
		}
		oneMessage(t, w.rec, "CDK_TOOLKIT_I5314")
		w.stop(t)
	})
}

// Upstream's watch-synth.test.ts: "synthesizes again on a file change", and "reuses the startup assembly for the initial synthesis, re-produces on file changes", and watch.test.ts's "re-produces the assembly on each file-change iteration".
func TestWatchSynthOnChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCountingBuilder(t, "two-empty-stacks")
		// One output directory for every production, so a startup assembly still holding its lock would keep the second production out.
		w := startWatch(t, watchSynth(countingSource(b, t.TempDir()), WatchSynthOptions{}))
		if got := b.count(); got != 1 {
			t.Errorf("produced %d times after the initial synthesis, want 1", got)
		}
		w.watcher.change("app.ts")
		w.watcher.change("lib.ts")
		if got := w.synths(); got != 3 {
			t.Errorf("synthesized %d times, want 3", got)
		}
		if got := b.count(); got != 3 {
			t.Errorf("produced %d times, want 3: one at the start, reused by the initial synthesis, and one for each change", got)
		}
		m := w.rec.WithCode("CDK_TOOLKIT_I5312")
		if len(m) != 2 {
			t.Fatalf("got %d CDK_TOOLKIT_I5312 messages, want 2", len(m))
		}
		if want := "Detected change to 'app.ts' (type: change). Triggering 'cdk synth'"; m[0].Text != want {
			t.Errorf("CDK_TOOLKIT_I5312 text %q, want %q", m[0].Text, want)
		}
		if got, want := m[0].Data, (iohost.FileWatchEvent{Event: "change", Path: "app.ts"}); got != want {
			t.Errorf("CDK_TOOLKIT_I5312 payload %#v, want %#v", got, want)
		}
		if m[0].Action != iohost.ActionWatch {
			t.Errorf("CDK_TOOLKIT_I5312 action %q, want watch", m[0].Action)
		}
		for _, r := range w.rec.WithCode("CDK_TOOLKIT_I1902") {
			if r.Action != iohost.ActionSynth {
				t.Errorf("a synthesis's report has action %q, want synth", r.Action)
			}
		}
		w.stop(t)
	})
}

// Upstream's watch-synth.test.ts: "never deploys".
func TestWatchSynthNeverDeploys(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCountingBuilder(t, "two-empty-stacks")
		w := startWatch(t, watchSynth(countingSource(b, ""), WatchSynthOptions{}))
		w.watcher.change("app.ts")
		w.stop(t)
		for _, m := range w.rec.Messages() {
			if m.Action == iohost.ActionDeploy {
				t.Errorf("sent a deploy message: %s %q", m.Code, m.Text)
			}
		}
	})
}

// Upstream's watch-synth.test.ts: "passes synth options through to each invocation".
func TestWatchSynthPassesOptions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCountingBuilder(t, "two-empty-stacks")
		sel := cloudassembly.Selector{Strategy: cloudassembly.StrategyPatternMatch, Patterns: []string{"Stack1"}}
		w := startWatch(t, watchSynth(countingSource(b, ""), WatchSynthOptions{SynthOptions: SynthOptions{Stacks: sel}}))
		w.watcher.change("app.ts")
		w.stop(t)
		if got := len(w.rec.WithCode("CDK_TOOLKIT_I1901")); got != 2 {
			t.Errorf("got %d reports of one stack, want 2: the selection applies to every synthesis", got)
		}
		if got := len(w.rec.WithCode("CDK_TOOLKIT_I1902")); got != 0 {
			t.Errorf("got %d reports of several stacks, want none", got)
		}
	})
}

// Upstream's watch-synth.test.ts: "keeps watching after a synthesis error".
func TestWatchSynthKeepsWatchingAfterAnError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCountingBuilder(t, "two-empty-stacks")
		b.fail[2] = errors.New("synth failed mid-edit")
		w := startWatch(t, watchSynth(countingSource(b, ""), WatchSynthOptions{}))
		w.watcher.change("app.ts")
		errs := w.errorMessages()
		if len(errs) != 1 || !strings.Contains(errs[0].Text, "synth failed mid-edit") || errs[0].Action != iohost.ActionWatch || errs[0].Code != "" {
			t.Fatalf("got error messages %v, want one uncoded watch message with the synthesis's error", errs)
		}
		w.watcher.change("app.ts")
		if got := w.synths(); got != 2 {
			t.Errorf("synthesized %d times, want 2: the initial one and the one after the error", got)
		}
		w.stop(t)
	})
}

// An initial synthesis that fails is reported as any other, and the watch goes on.
func TestWatchSynthInitialError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCountingBuilder(t, "two-empty-stacks")
		sel := cloudassembly.Selector{Strategy: cloudassembly.StrategyPatternMustMatch, Patterns: []string{"Missing"}}
		w := startWatch(t, watchSynth(countingSource(b, ""), WatchSynthOptions{SynthOptions: SynthOptions{Stacks: sel}}))
		if got := len(w.errorMessages()); got != 1 {
			t.Fatalf("got %d error messages after the initial synthesis, want 1", got)
		}
		w.watcher.change("app.ts")
		if got := len(w.errorMessages()); got != 2 {
			t.Errorf("got %d error messages after a change, want 2", got)
		}
		w.stop(t)
	})
}

// Upstream's watch-synth.test.ts: "batches file changes that arrive during a synthesis".
func TestWatchSynthQueuesChangesDuringASynthesis(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCountingBuilder(t, "two-empty-stacks")
		release := make(chan struct{})
		b.block[2] = release
		w := startWatch(t, watchSynth(countingSource(b, ""), WatchSynthOptions{}))
		w.watcher.change("file1.ts")
		w.watcher.change("file2.ts")
		w.watcher.events <- watch.Event{Op: watch.Unlink, Path: "file3.ts"}
		settle()
		queued := w.rec.WithCode("CDK_TOOLKIT_I5313")
		if len(queued) != 2 {
			t.Fatalf("got %d CDK_TOOLKIT_I5313 messages, want 2", len(queued))
		}
		if want := "Detected change to 'file3.ts' (type: unlink) while 'cdk synth' is still running. Will queue for another synthesis after this one finishes"; queued[1].Text != want {
			t.Errorf("CDK_TOOLKIT_I5313 text %q, want %q", queued[1].Text, want)
		}
		close(release)
		settle()
		if got := w.synths(); got != 3 {
			t.Errorf("synthesized %d times, want 3: the initial one, the first change's, and one for the changes queued", got)
		}
		again := oneMessage(t, w.rec, "CDK_TOOLKIT_I5315")
		if want := "Detected file changes during synthesis. Invoking 'cdk synth' again"; again.Text != want {
			t.Errorf("CDK_TOOLKIT_I5315 text %q, want %q", again.Text, want)
		}
		w.stop(t)
	})
}

// Upstream's watch-synth.test.ts: "returns a watcher that can be disposed", and watch.test.ts's "watch returns an object that can be used to stop the watch" and "action disposes of assembly produced by source".
// Here, cancelling the context stops the watch, and the assembly produced at the start is closed even when no run used it.
func TestWatchStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		outdir := t.TempDir()
		b := newCountingBuilder(t, "two-empty-stacks")
		w := startWatch(t, watchSynth(countingSource(b, outdir), WatchSynthOptions{}))
		w.stop(t)
		wantNoLocks(t, outdir)
	})
}

// Cancelling during a run stops the run and returns once it has returned.
func TestWatchCancelDuringARun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCountingBuilder(t, "two-empty-stacks")
		b.block[2] = make(chan struct{})
		w := startWatch(t, watchSynth(countingSource(b, ""), WatchSynthOptions{}))
		w.watcher.change("app.ts")
		w.stop(t)
		if got := len(w.errorMessages()); got != 0 {
			t.Errorf("got %d error messages, want none: a cancelled run isn't a failure", got)
		}
	})
}

// A host's error ends the watch with that error, whether the loop or a run sent the message.
func TestWatchHostErrorEndsTheWatch(t *testing.T) {
	for _, code := range []string{"CDK_TOOLKIT_I5312", "CDK_TOOLKIT_I1902"} {
		t.Run(code, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rec := &toolkittest.Recorder{}
				host := &nthFailingHost{Host: rec, code: code, after: 1}
				if code == "CDK_TOOLKIT_I1902" {
					host.after = 2
				}
				tk, err := New(Options{Host: host})
				if err != nil {
					t.Fatal(err)
				}
				b := newCountingBuilder(t, "two-empty-stacks")
				w := startWatchWith(t, tk, rec, watchSynth(countingSource(b, ""), WatchSynthOptions{}))
				w.watcher.events <- watch.Event{Op: watch.Change, Path: "app.ts"}
				if err := <-w.errc; !errors.Is(err, errHost) {
					t.Errorf("the watch returned %v, want the host's error", err)
				}
				if !w.watcher.closed.Load() {
					t.Error("the watcher wasn't closed")
				}
				w.cancel()
			})
		})
	}
}

// nthFailingHost fails the after-th message with code, from 1.
type nthFailingHost struct {
	iohost.Host
	code  string
	after int
	seen  atomic.Int32
}

func (h *nthFailingHost) Notify(ctx context.Context, msg iohost.Message) error {
	if msg.Code == h.code && int(h.seen.Add(1)) == h.after {
		return errHost
	}
	return h.Host.Notify(ctx, msg)
}

// Upstream's watch.test.ts: "observes cwd as default rootdir", and "watches root directory (.) instead of glob patterns".
func TestWatchDefaultsToTheWorkingDirectory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCountingBuilder(t, "two-empty-stacks")
		w := startWatch(t, watchSynth(countingSource(b, ""), WatchSynthOptions{}))
		w.stop(t)
		wd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if w.watcher.root != wd {
			t.Errorf("watched %q, want the working directory %q", w.watcher.root, wd)
		}
		settings := oneMessage(t, w.rec, "CDK_TOOLKIT_I5310")
		if !strings.Contains(settings.Text, "root directory used for 'watch' is: "+wd) || settings.Action != iohost.ActionWatch || settings.Level != iohost.LevelDebug {
			t.Errorf("CDK_TOOLKIT_I5310 is %s %s %q, want the working directory as the root", settings.Action, settings.Level, settings.Text)
		}
		if got := settings.Data.(iohost.WatchSettings).WatchDir; got != wd {
			t.Errorf("CDK_TOOLKIT_I5310's WatchDir %q, want %q", got, wd)
		}
	})
}

// Upstream's watch.test.ts tests of the settings, each giving the include and exclude patterns CDK_TOOLKIT_I5310 reports.
func TestWatchSettings(t *testing.T) {
	always := `".*","**/.*","**/.*/**","**/node_modules/**"`
	cases := []struct {
		name         string
		opts         WatchFileOptions
		outdirInRoot bool
		include      string
		exclude      string
	}{
		{name: "dot files, dot directories, node_modules by default", opts: WatchFileOptions{NoDefaultExcludes: true}, include: `["**"]`, exclude: `[` + always + `]`},
		{name: "ignores outdir when under the watch dir", opts: WatchFileOptions{NoDefaultExcludes: true}, outdirInRoot: true, include: `["**"]`, exclude: `["cdk.out/**",` + always + `]`},
		{name: "can include specific files", opts: WatchFileOptions{Include: []string{"index.ts"}, NoDefaultExcludes: true}, include: `["index.ts"]`, exclude: `[` + always + `]`},
		{name: "can exclude specific files", opts: WatchFileOptions{Exclude: []string{"index.ts"}}, include: `["**"]`, exclude: `["index.ts",` + always + `]`},
		{name: "will use sensible defaults for include and exclude if not specified", include: `["**"]`, exclude: `["README.md","cdk*.json","package*.json","yarn.lock","pnpm-lock.yaml","bun.lockb","bun.lock","deno.lock","tsconfig*.json","**/*.d.ts","test","requirements*.txt","source.bat","**/__init__.py","**/__pycache__","tests","**/*.sln","**/*.csproj","**/*.fsproj","go.mod","go.sum","**/*test.go",` + always + `]`},
		{name: "exclude replaces the defaults whatever NoDefaultExcludes says", opts: WatchFileOptions{Exclude: []string{"x"}, NoDefaultExcludes: true}, include: `["**"]`, exclude: `["x",` + always + `]`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				root := t.TempDir()
				outdir := ""
				if c.outdirInRoot {
					outdir = filepath.Join(root, "cdk.out")
				}
				opts := c.opts
				opts.WatchDir = root
				include, exclude := slices.Clone(opts.Include), slices.Clone(opts.Exclude)
				b := newCountingBuilder(t, "two-empty-stacks")
				w := startWatch(t, watchSynth(countingSource(b, outdir), WatchSynthOptions{WatchFileOptions: opts}))
				w.stop(t)
				settings := oneMessage(t, w.rec, "CDK_TOOLKIT_I5310")
				want := "root directory used for 'watch' is: " + root + "\n'include' patterns for 'watch': " + c.include + "\n'exclude' patterns for 'watch': " + c.exclude
				if settings.Text != want {
					t.Errorf("CDK_TOOLKIT_I5310 text\n%s\nwant\n%s", settings.Text, want)
				}
				if !slices.Equal(opts.Include, include) || !slices.Equal(opts.Exclude, exclude) {
					t.Errorf("the options' patterns changed to %q and %q", opts.Include, opts.Exclude)
				}
			})
		})
	}
}

// The watcher is started with the watch directory and a matcher of the settings: upstream's watch.test.ts's "passes ignored option as a function" and "ignored function applies default excludes".
func TestWatchMatcher(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := t.TempDir()
		b := newCountingBuilder(t, "two-empty-stacks")
		w := startWatch(t, watchSynth(countingSource(b, filepath.Join(root, "out")), WatchSynthOptions{WatchFileOptions: WatchFileOptions{WatchDir: root, Include: []string{"**"}}}))
		w.stop(t)
		if w.watcher.root != root {
			t.Errorf("watched %q, want %q", w.watcher.root, root)
		}
		m := w.watcher.matcher
		for _, p := range []string{"node_modules/pkg/index.js", ".gitignore", ".git/config", "go.mod", "README.md", "pkg/stack_test.go", "out/manifest.json"} {
			if !m.IgnoreFile(p) {
				t.Errorf("the matcher observes %s, want it ignored", p)
			}
		}
		for _, p := range []string{"src/file.ts", "main.go"} {
			if m.IgnoreFile(p) {
				t.Errorf("the matcher ignores %s, want it observed", p)
			}
		}
	})
}

// The files and directories the watcher finds at the start are each reported.
func TestWatchReportsTheFilesObserved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tk, rec := testToolkit(t)
		fw := &fakeWatcher{events: make(chan watch.Event), initial: []watch.Event{{Op: watch.AddDir, Path: ""}, {Op: watch.Add, Path: "app.go"}, {Op: watch.AddDir, Path: "lib"}}}
		tk.startWatcher = fw.start
		ctx, cancel := context.WithCancel(t.Context())
		b := newCountingBuilder(t, "two-empty-stacks")
		errc := make(chan error, 1)
		go func() {
			errc <- tk.WatchSynth(ctx, countingSource(b, ""), WatchSynthOptions{})
		}()
		synctest.Wait()
		cancel()
		<-errc
		var got []string
		for _, m := range rec.WithCode("CDK_TOOLKIT_I5311") {
			got = append(got, m.Text)
		}
		want := []string{"'watch' is observing directory '' for changes", "'watch' is observing the file 'app.go' for changes", "'watch' is observing directory 'lib' for changes"}
		if !slices.Equal(got, want) {
			t.Errorf("CDK_TOOLKIT_I5311 texts %q, want %q", got, want)
		}
	})
}

// An extglob is refused before anything is produced or watched.
func TestWatchRefusesExtglobs(t *testing.T) {
	tk, _ := testToolkit(t)
	fw := &fakeWatcher{events: make(chan watch.Event)}
	tk.startWatcher = fw.start
	b := newCountingBuilder(t, "two-empty-stacks")
	err := tk.WatchSynth(t.Context(), countingSource(b, ""), WatchSynthOptions{WatchFileOptions: WatchFileOptions{Exclude: []string{"!(src)/**"}}})
	if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Kind != cdkerr.KindToolkit || !strings.Contains(e.Error(), `"!(src)/**"`) {
		t.Fatalf("WatchSynth = %v, want a toolkit error naming the pattern", err)
	}
	if b.count() != 0 || fw.root != "" {
		t.Error("the watch produced or watched before refusing the pattern")
	}
}

// A production that fails at the start ends the watch before anything is watched.
func TestWatchStartupProductionFails(t *testing.T) {
	tk, _ := testToolkit(t)
	fw := &fakeWatcher{events: make(chan watch.Event)}
	tk.startWatcher = fw.start
	b := newCountingBuilder(t, "two-empty-stacks")
	b.fail[1] = errors.New("broken app")
	err := tk.WatchSynth(t.Context(), countingSource(b, ""), WatchSynthOptions{})
	if err == nil || !strings.Contains(err.Error(), "broken app") {
		t.Fatalf("WatchSynth = %v, want the production's error", err)
	}
	if fw.root != "" {
		t.Error("the watch started watching")
	}
}

// Edits trigger exactly one synthesis each, on a real directory, for each way an editor saves, while idle.
func TestWatchSynthRealDirectory(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(root, "app.go")
	if err := os.WriteFile(app, []byte("package main"), 0o644); err != nil {
		t.Fatal(err)
	}
	tk, rec := testToolkit(t)
	b := newCountingBuilder(t, "two-empty-stacks")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	errc := make(chan error, 1)
	go func() {
		errc <- tk.WatchSynth(ctx, countingSource(b, filepath.Join(root, "cdk.out")), WatchSynthOptions{WatchFileOptions: WatchFileOptions{WatchDir: root}})
	}()
	synths := func() int {
		return len(rec.WithCode("CDK_TOOLKIT_I1902"))
	}
	waitFor := func(n int) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for synths() < n {
			if time.Now().After(deadline) {
				t.Fatalf("synthesized %d times, want %d", synths(), n)
			}
			time.Sleep(10 * time.Millisecond)
		}
		// Nothing more follows.
		time.Sleep(500 * time.Millisecond)
		if got := synths(); got != n {
			t.Fatalf("synthesized %d times, want %d", got, n)
		}
	}
	waitFor(1)
	saves := []func(){
		func() { writeFile(t, app, "package main // in place") },
		func() {
			writeFile(t, app+".tmp", "package main // renamed over")
			if err := os.Rename(app+".tmp", app); err != nil {
				t.Fatal(err)
			}
		},
		func() {
			if err := os.Remove(app); err != nil {
				t.Fatal(err)
			}
			writeFile(t, app, "package main // removed and written again")
		},
	}
	for i, save := range saves {
		save()
		waitFor(i + 2)
	}
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Errorf("WatchSynth = %v, want the cancellation", err)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
