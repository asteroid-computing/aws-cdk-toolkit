// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package synth

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Cancelling while the app's processes are forking still kills everything it started (G.10).
// Eight loops fork a child each as fast as they can, so the group kill lands while some fork is in flight.
// A child that finds the shell gone escaped the kill: it would hold the output open for 2s and then write the late file.
func TestShellCommandCancelledWhileForking(t *testing.T) {
	late := filepath.Join(t.TempDir(), "late")
	ctx, cancel := context.WithCancel(t.Context())
	cmd := shellCommand(ctx, `for i in 1 2 3 4 5 6 7 8; do
  while :; do sh -c 'kill -0 "$1" 2>/dev/null || { sleep 2; echo late > "$2"; }' child $$ '`+late+`'; done &
done
sleep 0.2
echo started
wait
`, nil)
	cmd.WaitDelay = 5 * time.Second
	out := &cancelOn{text: "started\n", cancel: cancel}
	cmd.Stdout = out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Error("Wait() = nil, want the kill's error")
	}
	// A child that escaped the kill would hold the output open for its 2s sleep.
	if d := time.Since(out.at()); d > time.Second {
		t.Errorf("Wait took %v to return after cancellation", d)
	}
	time.Sleep(2500 * time.Millisecond)
	if _, err := os.Stat(late); err == nil {
		t.Error("a process the app started ran on after cancellation")
	}
}

// cancelOn is a writer that calls cancel, and records when, once text has been written to it.
type cancelOn struct {
	text   string
	cancel context.CancelFunc

	mu        sync.Mutex
	buf       bytes.Buffer
	cancelled time.Time
}

func (w *cancelOn) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	if w.cancelled.IsZero() && strings.Contains(w.buf.String(), w.text) {
		w.cancelled = time.Now()
		w.cancel()
	}
	return len(p), nil
}

func (w *cancelOn) at() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cancelled
}
