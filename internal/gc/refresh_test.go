// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package gc

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The BackgroundStackRefresh tests of upstream's garbage-collection.test.ts, on testing/synctest's clock rather than jest's fake timers.
// Upstream's three tests of its timer handles and its queue of waiters check JavaScript bookkeeping that the port doesn't have: a wait here holds a channel and a timer it stops, and no list of waiters; they become tests that waits which time out leave nothing behind that stops a later wait from working.

// startRefresher starts a refresher of e's stacks in the current bubble, and stops it when the test ends.
func (e *testEnv) startRefresher(t *testing.T) *refresher {
	t.Helper()
	r := newRefresher(cloudformation.NewFromConfig(e.f.ConfigFor(region)), iohelper.New(e.rec, iohost.ActionGC), &activeAssets{}, "")
	r.start(t.Context())
	t.Cleanup(r.stop)
	return r
}

var errTimeout = &cdkerr.Error{Code: "StackRefreshTimeout"}

func TestRefreshStartsAfterADelay(t *testing.T) {
	e := newEnv(t)
	synctest.Test(t, func(t *testing.T) {
		e.startRefresher(t)
		time.Sleep(refreshInterval - time.Millisecond)
		synctest.Wait()
		if got := e.calls("ListStacks"); got != 0 {
			t.Errorf("ListStacks calls before 5 minutes = %d, want 0", got)
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if got := e.calls("ListStacks"); got != 1 {
			t.Errorf("ListStacks calls at 5 minutes = %d, want 1", got)
		}
	})
}

func TestRefreshSchedulesTheNext(t *testing.T) {
	e := newEnv(t)
	synctest.Test(t, func(t *testing.T) {
		r := e.startRefresher(t)
		time.Sleep(refreshInterval)
		synctest.Wait()
		if got := e.calls("ListStacks"); got != 1 {
			t.Errorf("ListStacks calls = %d, want 1", got)
		}
		if got := r.active.snapshot(); len(got) != 2 {
			t.Errorf("active texts = %q, want the toolkit stack's, and the one the other two share", got)
		}
		time.Sleep(refreshInterval)
		synctest.Wait()
		if got := e.calls("ListStacks"); got != 2 {
			t.Errorf("ListStacks calls = %d, want 2", got)
		}
	})
}

// A refresh that takes longer than 5 minutes is followed by the next at once; a shorter one by the next 5 minutes after it began.
func TestRefreshScheduleAfterASlowRefresh(t *testing.T) {
	e := newEnv(t)
	var mu sync.Mutex
	delay := 6 * time.Minute
	var starts []time.Duration
	e.f.Handle("ListStacks", func(c awsfake.Call) awsfake.Response {
		mu.Lock()
		starts = append(starts, time.Since(epoch))
		d := delay
		delay = time.Minute
		mu.Unlock()
		time.Sleep(d)
		return e.cfn.Serve(c)
	})
	synctest.Test(t, func(t *testing.T) {
		e.startRefresher(t)
		time.Sleep(20 * time.Minute)
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		// 5 minutes; 11, when the first ended; 16, five after the second began.
		want := []time.Duration{5 * time.Minute, 11 * time.Minute, 16 * time.Minute}
		if len(starts) != len(want) {
			t.Fatalf("refreshes began at %v, want %v", starts, want)
		}
		for i := range want {
			if starts[i] != want[i] {
				t.Errorf("refreshes began at %v, want %v", starts, want)
			}
		}
	})
}

// A wait returns at once when the last refresh is no older than its horizon, the boundary included.
func TestNoOlderThanReturnsAtOnce(t *testing.T) {
	e := newEnv(t)
	synctest.Test(t, func(t *testing.T) {
		r := e.startRefresher(t)
		time.Sleep(refreshInterval) // the first refresh lands
		synctest.Wait()
		time.Sleep(2 * time.Minute)
		began := time.Now()
		if err := r.noOlderThan(t.Context(), 3*time.Minute); err != nil {
			t.Fatal(err)
		}
		if err := r.noOlderThan(t.Context(), 2*time.Minute); err != nil {
			t.Fatal(err)
		}
		if waited := time.Since(began); waited != 0 {
			t.Errorf("waited %v, want no wait", waited)
		}
	})
}

// A wait for a refresh older than its horizon returns when the next refresh lands.
func TestNoOlderThanWaitsForTheNextRefresh(t *testing.T) {
	e := newEnv(t)
	synctest.Test(t, func(t *testing.T) {
		r := e.startRefresher(t)
		time.Sleep(refreshInterval) // the first refresh lands
		synctest.Wait()
		time.Sleep(4 * time.Minute)
		began := time.Now()
		if err := r.noOlderThan(t.Context(), 3*time.Minute); err != nil {
			t.Fatal(err)
		}
		if waited := time.Since(began); waited != time.Minute {
			t.Errorf("waited %v, want the minute until the next refresh", waited)
		}
		// Its timer was stopped: waiting past it is quiet.
		time.Sleep(5 * time.Minute)
	})
}

// A wait from before the first refresh is measured from when the refresher was made.
func TestNoOlderThanFromTheStart(t *testing.T) {
	e := newEnv(t)
	synctest.Test(t, func(t *testing.T) {
		r := e.startRefresher(t)
		time.Sleep(time.Minute)
		if err := r.noOlderThan(t.Context(), time.Minute); err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		if err := r.noOlderThan(t.Context(), time.Minute-time.Millisecond); !errors.Is(err, errTimeout) {
			t.Errorf("error = %v, want StackRefreshTimeout", err)
		}
		if waited := time.Since(began); waited != time.Minute-time.Millisecond {
			t.Errorf("waited %v, want the wait's whole horizon", waited)
		}
	})
}

func TestNoOlderThanTimesOut(t *testing.T) {
	e := newEnv(t)
	synctest.Test(t, func(t *testing.T) {
		r := e.startRefresher(t)
		time.Sleep(refreshInterval)
		synctest.Wait()
		time.Sleep(2 * time.Minute)
		err := r.noOlderThan(t.Context(), 0)
		if !errors.Is(err, errTimeout) || err.Error() != "refreshStacks took too long; the background thread likely threw an error" {
			t.Errorf("error = %v, want StackRefreshTimeout", err)
		}
	})
}

// Many waits that time out leave nothing behind: a later wait still returns when the next refresh lands.
func TestNoOlderThanTimeoutsLeaveNothingBehind(t *testing.T) {
	e := newEnv(t)
	synctest.Test(t, func(t *testing.T) {
		r := e.startRefresher(t)
		time.Sleep(refreshInterval)
		synctest.Wait()
		time.Sleep(2 * time.Minute)
		var wg sync.WaitGroup
		errs := make([]error, 25)
		for i := range errs {
			wg.Go(func() { errs[i] = r.noOlderThan(t.Context(), 0) })
		}
		wg.Wait()
		for _, err := range errs {
			if !errors.Is(err, errTimeout) {
				t.Errorf("error = %v, want StackRefreshTimeout", err)
			}
		}
		time.Sleep(2 * time.Minute)
		began := time.Now()
		if err := r.noOlderThan(t.Context(), 3*time.Minute); err != nil {
			t.Errorf("a later wait: %v", err)
		}
		if waited := time.Since(began); waited != time.Minute {
			t.Errorf("a later wait waited %v, want the minute until the next refresh", waited)
		}
	})
}

func TestNoOlderThanCancelled(t *testing.T) {
	e := newEnv(t)
	synctest.Test(t, func(t *testing.T) {
		r := e.startRefresher(t)
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Minute, cancel)
		time.Sleep(2 * time.Minute)
		if err := r.noOlderThan(ctx, time.Minute); !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want the context's", err)
		}
	})
}

// stop cancels a refresh in progress and waits for it, and no refresh follows; the bubble's end checks that no goroutine is left.
func TestRefreshStopDuringARefresh(t *testing.T) {
	e := newEnv(t)
	synctest.Test(t, func(t *testing.T) {
		inFlight := make(chan struct{})
		e.f.Handle("ListStacks", func(c awsfake.Call) awsfake.Response {
			close(inFlight)
			time.Sleep(time.Hour)
			return e.cfn.Serve(c)
		})
		r := newRefresher(cloudformation.NewFromConfig(e.f.ConfigFor(region)), iohelper.New(e.rec, iohost.ActionGC), &activeAssets{}, "")
		r.start(t.Context())
		<-inFlight
		began := time.Now()
		r.stop()
		if got := e.calls("ListStacks"); got != 1 {
			t.Errorf("ListStacks calls = %d, want 1", got)
		}
		if waited := time.Since(began); waited != time.Hour {
			t.Errorf("stop waited %v, want the refresh's hour", waited)
		}
		time.Sleep(time.Hour)
		if got := e.calls("ListStacks"); got != 1 {
			t.Errorf("ListStacks calls after stop = %d, want 1", got)
		}
		r.stop() // stopping again is harmless
	})
}

// TestFailedRefreshFailsTheNextWait pins M.3-D8's fix: a failed background refresh is kept, and refreshing stops; the next wait returns its error at once, StackRefreshFailed with its cause, and so does a wait in progress when it fails, where upstream's failure is an unhandled rejection and the next wait times out after its whole horizon, StackRefreshTimeout.
func TestFailedRefreshFailsTheNextWait(t *testing.T) {
	validation := `<ErrorResponse><Error><Type>Sender</Type><Code>ValidationError</Code><Message>no</Message></Error></ErrorResponse>`
	wantFailed := func(t *testing.T, err error) {
		t.Helper()
		if !errors.Is(err, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "StackRefreshFailed"}) {
			t.Errorf("error = %v, want StackRefreshFailed", err)
		}
		if ae, ok := errors.AsType[smithy.APIError](err); !ok || ae.ErrorCode() != "ValidationError" {
			t.Errorf("error = %#v, want it to keep its cause", err)
		}
	}
	t.Run("the next wait", func(t *testing.T) {
		e := newEnv(t)
		e.f.OnError("ListStacks", http.StatusBadRequest, validation)
		synctest.Test(t, func(t *testing.T) {
			r := e.startRefresher(t)
			time.Sleep(11 * time.Minute)
			began := time.Now()
			wantFailed(t, r.noOlderThan(t.Context(), refreshHorizon))
			if waited := time.Since(began); waited != 0 {
				t.Errorf("waited %v, want none", waited)
			}
			// A wait that a fresh refresh would satisfy fails too.
			wantFailed(t, r.noOlderThan(t.Context(), time.Hour))
			if got := e.calls("ListStacks"); got != 1 {
				t.Errorf("ListStacks calls = %d, want 1, with no refresh after the failure", got)
			}
		})
	})
	t.Run("a wait in progress", func(t *testing.T) {
		e := newEnv(t)
		e.f.OnError("ListStacks", http.StatusBadRequest, validation)
		synctest.Test(t, func(t *testing.T) {
			r := e.startRefresher(t)
			// At 4 minutes, the last refresh is older than 3, so the wait waits up to 3 minutes; the refresh at 5 fails.
			time.Sleep(4 * time.Minute)
			began := time.Now()
			wantFailed(t, r.noOlderThan(t.Context(), 3*time.Minute))
			if waited := time.Since(began); waited != time.Minute {
				t.Errorf("waited %v, want a minute, until the refresh failed", waited)
			}
		})
	})
}
