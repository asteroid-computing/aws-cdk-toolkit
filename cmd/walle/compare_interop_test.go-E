// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestInteropEnv(t *testing.T) {
	env := interopEnv([]string{"PATH=/bin", "HOME=/home/x", "AWS_PROFILE=spaceport", "AWS_ACCESS_KEY_ID=AKIA", "aws_secret_access_key=x", "AWS_EC2_METADATA_SERVICE_ENDPOINT=http://169.254.169.254", "AWS_EC2_METADATA_DISABLED=false", "CDK_DEFAULT_ACCOUNT=123", "CDK_DEFAULT_REGION=eu-west-2", "CDK_DEBUG=true"}, "/w")
	want := []string{"PATH=/bin", "HOME=/home/x", "CDK_DEBUG=true", "AWS_CONFIG_FILE=/w/aws-empty", "AWS_SHARED_CREDENTIALS_FILE=/w/aws-empty", "AWS_EC2_METADATA_DISABLED=true", "CDK_DISABLE_CLI_TELEMETRY=true", "CDK_DISABLE_VERSION_CHECK=true"}
	if runtime.GOOS == "windows" {
		return // the paths are joined with backslashes; the step doesn't run there
	}
	if !slices.Equal(env, want) {
		t.Errorf("interopEnv =\n%s\nwant\n%s", strings.Join(env, "\n"), strings.Join(want, "\n"))
	}
}

func TestCLILockError(t *testing.T) {
	tests := []struct{ out, code, pids string }{
		{"\n❌ Another CLI (PID=4242) is currently synthing to /tmp/x/cdk.out. Invoke the CLI in sequence, or use '--output' to synth into different directories.\n", "ConcurrentWriteLock", "4242"},
		{"Other CLIs (PID=17) are currently reading from /tmp/x/cdk.out. Invoke the CLI in sequence, or use '--output' to synth into different directories.", "ConcurrentReadLock", "17"},
		{"Other CLIs (PID=17,18) are currently reading from cdk.out.", "ConcurrentReadLock", "17,18"},
		{"another CLI (PID=4242) is currently synthing to x", "", ""},
		{"Subprocess exited with error 1", "", ""},
	}
	for _, tt := range tests {
		if code, pids := cliLockError(tt.out); code != tt.code || pids != tt.pids {
			t.Errorf("cliLockError(%q) = %q, %q; want %q, %q", tt.out, code, pids, tt.code, tt.pids)
		}
	}
}

func TestParseLockResult(t *testing.T) {
	r, ok := parseLockResult(`{"code":"ConcurrentWriteLock","error":"another CLI (PID=1) is currently synthing to d"}` + "\n")
	if !ok || r.Code != "ConcurrentWriteLock" || r.OK {
		t.Errorf("parseLockResult = %+v, %v", r, ok)
	}
	if r, ok := parseLockResult(`{"ok":true,"held":true}` + "\n" + "more"); !ok || !r.OK || !r.Held {
		t.Errorf("parseLockResult = %+v, %v", r, ok)
	}
	if _, ok := parseLockResult("not json\n"); ok {
		t.Error("parseLockResult accepted a line that isn't JSON")
	}
}

// fakeTool writes a shell script standing in for the CLI or actioncheck.
func fakeTool(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func newTestInterop(t *testing.T) (*interop, *interopCase) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the apps are POSIX shell scripts")
	}
	work := t.TempDir()
	x := &interop{work: work, env: interopEnv(os.Environ(), work)}
	c, err := x.newCase("case")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.cleanUp)
	return x, c
}

// TestBlockingApp runs the blocking app under a fake tool, a shell that sets CDK_OUTDIR as both tools do, through the ready and release protocol.
func TestBlockingApp(t *testing.T) {
	x, c := newTestInterop(t)
	tool, err := x.start(c, "sh", "-c", `CDK_OUTDIR="$1" "$2"`, "tool", c.out, c.app)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.ready(tool); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(c.out, "manifest.json")) || !tool.running() {
		t.Fatal("the app went on before it was released")
	}
	if err := c.release(); err != nil {
		t.Fatal(err)
	}
	if err := tool.finish(nil); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(c.out, "manifest.json"))
	if err != nil || string(got) != interopManifest {
		t.Errorf("manifest = %s, %v", got, err)
	}
	if err := c.notRan(); err != nil {
		t.Error(err)
	}
	if err := c.noLocks(); err != nil {
		t.Error(err)
	}

	// The quick app runs at once, and leaves its mark.
	if _, stderr, err := capture(c.dir, append(x.env, "CDK_OUTDIR="+c.out), c.quick); err != nil {
		t.Fatal(err, stderr)
	}
	if c.notRan() == nil {
		t.Error("notRan doesn't see that the quick app ran")
	}
	if err := os.WriteFile(filepath.Join(c.out, "synth.lock"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if c.noLocks() == nil {
		t.Error("noLocks doesn't see synth.lock")
	}
}

func TestWaitForExit(t *testing.T) {
	x, c := newTestInterop(t)
	tool, err := x.start(c, "sh", "-c", "echo broken >&2; exit 2")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.ready(tool); err == nil || !strings.Contains(err.Error(), "exited before the app to start") || !strings.Contains(err.Error(), "broken") {
		t.Errorf("ready = %v, want the tool's exit and its last line", err)
	}
}

func TestRefused(t *testing.T) {
	x, c := newTestInterop(t)
	write := `echo "Another CLI (PID=$1) is currently synthing to $2. Invoke the CLI in sequence." >&2; exit 1`
	x.cdk = fakeTool(t, x.work, "cdk", write)
	if err := x.cliRefused(c, "ConcurrentWriteLock", 77, "77", c.out); err != nil {
		t.Errorf("cliRefused = %v", err)
	}
	if err := x.cliRefused(c, "ConcurrentWriteLock", 78, "77", c.out); err == nil {
		t.Error("cliRefused accepted another process's PID")
	}
	if err := x.cliRefused(c, "ConcurrentReadLock", 77, "77", c.out); err == nil {
		t.Error("cliRefused accepted the other lock error")
	}
	x.cdk = fakeTool(t, x.work, "cdk-ok", "exit 0")
	if err := x.cliRefused(c, "ConcurrentWriteLock", 77); err == nil || !strings.Contains(err.Error(), "succeeded") {
		t.Errorf("cliRefused of a success = %v", err)
	}
	x.cdk = fakeTool(t, x.work, "cdk-ran", `: > "`+filepath.Join(c.dir, "ran")+`"; `+write)
	if err := x.cliRefused(c, "ConcurrentWriteLock", 77, "77", c.out); err == nil || !strings.Contains(err.Error(), "the app ran") {
		t.Errorf("cliRefused of a tool that ran the app = %v", err)
	}
	os.Remove(filepath.Join(c.dir, "ran"))

	// actioncheck lock's arguments follow "lock"; the fake echoes a refusal naming the PID it is given.
	x.helper = fakeTool(t, x.work, "actioncheck", `echo "{\"code\":\"ConcurrentReadLock\",\"error\":\"other CLIs (PID=$2) are currently reading from d\"}"`)
	if err := x.toolkitRefused(c, "ConcurrentReadLock", 5, "5"); err != nil {
		t.Errorf("toolkitRefused = %v", err)
	}
	if err := x.toolkitRefused(c, "ConcurrentWriteLock", 5, "5"); err == nil {
		t.Error("toolkitRefused accepted the other lock error")
	}
	if err := x.toolkitRefused(c, "ConcurrentReadLock", 5, "55"); err == nil {
		t.Error("toolkitRefused accepted another process's PID")
	}
	x.helper = fakeTool(t, x.work, "actioncheck-ok", `echo '{"ok":true}'`)
	if err := x.toolkitRefused(c, "ConcurrentReadLock", 5, "5"); err == nil {
		t.Error("toolkitRefused accepted a success")
	}
}
