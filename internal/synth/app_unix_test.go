//go:build unix

package synth

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// Cancelling kills the app and the processes it started.
func TestFromAppCancel(t *testing.T) {
	work := t.TempDir()
	pidFile := filepath.Join(work, "cdk.out", "child.pid")
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for {
			if _, err := os.Stat(pidFile); err == nil {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	io, _ := newHelper()
	start := time.Now()
	_, err := FromApp(ctx, io, AppOptions{App: standInApp(t), WorkingDir: work, Env: map[string]string{"STANDIN": "sleep"}})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want one wrapping context.Canceled", err)
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("cancelling took %v", d)
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(string(b))
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("the app's child %d outlived the cancellation", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
	wantUnlocked(t, filepath.Join(work, "cdk.out"))
}
