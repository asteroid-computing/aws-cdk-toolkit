// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package assets

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Cancelling while the command's processes are forking still kills everything it started (G.10).
// Eight loops fork a child each as fast as they can, so the group kill lands while some fork is in flight.
// A child that finds the script gone escaped the kill: it would hold the output open for 3s and then write the late file.
func TestRunCancelledWhileForking(t *testing.T) {
	dir := t.TempDir()
	late := filepath.Join(dir, "late")
	tool := script(t, dir, "tool", `for i in 1 2 3 4 5 6 7 8; do
  while :; do sh -c 'kill -0 "$1" 2>/dev/null || { sleep 3; echo late > "$2"; }' child $$ '`+late+`'; done &
done
sleep 0.2
echo started
wait
`)
	ctx, cancel := context.WithCancel(t.Context())
	var cancelled time.Time
	_, err := run(ctx, []string{tool}, func(_ bool, text string) error {
		if text == "started" {
			cancelled = time.Now()
			cancel()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want the cancellation", err)
	}
	// A child that escaped the kill would hold the output open for its 3s sleep, and the bound sits above the second killGroup can spend draining the group.
	if d := time.Since(cancelled); d > 2*time.Second {
		t.Errorf("run took %v to return after cancellation", d)
	}
	time.Sleep(3500 * time.Millisecond)
	if _, err := os.Stat(late); err == nil {
		t.Error("a process the command started ran on after cancellation")
	}
}
