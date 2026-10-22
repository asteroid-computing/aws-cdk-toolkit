// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package lock

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// wantLockErr checks that err is a lock error with the given code whose message contains want.
func wantLockErr(t *testing.T, err error, code, want string) {
	t.Helper()
	var e *cdkerr.Error
	if !errors.As(err, &e) || !errors.Is(err, cdkerr.ErrLock) || e.Code != code || !strings.Contains(err.Error(), want) {
		t.Errorf("error = %v, want a lock error with code %s containing %q", err, code, want)
	}
}

func mustWrite(t *testing.T, dir string) *Lock {
	t.Helper()
	l, err := Write(dir)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	return l
}

func mustRead(t *testing.T, dir string) *Lock {
	t.Helper()
	l, err := Read(dir)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	return l
}

func mustRelease(t *testing.T, l *Lock) {
	t.Helper()
	if err := l.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
}

func files(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func writeFile(t *testing.T, dir, name, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The tests below, up to TestIndependentReaders, are ported from upstream's rwlock.test.ts.

func TestWriterExcludesOtherLocks(t *testing.T) {
	dir := t.TempDir()
	w := mustWrite(t, dir)
	defer mustRelease(t, w)

	_, err := Write(dir)
	wantLockErr(t, err, "ConcurrentWriteLock", "currently synthing")
	_, err = Read(dir)
	wantLockErr(t, err, "ConcurrentWriteLock", "currently synthing")
}

func TestReaderAllowsReadersNotWriters(t *testing.T) {
	dir := t.TempDir()
	r := mustRead(t, dir)
	defer mustRelease(t, r)

	_, err := Write(dir)
	wantLockErr(t, err, "ConcurrentReadLock", "currently reading")
	mustRelease(t, mustRead(t, dir))
}

func TestToRead(t *testing.T) {
	dir := t.TempDir()
	w := mustWrite(t, dir)
	r, err := w.ToRead()
	if err != nil {
		t.Fatal(err)
	}
	if got := files(t, dir); len(got) != 1 || !strings.HasPrefix(got[0], "read.") {
		t.Errorf("after ToRead the directory holds %q, want one reader file", got)
	}
	mustRelease(t, mustRead(t, dir))
	_, err = Write(dir)
	wantLockErr(t, err, "ConcurrentReadLock", "currently reading")
	mustRelease(t, r)
	if got := files(t, dir); len(got) != 0 {
		t.Errorf("after releasing, the directory holds %q", got)
	}

	if _, err := w.ToRead(); err == nil {
		t.Error("ToRead of a converted lock succeeded")
	}
	if _, err := r.ToRead(); err == nil {
		t.Error("ToRead of a read lock succeeded")
	}
}

// Releasing twice deletes nothing the second time, even a lock another holder has taken since.
func TestReleaseTwice(t *testing.T) {
	dir := t.TempDir()
	w := mustWrite(t, dir)
	mustRelease(t, w)
	other := mustWrite(t, dir)
	mustRelease(t, w)
	if _, err := Read(dir); err == nil {
		t.Error("releasing a write lock twice deleted the next writer's lock")
	}
	mustRelease(t, other)

	r := mustRead(t, dir)
	mustRelease(t, r)
	mustRelease(t, r)
}

// In containers the CLI often gets the same PID on every run, so a lock file from a killed run looks like it belongs to a live process: this one.
func TestSamePIDLeftovers(t *testing.T) {
	pid := strconv.Itoa(os.Getpid())
	for _, name := range []string{"synth.lock", "read." + pid + ".1.lock"} {
		dir := t.TempDir()
		writeFile(t, dir, name, pid)
		mustRelease(t, mustWrite(t, dir))
		if got := files(t, dir); len(got) != 0 {
			t.Errorf("%s: the directory holds %q after the stale lock was cleaned up", name, got)
		}
	}

	// Locks this process holds still block.
	dir := t.TempDir()
	r := mustRead(t, dir)
	_, err := Write(dir)
	wantLockErr(t, err, "ConcurrentReadLock", "currently reading")
	mustRelease(t, r)
}

func TestIndependentReaders(t *testing.T) {
	dir := t.TempDir()
	r1 := mustRead(t, dir)
	r2 := mustRead(t, dir)
	mustRelease(t, r2)
	_, err := Write(dir)
	wantLockErr(t, err, "ConcurrentReadLock", "currently reading")
	mustRelease(t, r1)
}

// livePID is the PID of a process that outlives the test: the one that started it.
func livePID() int {
	return os.Getppid()
}

// deadPID is the PID of a process that has exited.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.ProcessState.Pid()
}

// Lock files written as upstream writes them, by another process, are honoured.
func TestUpstreamFiles(t *testing.T) {
	live := strconv.Itoa(livePID())

	dir := t.TempDir()
	writeFile(t, dir, "synth.lock", live)
	_, err := Write(dir)
	wantLockErr(t, err, "ConcurrentWriteLock", "PID="+live)
	_, err = Read(dir)
	wantLockErr(t, err, "ConcurrentWriteLock", "PID="+live)

	dir = t.TempDir()
	writeFile(t, dir, "read."+live+".7.lock", live)
	writeFile(t, dir, "read."+live+".8.lock", live)
	_, err = Write(dir)
	wantLockErr(t, err, "ConcurrentReadLock", fmt.Sprintf("PID=%s,%s", live, live))
	mustRelease(t, mustRead(t, dir))

	// A dead process's locks are stale, and are cleaned up.
	dead := strconv.Itoa(deadPID(t))
	dir = t.TempDir()
	writeFile(t, dir, "synth.lock", dead)
	writeFile(t, dir, "read."+dead+".1.lock", dead)
	writeFile(t, dir, "unrelated.lock", "1")
	mustRelease(t, mustWrite(t, dir))
	if got := files(t, dir); !slices.Equal(got, []string{"unrelated.lock"}) {
		t.Errorf("after cleaning up a dead process's locks the directory holds %q", got)
	}

	// An empty synth.lock is no writer, as upstream reads it.
	dir = t.TempDir()
	writeFile(t, dir, "synth.lock", "")
	mustRelease(t, mustRead(t, dir))
}

// The files this package writes have upstream's names and contents, and parse as upstream parses them.
func TestOwnFilesMatchUpstream(t *testing.T) {
	dir := t.TempDir()
	pid := strconv.Itoa(os.Getpid())

	w := mustWrite(t, dir)
	b, err := os.ReadFile(filepath.Join(dir, "synth.lock"))
	if err != nil || string(b) != pid {
		t.Errorf("synth.lock holds %q, %v; want %q with no newline", b, err, pid)
	}
	r, err := w.ToRead()
	if err != nil {
		t.Fatal(err)
	}
	defer mustRelease(t, r)
	got := files(t, dir)
	upstream := regexp.MustCompile(`^read\.([^.]+)\.[^.]+\.lock$`)
	if len(got) != 1 {
		t.Fatalf("the directory holds %q, want one reader file", got)
	}
	if m := upstream.FindStringSubmatch(got[0]); m == nil || m[1] != pid {
		t.Errorf("reader file %q does not carry this process's PID as upstream reads it", got[0])
	}
	if b, err := os.ReadFile(filepath.Join(dir, got[0])); err != nil || string(b) != pid {
		t.Errorf("reader file holds %q, %v; want %q", b, err, pid)
	}
}

// After ToRead, releasing the original write lock leaves alone a synth.lock another process has taken.
func TestReleaseAfterToRead(t *testing.T) {
	dir := t.TempDir()
	w := mustWrite(t, dir)
	r, err := w.ToRead()
	if err != nil {
		t.Fatal(err)
	}
	mustRelease(t, r)
	writeFile(t, dir, "synth.lock", strconv.Itoa(livePID()))
	mustRelease(t, w)
	if _, err := os.Stat(filepath.Join(dir, "synth.lock")); err != nil {
		t.Errorf("releasing a converted write lock deleted another process's synth.lock: %v", err)
	}
}

func TestReadNeverCreatesTheDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cdk.oot")
	if _, err := Read(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Read of a missing directory: error = %v, want one wrapping ErrNotExist", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Read created the directory: %v", err)
	}

	// Write does create it.
	dir = filepath.Join(t.TempDir(), "a", "cdk.out")
	mustRelease(t, mustWrite(t, dir))
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("Write did not create the directory: %v", err)
	}
}

func TestInvalidPIDsAreStale(t *testing.T) {
	for _, contents := range []string{"0", "-5", "abc", "-1"} {
		dir := t.TempDir()
		writeFile(t, dir, "synth.lock", contents)
		mustRelease(t, mustWrite(t, dir))
	}
	dir := t.TempDir()
	writeFile(t, dir, "read.x.1.lock", "")
	writeFile(t, dir, "read.0.1.lock", "")
	mustRelease(t, mustWrite(t, dir))
	if got := files(t, dir); len(got) != 0 {
		t.Errorf("readers with invalid PIDs were left: %q", got)
	}
}

// PID 1 belongs to init or launchd, which other users may not signal: its lock is alive, not stale.
func TestUnsignallableProcessIsAlive(t *testing.T) {
	if runtime.GOOS != "windows" && !processExists(1) {
		t.Fatal("processExists(1) = false")
	}
	if processExists(deadPID(t)) {
		t.Error("processExists of an exited process = true")
	}
}

func TestParseInt(t *testing.T) {
	for s, want := range map[string]int{"123": 123, "  42": 42, "12abc": 12, "+7": 7, "-3": -3, "": 0, "abc": 0, "-": 0, "99999999999999999999": 0} {
		if got := parseInt(s); got != want {
			t.Errorf("parseInt(%q) = %d, want %d", s, got, want)
		}
	}
}
