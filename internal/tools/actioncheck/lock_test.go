// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/lock"
)

const testManifest = `{"version": "54.0.0", "artifacts": {"Interop": {"type": "aws:cloudformation:stack", "environment": "aws://unknown-account/unknown-region", "properties": {"templateFile": "Interop.template.json"}}}}`

func writeAssembly(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"manifest.json": testManifest, "Interop.template.json": `{"Resources": {}}`} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func lockFiles(t *testing.T, dir string) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(dir, "*.lock"))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestLockHold(t *testing.T) {
	dir := t.TempDir()
	writeAssembly(t, dir)
	stdin, release := io.Pipe()
	out, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- lockCheck(t.Context(), []string{"-dir", dir, "-hold"}, stdin, outW)
		outW.Close()
	}()
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != `{"ok":true,"held":true}`+"\n" {
		t.Fatalf("first line = %q, %v", line, err)
	}

	// While it holds the read lock, nobody may write, and another reader may read.
	var e *cdkerr.Error
	if _, err := lock.Write(dir); !errors.As(err, &e) || e.Code != "ConcurrentReadLock" {
		t.Errorf("Write while held = %v, want ConcurrentReadLock", err)
	}
	r, err := lock.Read(dir)
	if err != nil {
		t.Errorf("Read while held = %v, want another reader allowed", err)
	} else if err := r.Release(); err != nil {
		t.Error(err)
	}
	select {
	case err := <-done:
		t.Fatalf("returned before stdin closed: %v", err)
	default:
	}

	release.Close()
	go io.Copy(io.Discard, out)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if found := lockFiles(t, dir); len(found) != 0 {
		t.Errorf("lock files left: %v", found)
	}
}

func TestLockRefused(t *testing.T) {
	dir := t.TempDir()
	writeAssembly(t, dir)
	w, err := lock.Write(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Release()
	var out bytes.Buffer
	if err := lockCheck(t.Context(), []string{"-dir", dir}, nil, &out); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.HasPrefix(got, `{"code":"ConcurrentWriteLock","error":"`) {
		t.Errorf("refused read = %s", got)
	}

	if runtime.GOOS == "windows" {
		return
	}
	// The app is refused before it runs.
	ran := filepath.Join(t.TempDir(), "ran")
	out.Reset()
	if err := lockCheck(t.Context(), []string{"-app", "touch " + ran, "-out", dir}, nil, &out); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.HasPrefix(got, `{"code":"ConcurrentWriteLock","error":"`) {
		t.Errorf("refused app = %s", got)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the app ran despite the lock")
	}
}

func TestLockApp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the app is a POSIX shell command")
	}
	dir := filepath.Join(t.TempDir(), "cdk.out")
	app := `printf '%s' '` + testManifest + `' > "$CDK_OUTDIR/manifest.json" && printf '{}' > "$CDK_OUTDIR/Interop.template.json"`
	var out bytes.Buffer
	if err := lockCheck(t.Context(), []string{"-app", app, "-out", dir}, nil, &out); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != `{"ok":true}`+"\n" {
		t.Errorf("result = %s", got)
	}
	if found := lockFiles(t, dir); len(found) != 0 {
		t.Errorf("lock files left: %v", found)
	}

	// Anything but a lock failure is an error.
	if err := lockCheck(t.Context(), []string{"-app", "exit 3", "-out", dir}, nil, &out); err == nil {
		t.Error("a failing app is not an error")
	}
	for _, args := range [][]string{nil, {"-dir", dir, "-app", "x"}, {"-app", "x"}, {"-app", "x", "-out", dir, "-hold"}} {
		if err := lockCheck(t.Context(), args, nil, &out); err == nil || !strings.HasPrefix(err.Error(), "usage:") {
			t.Errorf("lockCheck(%q) = %v, want the usage", args, err)
		}
	}
}
