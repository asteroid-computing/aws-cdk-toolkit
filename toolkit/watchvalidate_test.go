// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/watch"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// Upstream's watch-validate.test.ts, test by test, validating offlineWatch, so that no AWS is reached; online validation is Validate's, which the validate tests cover.

func watchValidate(src Source, opts WatchValidateOptions) func(ctx context.Context, tk *Toolkit) error {
	return func(ctx context.Context, tk *Toolkit) error {
		return tk.WatchValidate(ctx, src, opts)
	}
}

var offlineWatch = WatchValidateOptions{ValidateOptions: ValidateOptions{Offline: true}}

// validations returns how many times the watch reported a validation.
func (w *watching) validations() int {
	n := 0
	for _, m := range w.rec.Messages() {
		if (m.Code == iohost.ToolkitI9600.ID || m.Code == iohost.ToolkitE9600.ID) && m.Action == iohost.ActionValidate {
			n++
		}
	}
	return n
}

// "runs an initial validation on the ready event"
func TestWatchValidateInitialValidation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCountingBuilder(t, "two-empty-stacks")
		w := startWatch(t, watchValidate(countingSource(b, ""), offlineWatch))
		if got := w.validations(); got != 1 {
			t.Errorf("validated %d times, want 1", got)
		}
		w.stop(t)
	})
}

// "validates again on a file change", and "reuses the startup assembly for the initial validation, re-produces on file changes"
func TestWatchValidateOnChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCountingBuilder(t, "two-empty-stacks")
		w := startWatch(t, watchValidate(countingSource(b, t.TempDir()), offlineWatch))
		if got := b.count(); got != 1 {
			t.Errorf("produced %d times after the initial validation, want 1", got)
		}
		w.watcher.change("app.ts")
		w.watcher.change("lib.ts")
		if got := w.validations(); got != 3 {
			t.Errorf("validated %d times, want 3", got)
		}
		if got := b.count(); got != 3 {
			t.Errorf("produced %d times, want 3: one at the start, reused by the initial validation, and one for each change", got)
		}
		w.stop(t)
	})
}

// "never deploys"
func TestWatchValidateNeverDeploys(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCountingBuilder(t, "two-empty-stacks")
		w := startWatch(t, watchValidate(countingSource(b, ""), offlineWatch))
		w.watcher.change("app.ts")
		w.stop(t)
		for _, m := range w.rec.Messages() {
			if m.Action == iohost.ActionDeploy {
				t.Errorf("sent a deploy message: %s %q", m.Code, m.Text)
			}
		}
	})
}

// "passes validate options through to each invocation": a selection that must match a stack that doesn't exist fails each validation, and one that does exist passes.
func TestWatchValidatePassesOptions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCountingBuilder(t, "two-empty-stacks")
		opts := offlineWatch
		opts.Stacks = cloudassembly.Selector{Strategy: cloudassembly.StrategyPatternMustMatch, Patterns: []string{"Missing"}}
		w := startWatch(t, watchValidate(countingSource(b, ""), opts))
		w.watcher.change("app.ts")
		w.stop(t)
		if got := len(w.errorMessages()); got != 2 {
			t.Errorf("got %d error messages, want one for each validation, whose selection matches nothing", got)
		}
		if got := w.validations(); got != 0 {
			t.Errorf("validated %d times, want none", got)
		}
	})
}

// "keeps watching after a validation error"
func TestWatchValidateKeepsWatchingAfterAnError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCountingBuilder(t, "two-empty-stacks")
		b.fail[2] = errors.New("synth failed mid-edit")
		w := startWatch(t, watchValidate(countingSource(b, ""), offlineWatch))
		w.watcher.change("app.ts")
		errs := w.errorMessages()
		if len(errs) != 1 || !strings.Contains(errs[0].Text, "synth failed mid-edit") || errs[0].Action != iohost.ActionWatch {
			t.Fatalf("got error messages %v, want one watch message with the error", errs)
		}
		w.watcher.change("app.ts")
		if got := w.validations(); got != 2 {
			t.Errorf("validated %d times, want 2", got)
		}
		w.stop(t)
	})
}

// "batches file changes that arrive during a validation"
func TestWatchValidateQueuesChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCountingBuilder(t, "two-empty-stacks")
		release := make(chan struct{})
		b.block[2] = release
		w := startWatch(t, watchValidate(countingSource(b, ""), offlineWatch))
		w.watcher.change("file1.ts")
		w.watcher.change("file2.ts")
		w.watcher.events <- watch.Event{Op: watch.Unlink, Path: "file3.ts"}
		settle()
		close(release)
		settle()
		if got := w.validations(); got != 3 {
			t.Errorf("validated %d times, want 3", got)
		}
		if got := oneMessage(t, w.rec, "CDK_TOOLKIT_I5315").Text; got != "Detected file changes during validation. Invoking 'cdk validate' again" {
			t.Errorf("CDK_TOOLKIT_I5315 text %q", got)
		}
		w.stop(t)
	})
}

// "returns a watcher that can be disposed"
func TestWatchValidateStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		outdir := t.TempDir()
		b := newCountingBuilder(t, "two-empty-stacks")
		w := startWatch(t, watchValidate(countingSource(b, outdir), offlineWatch))
		w.stop(t)
		wantNoLocks(t, outdir)
	})
}

// A host's error sending a validation's report ends the watch with that error.
func TestWatchValidateHostError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rec := &toolkittest.Recorder{}
		tk, err := New(Options{Host: &nthFailingHost{Host: rec, code: iohost.ToolkitI9600.ID, after: 2}})
		if err != nil {
			t.Fatal(err)
		}
		b := newCountingBuilder(t, "two-empty-stacks")
		w := startWatchWith(t, tk, rec, watchValidate(countingSource(b, ""), offlineWatch))
		w.watcher.events <- watch.Event{Op: watch.Change, Path: "app.ts"}
		if err := <-w.errc; !errors.Is(err, errHost) {
			t.Errorf("the watch returned %v, want the host's error", err)
		}
		w.cancel()
	})
}

// A markingHost around another marks a host's error once, so that the code that unwraps a hostFailure gets the host's own error.
func TestMarkingHostMarksOnce(t *testing.T) {
	h := markingHost{markingHost{&nthFailingHost{Host: &toolkittest.Recorder{}, code: "X", after: 1}}}
	err := h.Notify(t.Context(), iohost.Message{Code: "X"})
	if hf, ok := err.(hostFailure); !ok || hf.err != errHost {
		t.Errorf("Notify returned %#v, want hostFailure{errHost}", err)
	}
}

// A report that concludes in failure is no failed run: it is sent as Validate sends it, and no error message follows.
func TestWatchValidateFailingReport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newCountingBuilder(t, "stack-with-validation-report")
		w := startWatch(t, watchValidate(countingSource(b, ""), offlineWatch))
		w.stop(t)
		if got := len(w.rec.WithCode(iohost.ToolkitE9600.ID)); got != 1 {
			t.Errorf("CDK_TOOLKIT_E9600 messages = %d, want 1", got)
		}
		for _, m := range w.errorMessages() {
			if m.Code == "" {
				t.Errorf("got an uncoded error message %q, want none", m.Text)
			}
		}
	})
}
