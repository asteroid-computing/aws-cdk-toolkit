// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

//go:build unix

package synth

import (
	"context"
	"errors"
	"fmt"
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
			if _, err := readPID(pidFile); err == nil {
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
	pid, err := readPID(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("the app's child %d outlived the cancellation", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
	wantUnlocked(t, filepath.Join(work, "cdk.out"))
}

// readPID reads the PID the stand-in app recorded in file.
// It fails unless the file holds a positive PID: Kill(0, 0) would signal the test's own process group, and always succeed.
func readPID(file string) (int, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(string(b))
	if err != nil {
		return 0, err
	}
	if pid <= 0 {
		return 0, fmt.Errorf("%s holds %d, not a PID", file, pid)
	}
	return pid, nil
}
