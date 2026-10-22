// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/upstream"
)

// compareInteropCmd catches the toolkit and the CDK CLI each holding the lock on a cloud assembly directory while the other tries to take it (L.3-D2, #89).
//
// Both use upstream's RWLock files, synth.lock for the writer and read.<pid>.<n>.lock for each reader, so each must refuse to synthesize into, or read, a directory the other holds.
// The CLI takes the write lock on its output directory before it runs an app (exec.ts:96-97), and a read lock on an assembly directory given as its app (exec.ts:57-63); contention fails at once, with ConcurrentWriteLock (rwlock.ts:118) or ConcurrentReadLock (rwlock.ts:51).
//
// Each case runs an app that blocks: a shell script that creates a ready file, waits for a release file, then writes a minimal assembly.
// walle starts one tool on it, waits for the ready file, runs the other, then releases the app:
//
//   - the CLI writes: while `cdk synth` runs the app, the toolkit's Synth from the directory, and from an app into it, are refused with the CLI's PID;
//   - the toolkit writes: while its Synth runs the app, `cdk ls --app <dir>` and `cdk synth --output <dir>` are refused with the toolkit's PID;
//   - the toolkit reads: while it holds the assembly Synth returned from the directory, `cdk synth --output <dir>` is refused with its PID, and `cdk ls --app <dir>`, another reader, succeeds.
//
// A refused tool never runs its app, and after each case no lock file is left.
// The toolkit's side is `actioncheck lock`, built once into the work directory.
//
// It needs Node and the pinned CLI, but no AWS: the CLI looks up the default account before it reads or runs anything (exec.ts:41), so it runs without any AWS setting of the machine's, with empty configuration and credentials files and instance metadata off, and finds no credentials to call AWS with.
// The toolkit's app gets no default environment and makes no lookups.
// --cli-reads-only runs only the cases in which the CLI reads an assembly directory, never running an app.
type compareInteropCmd struct {
	CLIReadsOnly bool `name:"cli-reads-only" help:"Run only the cases in which the CLI reads an assembly directory, so that it never runs an app."`
}

// interopManifest is the minimal assembly each app writes: one stack, with an empty template.
const interopManifest = `{"version": "54.0.0", "artifacts": {"Interop": {"type": "aws:cloudformation:stack", "environment": "aws://unknown-account/unknown-region", "properties": {"templateFile": "Interop.template.json"}}}}`

// writeAssemblyScript is the shell that writes [interopManifest] and its template into CDK_OUTDIR.
const writeAssemblyScript = `printf '%s' '` + interopManifest + `' > "$CDK_OUTDIR/manifest.json"
printf '%s' '{"Resources": {}}' > "$CDK_OUTDIR/Interop.template.json"
`

// blockingApp creates ready beside itself, waits for release there, and then writes the assembly; it gives up after a minute, so a failed run leaves nothing waiting.
const blockingApp = `#!/bin/sh
dir=$(dirname "$0")
: > "$dir/ready"
i=0
while [ ! -e "$dir/release" ]; do
  i=$((i + 1))
  if [ "$i" -gt 600 ]; then echo "blocking app: never released" >&2; exit 1; fi
  sleep 0.1
done
` + writeAssemblyScript

// quickApp records that it ran, then writes the assembly; the tool a lock refuses must never run it.
const quickApp = `#!/bin/sh
: > "$(dirname "$0")/ran"
` + writeAssemblyScript

// interopTimeout bounds each wait: for an app to start, and for a tool to finish once released.
const interopTimeout = time.Minute

func (c *compareInteropCmd) Run(r *repo) error {
	if runtime.GOOS == "windows" {
		return errors.New("compare interop runs its apps as POSIX shell scripts")
	}
	cdk, err := pinnedCDK(r)
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "walle-interop-")
	if err != nil {
		return err
	}
	x := &interop{cdk: cdk, work: work, readsOnly: c.CLIReadsOnly, env: interopEnv(os.Environ(), work)}
	if err := os.WriteFile(filepath.Join(work, "aws-empty"), nil, 0o644); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "==> building actioncheck")
	x.helper = filepath.Join(work, "actioncheck")
	if err := run(r.root, "go", "build", "-o", x.helper, "./internal/tools/actioncheck"); err != nil {
		return err
	}

	cases := []struct {
		name string
		run  func(*interopCase) error
		cli  bool // the CLI runs an app
	}{
		{"the CLI writes", x.cliWrites, true},
		{"the toolkit writes", x.toolkitWrites, false},
		{"the toolkit reads", x.toolkitReads, false},
	}
	for _, tc := range cases {
		if tc.cli && x.readsOnly {
			fmt.Fprintf(os.Stderr, "==> %s: skipped, since the CLI would run an app\n", tc.name)
			continue
		}
		fmt.Fprintf(os.Stderr, "==> %s (cdk %s)\n", tc.name, upstream.CLIVersion)
		ic, err := x.newCase(strings.ReplaceAll(tc.name, " ", "-"))
		if err != nil {
			return err
		}
		if err := tc.run(ic); err != nil {
			x.fail("%s: %v", tc.name, err)
		}
		ic.cleanUp()
	}
	if len(x.failures) > 0 {
		for _, f := range x.failures {
			fmt.Fprintln(os.Stderr, f)
		}
		return fmt.Errorf("%d of %d lock checks failed; the cases are in %s", len(x.failures), x.checks, work)
	}
	os.RemoveAll(work)
	fmt.Fprintf(os.Stderr, "walle: %d lock checks between the toolkit and the CLI %s passed\n", x.checks, upstream.CLIVersion)
	return nil
}

// interopEnv returns the environment both tools run in: environ without any AWS or default-environment setting, with empty AWS configuration and credentials files in work, instance metadata off, and the CLI's telemetry and version check off.
// Whatever credentials the machine holds, neither tool finds any, so neither calls AWS.
func interopEnv(environ []string, work string) []string {
	var env []string
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		if !strings.HasPrefix(strings.ToUpper(k), "AWS_") && !strings.HasPrefix(k, "CDK_DEFAULT_") {
			env = append(env, kv)
		}
	}
	empty := filepath.Join(work, "aws-empty")
	return append(env,
		"AWS_CONFIG_FILE="+empty,
		"AWS_SHARED_CREDENTIALS_FILE="+empty,
		"AWS_EC2_METADATA_DISABLED=true",
		"CDK_DISABLE_CLI_TELEMETRY=true",
		"CDK_DISABLE_VERSION_CHECK=true",
	)
}

// interop is one run of the step.
type interop struct {
	cdk, helper, work string
	env               []string
	readsOnly         bool
	checks            int
	failures          []string
}

func (x *interop) fail(format string, args ...any) {
	x.failures = append(x.failures, fmt.Sprintf(format, args...))
}

// check counts one check, and records its failure, if it has one.
func (x *interop) check(name string, err error) {
	x.checks++
	if err != nil {
		x.fail("%s: %v", name, err)
	}
}

// interopCase is one case's directory: its two apps, the files the blocking one waits on, and the assembly directory both tools contend for.
type interopCase struct {
	dir, app, quick, out string
	procs                []*proc
}

func (x *interop) newCase(name string) (*interopCase, error) {
	dir := filepath.Join(x.work, name)
	c := &interopCase{dir: dir, app: filepath.Join(dir, "app.sh"), quick: filepath.Join(dir, "quick.sh"), out: filepath.Join(dir, "cdk.out")}
	if err := os.MkdirAll(c.out, 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(c.app, []byte(blockingApp), 0o755); err != nil {
		return nil, err
	}
	return c, os.WriteFile(c.quick, []byte(quickApp), 0o755)
}

// release lets the blocking app finish.
func (c *interopCase) release() error {
	return os.WriteFile(filepath.Join(c.dir, "release"), nil, 0o644)
}

// cleanUp releases the app and kills whatever is still running.
func (c *interopCase) cleanUp() {
	c.release()
	for _, p := range c.procs {
		p.kill()
	}
}

// ready waits for the blocking app to start under p.
func (c *interopCase) ready(p *proc) error {
	return waitFor(func() bool { return exists(filepath.Join(c.dir, "ready")) }, p, "the app to start")
}

// notRan fails if the quick app ran.
func (c *interopCase) notRan() error {
	if exists(filepath.Join(c.dir, "ran")) {
		return errors.New("the app ran, although the directory was locked")
	}
	return nil
}

// noLocks fails if a lock file is left in the assembly directory.
func (c *interopCase) noLocks() error {
	found, err := filepath.Glob(filepath.Join(c.out, "*.lock"))
	if err != nil || len(found) > 0 {
		return fmt.Errorf("lock files left behind: %v %v", found, err)
	}
	return nil
}

// start starts a tool in the case's directory, whose standard input is a pipe walle holds.
func (x *interop) start(c *interopCase, name string, args ...string) (*proc, error) {
	p, err := startProc(c.dir, x.env, name, args...)
	if err == nil {
		c.procs = append(c.procs, p)
	}
	return p, err
}

// cliWrites: while `cdk synth` runs the blocking app, the toolkit can neither read the directory nor synthesize into it.
func (x *interop) cliWrites(c *interopCase) error {
	cli, err := x.start(c, x.cdk, "synth", "--app", c.app, "--output", c.out, "--quiet", "--no-notices")
	if err != nil {
		return err
	}
	if err := c.ready(cli); err != nil {
		return err
	}
	x.check("the toolkit's Synth from the directory", x.toolkitRefused(c, "ConcurrentWriteLock", cli.pid(), "-dir", c.out))
	x.check("the toolkit's Synth from an app into the directory", x.toolkitRefused(c, "ConcurrentWriteLock", cli.pid(), "-app", c.quick, "-out", c.out))
	if err := c.release(); err != nil {
		return err
	}
	x.check("cdk synth once released", cli.finish(nil))
	x.check("no lock left", c.noLocks())
	return nil
}

// toolkitWrites: while the toolkit's Synth runs the blocking app, the CLI can neither read the directory nor synthesize into it.
func (x *interop) toolkitWrites(c *interopCase) error {
	tk, err := x.start(c, x.helper, "lock", "-app", c.app, "-out", c.out)
	if err != nil {
		return err
	}
	if err := c.ready(tk); err != nil {
		return err
	}
	x.check("cdk ls --app <dir>", x.cliRefused(c, "ConcurrentWriteLock", tk.pid(), "ls", "--app", c.out))
	if !x.readsOnly {
		x.check("cdk synth --output <dir>", x.cliRefused(c, "ConcurrentWriteLock", tk.pid(), "synth", "--app", c.quick, "--output", c.out, "--quiet"))
	}
	if err := c.release(); err != nil {
		return err
	}
	x.check("the toolkit's Synth once released", tk.finish(func(r actionLockResult) bool { return r.OK }))
	x.check("no lock left", c.noLocks())
	return nil
}

// toolkitReads: while the toolkit holds an assembly read from the directory, the CLI can't synthesize into it, but can read it.
func (x *interop) toolkitReads(c *interopCase) error {
	if err := os.WriteFile(filepath.Join(c.out, "manifest.json"), []byte(interopManifest), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(c.out, "Interop.template.json"), []byte(`{"Resources": {}}`), 0o644); err != nil {
		return err
	}
	tk, err := x.start(c, x.helper, "lock", "-dir", c.out, "-hold")
	if err != nil {
		return err
	}
	if err := waitFor(func() bool { r, ok := tk.result(); return ok && r.Held }, tk, "the toolkit to hold the read lock"); err != nil {
		return err
	}
	if !x.readsOnly {
		x.check("cdk synth --output <dir>", x.cliRefused(c, "ConcurrentReadLock", tk.pid(), "synth", "--app", c.quick, "--output", c.out, "--quiet"))
	}
	x.check("cdk ls --app <dir>, another reader", func() error {
		out, stderr, err := capture(c.dir, x.env, x.cdk, "ls", "--app", c.out, "--no-notices")
		if err != nil || strings.TrimSpace(out) != "Interop" {
			return fmt.Errorf("listed %q, %v: %s", out, err, lastLine(stderr))
		}
		return nil
	}())
	tk.closeStdin()
	x.check("the toolkit's Synth once released", tk.finish(nil))
	x.check("no lock left", c.noLocks())
	return nil
}

// toolkitRefused runs `actioncheck lock` with args, which must be refused with a lock error of code naming pid, without running its app.
func (x *interop) toolkitRefused(c *interopCase, code string, pid int, args ...string) error {
	out, stderr, err := capture(c.dir, x.env, x.helper, append([]string{"lock"}, args...)...)
	if err != nil {
		return fmt.Errorf("%v: %s", err, lastLine(stderr))
	}
	r, ok := parseLockResult(out)
	if !ok || r.Code != code || !strings.Contains(r.Error, fmt.Sprintf("(PID=%d)", pid)) {
		return fmt.Errorf("got %q, want %s naming PID %d", strings.TrimSpace(out), code, pid)
	}
	return c.notRan()
}

// cliRefused runs the CLI with args, which must fail with its lock error of code naming pid, without running an app.
func (x *interop) cliRefused(c *interopCase, code string, pid int, args ...string) error {
	_, stderr, err := capture(c.dir, x.env, x.cdk, append(args, "--no-notices")...)
	if err == nil {
		return fmt.Errorf("succeeded, want %s", code)
	}
	got, pids := cliLockError(stderr)
	if got != code || !strings.Contains(","+pids+",", ","+strconv.Itoa(pid)+",") {
		return fmt.Errorf("failed with %q, want %s naming PID %d", lastLine(stderr), code, pid)
	}
	return c.notRan()
}

// cliLockErrors recognise the CLI's two lock errors (rwlock.ts:51, 118), capturing the PIDs they name.
var cliLockErrors = []struct {
	code string
	re   *regexp.Regexp
}{
	{"ConcurrentWriteLock", regexp.MustCompile(`Another CLI \(PID=(\d+)\) is currently synthing to `)},
	{"ConcurrentReadLock", regexp.MustCompile(`Other CLIs \(PID=(\d+(?:,\d+)*)\) are currently reading from `)},
}

// cliLockError returns the code of the lock error in the CLI's output, and the comma-separated PIDs it names, or empty strings when there is none.
func cliLockError(out string) (code, pids string) {
	for _, e := range cliLockErrors {
		if m := e.re.FindStringSubmatch(out); m != nil {
			return e.code, m[1]
		}
	}
	return "", ""
}

// actionLockResult is what `actioncheck lock` prints.
type actionLockResult struct {
	OK    bool   `json:"ok"`
	Held  bool   `json:"held"`
	Code  string `json:"code"`
	Error string `json:"error"`
}

// parseLockResult parses the first line of `actioncheck lock`'s output.
func parseLockResult(out string) (actionLockResult, bool) {
	line, _, _ := strings.Cut(out, "\n")
	var r actionLockResult
	return r, json.Unmarshal([]byte(line), &r) == nil
}

// proc is a tool running in the background: its output is collected as it comes, and its standard input is a pipe walle can close.
type proc struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	exited chan struct{}
	err    error // set once exited is closed

	mu             sync.Mutex
	stdout, stderr bytes.Buffer
}

func startProc(dir string, env []string, name string, args ...string) (*proc, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = dir, env
	p := &proc{cmd: cmd, exited: make(chan struct{})}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p.stdin = stdin
	var wg sync.WaitGroup
	for _, s := range []struct {
		r io.Reader
		b *bytes.Buffer
	}{{stdout, &p.stdout}, {stderr, &p.stderr}} {
		wg.Go(func() {
			sc := bufio.NewScanner(s.r)
			for sc.Scan() {
				p.mu.Lock()
				s.b.Write(sc.Bytes())
				s.b.WriteByte('\n')
				p.mu.Unlock()
			}
		})
	}
	go func() {
		wg.Wait()
		p.err = cmd.Wait()
		close(p.exited)
	}()
	return p, nil
}

func (p *proc) pid() int { return p.cmd.Process.Pid }

func (p *proc) output() (string, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stdout.String(), p.stderr.String()
}

// result parses the first line of the process's output as `actioncheck lock`'s.
func (p *proc) result() (actionLockResult, bool) {
	out, _ := p.output()
	if !strings.Contains(out, "\n") {
		return actionLockResult{}, false
	}
	return parseLockResult(out)
}

func (p *proc) closeStdin() { p.stdin.Close() }

func (p *proc) running() bool {
	select {
	case <-p.exited:
		return false
	default:
		return true
	}
}

// finish waits for the process to exit, and fails unless it exits successfully and, when want is not nil, its result satisfies want.
func (p *proc) finish(want func(actionLockResult) bool) error {
	select {
	case <-p.exited:
	case <-time.After(interopTimeout):
		return errors.New("still running after its app was released")
	}
	out, stderr := p.output()
	if p.err != nil {
		return fmt.Errorf("%v: %s", p.err, lastLine(stderr))
	}
	if r, ok := p.result(); want != nil && (!ok || !want(r)) {
		return fmt.Errorf("printed %q", strings.TrimSpace(out))
	}
	return nil
}

func (p *proc) kill() {
	if p.running() {
		p.cmd.Process.Kill()
		<-p.exited
	}
}

// waitFor polls cond until it holds, failing if p exits first or it takes longer than [interopTimeout].
func waitFor(cond func() bool, p *proc, what string) error {
	deadline := time.Now().Add(interopTimeout)
	for !cond() {
		if !p.running() {
			_, stderr := p.output()
			return fmt.Errorf("exited before %s (%v): %s", what, p.err, lastLine(stderr))
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return nil
}

// capture runs a tool to completion in dir with env, and returns its standard output and standard error.
func capture(dir string, env []string, name string, args ...string) (string, string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = dir, env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
