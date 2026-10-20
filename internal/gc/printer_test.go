// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package gc

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The ProgressPrinter tests of upstream's garbage-collection.test.ts, then tests of its timing and its words.

func infos(rec *toolkittest.Recorder) []string {
	var out []string
	for _, m := range rec.Messages() {
		if m.Level == iohost.LevelInfo {
			out = append(out, m.Text)
		}
	}
	return out
}

func TestPrinterStartTwice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPrinter(iohelper.New(&toolkittest.Recorder{}, iohost.ActionGC), 0, ActionTag)
		if err := p.start(t.Context()); err != nil {
			t.Fatal(err)
		}
		err := p.start(t.Context())
		if !errors.Is(err, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "PrinterAlreadyRunning"}) || err.Error() != "ProgressPrinter is already running. Stop it first using the stop() method before starting it again." {
			t.Errorf("second start: %v", err)
		}
		if err := p.stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		// As upstream's, a stopped printer can't start again.
		if err := p.start(t.Context()); err == nil {
			t.Error("start after stop succeeded")
		}
	})
}

// An empty bucket or repository reports 100%, not NaN.
func TestPrinterEmpty(t *testing.T) {
	rec := &toolkittest.Recorder{}
	p := newPrinter(iohelper.New(rec, iohost.ActionGC), 0, ActionTag)
	if err := p.stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, want := infos(rec), []string{"[100.00%] 0 files scanned: 0 assets (0.00 MiB) tagged, 0 assets (0.00 MiB) deleted."}; !slices.Equal(got, want) {
		t.Errorf("messages = %q, want %q", got, want)
	}
}

func TestPrinterPercentage(t *testing.T) {
	rec := &toolkittest.Recorder{}
	p := newPrinter(iohelper.New(rec, iohost.ActionGC), 10, ActionTag)
	p.reportScanned(5)
	if err := p.stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := infos(rec); len(got) != 1 || !strings.HasPrefix(got[0], "[50.00%] 5 files scanned:") {
		t.Errorf("messages = %q, want 50%%", got)
	}
}

// print reports the assets eligible for deletion, not what was tagged.
func TestPrinterPrintAction(t *testing.T) {
	rec := &toolkittest.Recorder{}
	p := newPrinter(iohelper.New(rec, iohost.ActionGC), 2, ActionPrint)
	p.reportEligible(2, 2*1_048_576)
	p.reportScanned(2)
	if err := p.stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, want := infos(rec), []string{"[100.00%] 2 files scanned: 2 assets (2.00 MiB) eligible for deletion."}; !slices.Equal(got, want) {
		t.Errorf("messages = %q, want %q", got, want)
	}
}

// Sizes are MiB, bytes over 1,048,576, until 1,000 MiB, then "GiB", MiB over 1,000, each written as toFixed(2) writes it, rounding half up.
func TestPrinterSizes(t *testing.T) {
	for _, tc := range []struct {
		action Action
		bytes  []float64
		want   string
	}{
		{ActionTag, []float64{131072}, "[100.00%] 0 files scanned: 1 assets (0.13 MiB) tagged, 0 assets (0.00 MiB) deleted."},
		{ActionTag, []float64{999.99 * 1_048_576}, "[100.00%] 0 files scanned: 1 assets (999.99 MiB) tagged, 0 assets (0.00 MiB) deleted."},
		{ActionTag, []float64{500 * 1_048_576, 500 * 1_048_576}, "[100.00%] 0 files scanned: 2 assets (1.00 GiB) tagged, 0 assets (0.00 GiB) deleted."},
		{ActionPrint, []float64{131072}, "[100.00%] 0 files scanned: 1 assets (0.13 MiB) eligible for deletion."},
		{ActionPrint, []float64{999.99 * 1_048_576}, "[100.00%] 0 files scanned: 1 assets (999.99 MiB) eligible for deletion."},
		{ActionPrint, []float64{1000 * 1_048_576}, "[100.00%] 0 files scanned: 1 assets (1.00 GiB) eligible for deletion."},
		{ActionPrint, []float64{1005 * 1_048_576}, "[100.00%] 0 files scanned: 1 assets (1.00 GiB) eligible for deletion."},
	} {
		rec := &toolkittest.Recorder{}
		p := newPrinter(iohelper.New(rec, iohost.ActionGC), 0, tc.action)
		for _, b := range tc.bytes {
			if tc.action == ActionPrint {
				p.reportEligible(1, b)
			} else {
				p.reportTagged(1, b)
			}
		}
		if err := p.stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := infos(rec); len(got) != 1 || got[0] != tc.want {
			t.Errorf("messages = %q, want %q", got, tc.want)
		}
	}
}

// totalSize sums sizes in bytes.
func TestTotalSize(t *testing.T) {
	if got := totalSize([]*objectAsset{{size: 1}, {size: 2}, {size: 1 << 40}}); got != 1+2+(1<<40) {
		t.Errorf("totalSize = %v", got)
	}
}

// The printer reports every second while it runs, and once more when it stops.
func TestPrinterReportsEverySecond(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rec := &toolkittest.Recorder{}
		p := newPrinter(iohelper.New(rec, iohost.ActionGC), 4, ActionTag)
		if err := p.start(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(999 * time.Millisecond)
		synctest.Wait()
		if got := infos(rec); len(got) != 0 {
			t.Errorf("messages before a second = %q", got)
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		p.reportScanned(1)
		time.Sleep(time.Second)
		synctest.Wait()
		p.reportScanned(1)
		time.Sleep(1500 * time.Millisecond)
		if err := p.stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		want := []string{
			"[0.00%] 0 files scanned: 0 assets (0.00 MiB) tagged, 0 assets (0.00 MiB) deleted.",
			"[25.00%] 1 files scanned: 0 assets (0.00 MiB) tagged, 0 assets (0.00 MiB) deleted.",
			"[50.00%] 2 files scanned: 0 assets (0.00 MiB) tagged, 0 assets (0.00 MiB) deleted.",
			"[50.00%] 2 files scanned: 0 assets (0.00 MiB) tagged, 0 assets (0.00 MiB) deleted.",
		}
		if got := infos(rec); !slices.Equal(got, want) {
			t.Errorf("messages = %q\nwant %q", got, want)
		}
		time.Sleep(time.Minute)
		if got := infos(rec); len(got) != len(want) {
			t.Errorf("%d messages after stop", len(got)-len(want))
		}
	})
}

// failingInfo fails every info message, and records the rest.
type failingInfo struct {
	toolkittest.Recorder
}

var errHost = errors.New("host failed")

func (h *failingInfo) Notify(ctx context.Context, msg iohost.Message) error {
	if msg.Level == iohost.LevelInfo {
		return errHost
	}
	return h.Recorder.Notify(ctx, msg)
}

// A report the host fails is returned when the printer stops, as a collection's pass returns it.
func TestPrinterHostError(t *testing.T) {
	p := newPrinter(iohelper.New(&failingInfo{}, iohost.ActionGC), 0, ActionTag)
	if err := p.stop(t.Context()); !errors.Is(err, errHost) {
		t.Errorf("stop = %v, want the host's error", err)
	}

	e := newEnv(t)
	e.defaultObjects()
	host := &failingInfo{}
	var err error
	synctest.Test(t, func(t *testing.T) {
		err = Collect(t.Context(), iohelper.New(host, iohost.ActionGC), envOf(), e.f.ConfigFor(region), Options{Action: ActionPrint, Type: TypeAll})
	})
	if !errors.Is(err, &cdkerr.Error{Code: "GarbageCollectionFailed"}) || !errors.Is(err, errHost) {
		t.Errorf("Collect = %v, want the host's error, wrapped", err)
	}
	if got := e.calls("ListImages"); got != 0 {
		t.Errorf("ListImages calls = %d, want none after the failed pass", got)
	}
}
