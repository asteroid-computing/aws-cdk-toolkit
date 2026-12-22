// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package synth

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// TestMain lets the test binary stand in for a CDK app: run with STANDIN set, it acts as the app instead of running the tests.
func TestMain(m *testing.M) {
	if mode := os.Getenv("STANDIN"); mode != "" {
		os.Exit(standIn(mode))
	}
	os.Exit(m.Run())
}

// standInReport is what the stand-in app records about how it was run, in standin.json in its output directory.
type standInReport struct {
	Env              map[string]string         `json:"env"`
	Context          map[string]jsontext.Value `json:"context"`
	Overflow         map[string]jsontext.Value `json:"overflow"`
	OverflowLocation string                    `json:"overflowLocation"`
	Dir              string                    `json:"dir"`
}

// standIn is the stand-in app.
//
//   - "ok" writes an assembly, with a construct tree whose aws-cdk-lib version is STANDIN_LIB_VERSION, records how it was run, and prints some output.
//   - "fail" writes "MyCode" to CDK_ERROR_FILE, prints to stderr and exits with 3.
//   - "fail-silently" exits with 1, writing nothing.
//   - "sleep" starts a child that sleeps, records the child's PID, and sleeps.
func standIn(mode string) int {
	outdir := os.Getenv("CDK_OUTDIR")
	switch mode {
	case "ok":
		r := standInReport{Env: map[string]string{}, OverflowLocation: os.Getenv("CONTEXT_OVERFLOW_LOCATION_ENV")}
		for _, kv := range os.Environ() {
			k, v, _ := strings.Cut(kv, "=")
			r.Env[k] = v
		}
		json.Unmarshal([]byte(os.Getenv("CDK_CONTEXT_JSON")), &r.Context)
		if r.OverflowLocation != "" {
			b, _ := os.ReadFile(r.OverflowLocation)
			json.Unmarshal(b, &r.Overflow)
		}
		r.Dir, _ = os.Getwd()
		b, _ := json.Marshal(r)
		os.WriteFile(filepath.Join(outdir, "standin.json"), b, 0o644)
		os.WriteFile(filepath.Join(outdir, "manifest.json"), []byte(`{"version": "54.0.0", "artifacts": {"Tree": {"type": "cdk:tree", "properties": {"file": "tree.json"}}}}`), 0o644)
		tree := fmt.Sprintf(`{"version": "tree-0.1", "tree": {"id": "App", "path": "", "constructInfo": {"fqn": "aws-cdk-lib.App", "version": %q}}}`, os.Getenv("STANDIN_LIB_VERSION"))
		os.WriteFile(filepath.Join(outdir, "tree.json"), []byte(tree), 0o644)
		fmt.Print("out1\r\nout2\ntail")
		fmt.Fprintln(os.Stderr, "err1")
		return 0
	case "fail":
		os.WriteFile(os.Getenv("CDK_ERROR_FILE"), []byte("MyCode\nmore"), 0o644)
		fmt.Fprintln(os.Stderr, "boom")
		fmt.Fprintln(os.Stderr, "again")
		return 3
	case "fail-silently":
		return 1
	case "sleep":
		// Set STANDIN rather than append a second one: Go reads the first mention of a duplicated variable, so the child would run as "sleep" too, and start a child of its own, without end.
		os.Setenv("STANDIN", "sleep-child")
		child, err := os.StartProcess(os.Args[0], []string{os.Args[0]}, &os.ProcAttr{Files: []*os.File{nil, os.Stdout, os.Stderr}})
		if err != nil {
			return 2
		}
		// Write the PID to a temporary file and rename it into place, so that child.pid never exists without the PID in it.
		tmp := filepath.Join(outdir, "child.pid.tmp")
		if err := os.WriteFile(tmp, []byte(fmt.Sprint(child.Pid)), 0o644); err != nil {
			return 2
		}
		if err := os.Rename(tmp, filepath.Join(outdir, "child.pid")); err != nil {
			return 2
		}
		time.Sleep(time.Minute)
		return 0
	case "sleep-child":
		time.Sleep(time.Minute)
		return 0
	}
	return 99
}

// standInApp returns the command line that runs the stand-in app.
func standInApp(t *testing.T) string {
	t.Helper()
	q, err := quoteShellPart(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func readReport(t *testing.T, a *Assembly) standInReport {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(a.Dir, "standin.json"))
	if err != nil {
		t.Fatal(err)
	}
	var r standInReport
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func compact(v jsontext.Value) string {
	c := slices.Clone(v)
	c.Compact()
	return string(c)
}

func texts(msgs []iohost.Message) []string {
	var out []string
	for _, m := range msgs {
		out = append(out, m.Text)
	}
	return out
}

func TestFromApp(t *testing.T) {
	work := t.TempDir()
	t.Setenv("SYNTH_TEST_UNSET", "x")
	io, rec := newHelper()
	stored := map[string]jsontext.Value{"stored": jsontext.Value(`"x"`), "aws:cdk:enable-path-metadata": jsontext.Value(`false`)}
	a, err := FromApp(t.Context(), io, AppOptions{
		App:         standInApp(t),
		WorkingDir:  work,
		Env:         map[string]string{"STANDIN": "ok", "USER_VAR": "1"},
		UnsetEnv:    []string{"SYNTH_TEST_UNSET"},
		ReadContext: func(context.Context) (map[string]jsontext.Value, error) { return stored, nil },
		Synth:       SynthOptions{Debug: true, DisableAssetStaging: true, DisableValidation: true, BundlingStacks: []string{"A/*"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	outdir := filepath.Join(work, "cdk.out")
	if a.Dir != outdir {
		t.Errorf("Dir = %s, want %s", a.Dir, outdir)
	}
	wantReadLocked(t, outdir)

	r := readReport(t, a)
	for k, want := range map[string]string{
		"CDK_OUTDIR":             outdir,
		"CDK_CLI_ASM_VERSION":    cloudassembly.SchemaVersion,
		"CDK_ERROR_FILE":         filepath.Join(outdir, "error.txt"),
		"CDK_DEBUG":              "true",
		"JSII_HOST_STACK_TRACES": "1",
		"CDK_VALIDATION":         "false",
		"PYTHONIOENCODING":       "utf-8",
		"USER_VAR":               "1",
	} {
		if got := r.Env[k]; got != want {
			t.Errorf("app's %s = %q, want %q", k, got, want)
		}
	}
	if got := r.Env["CDK_TOOLKIT_VERSION"]; !strings.HasPrefix(got, "github.com/asteroid-computing/aws-cdk-toolkit@") {
		t.Errorf("app's CDK_TOOLKIT_VERSION = %q", got)
	}
	for _, k := range []string{"SYNTH_TEST_UNSET", "CDK_CLI_VERSION", "CONTEXT_OVERFLOW_LOCATION_ENV"} {
		if v, ok := r.Env[k]; ok {
			t.Errorf("app's environment has %s=%q", k, v)
		}
	}
	if r.Dir != work {
		if resolved, _ := filepath.EvalSymlinks(work); r.Dir != resolved {
			t.Errorf("app ran in %s, want %s", r.Dir, work)
		}
	}
	for k, want := range map[string]string{
		"stored":                                    `"x"`,
		"aws:cdk:enable-path-metadata":              `true`, // the synthesis settings override the store
		"aws:cdk:enable-asset-metadata":             `true`,
		"aws:cdk:version-reporting":                 `true`,
		"aws:cdk:disable-asset-staging":             `true`,
		"aws:cdk:bundling-stacks":                   `["A/*"]`,
		"@aws-cdk/core:failSynthOnValidationErrors": `false`,
	} {
		if got := compact(r.Context[k]); got != want {
			t.Errorf("app's context[%s] = %s, want %s", k, got, want)
		}
	}

	if got := texts(rec.WithCode(iohost.AssemblyI1001.ID)); !slices.Equal(got, []string{"out1", "out2", "tail"}) {
		t.Errorf("stdout messages = %q", got)
	}
	if got := texts(rec.WithCode(iohost.AssemblyE1002.ID)); !slices.Equal(got, []string{"err1"}) {
		t.Errorf("stderr messages = %q", got)
	}
	if got := texts(rec.WithCode(iohost.AssemblyI0010.ID)); len(got) != 2 || got[0] != "outdir: "+outdir {
		t.Errorf("I0010 messages = %q", got)
	}
	if len(rec.WithCode(iohost.AssemblyW0010.ID)) != 0 {
		t.Error("warned about context overflow without an overflow")
	}

	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	wantUnlocked(t, outdir)
	if _, err := os.Stat(outdir); err != nil {
		t.Errorf("Close removed the output directory: %v", err)
	}
}

func TestFromAppOptions(t *testing.T) {
	io, _ := newHelper()
	work := t.TempDir()
	outdir := filepath.Join(t.TempDir(), "out")
	a, err := FromApp(t.Context(), io, AppOptions{
		App:           standInApp(t),
		WorkingDir:    work,
		Outdir:        outdir,
		DisposeOutdir: true,
		Env:           map[string]string{"STANDIN": "ok", "JSII_HOST_STACK_TRACES": "0"},
		Synth:         SynthOptions{Debug: true, DisablePathMetadata: true, DisableAssetMetadata: true, DisableVersionReporting: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	r := readReport(t, a)
	if r.Env["JSII_HOST_STACK_TRACES"] != "0" {
		t.Errorf("JSII_HOST_STACK_TRACES = %q, want the app's own 0", r.Env["JSII_HOST_STACK_TRACES"])
	}
	for _, k := range []string{"aws:cdk:enable-path-metadata", "aws:cdk:enable-asset-metadata", "aws:cdk:version-reporting", "aws:cdk:disable-asset-staging"} {
		if v, ok := r.Context[k]; ok {
			t.Errorf("context has %s = %s", k, v)
		}
	}
	if got := compact(r.Context["aws:cdk:disable-version-reporting"]); got != "true" {
		t.Errorf("disable-version-reporting = %s", got)
	}
	if got := compact(r.Context["aws:cdk:bundling-stacks"]); got != `["**"]` {
		t.Errorf("bundling-stacks = %s", got)
	}
	if _, ok := r.Env["CDK_VALIDATION"]; ok {
		t.Error("CDK_VALIDATION set without DisableValidation")
	}
	a.Close()
	if _, err := os.Stat(outdir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("DisposeOutdir left the output directory: %v", err)
	}
}

func TestFromAppContextOverflow(t *testing.T) {
	big := jsontext.Value(`"` + strings.Repeat("x", 200_000) + `"`)
	for _, tt := range []struct {
		version  string
		overflow bool
		warn     bool
	}{
		{"2.30.0", true, true},
		{"2.38.0", true, true},
		{"2.39.0", true, false},
		{"2.30.0", false, false},
	} {
		stored := map[string]jsontext.Value{"a-small": jsontext.Value(`1`)}
		if tt.overflow {
			stored["z-big"] = big
		}
		io, rec := newHelper()
		a, err := FromApp(t.Context(), io, AppOptions{
			App:         standInApp(t),
			WorkingDir:  t.TempDir(),
			Env:         map[string]string{"STANDIN": "ok", "STANDIN_LIB_VERSION": tt.version},
			ReadContext: func(context.Context) (map[string]jsontext.Value, error) { return stored, nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		r := readReport(t, a)
		if got := compact(r.Context["a-small"]); got != "1" {
			t.Errorf("small value in the environment = %s", got)
		}
		if tt.overflow {
			if compact(r.Overflow["z-big"]) != string(big) || r.Context["z-big"] != nil {
				t.Errorf("the big value did not go to the overflow file")
			}
			if _, err := os.Stat(filepath.Dir(r.OverflowLocation)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the overflow file was left behind: %v", err)
			}
		} else if r.OverflowLocation != "" {
			t.Errorf("overflow file %s without an overflow", r.OverflowLocation)
		}
		if got := len(rec.WithCode(iohost.AssemblyW0010.ID)) > 0; got != tt.warn {
			t.Errorf("library %s, overflow %v: warned = %v, want %v", tt.version, tt.overflow, got, tt.warn)
		}
		a.Close()
	}
}

// The tests of upstream's writeContextToEnv.
func TestWriteContextToEnv(t *testing.T) {
	write := func(t *testing.T, env map[string]string, context map[string]jsontext.Value, limit int) (inline, overflow map[string]string, cleanup func()) {
		t.Helper()
		overflowed, cleanup, err := writeContextToEnv(env, context, limit)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(envContext + "=" + env[envContext] + "\x00"); n > limit {
			t.Errorf("the context's variable takes %d bytes, want at most %d", n, limit)
		}
		if err := json.Unmarshal([]byte(env[envContext]), &inline); err != nil {
			t.Fatal(err)
		}
		file, ok := env[envContextOverflowLocation]
		if ok != overflowed {
			t.Errorf("overflowed = %v, with the overflow file %q", overflowed, file)
		}
		if ok {
			b, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(b, &overflow); err != nil {
				t.Fatal(err)
			}
		}
		return inline, overflow, cleanup
	}
	encode := func(s string) jsontext.Value {
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, goos := range []string{"linux", "windows"} {
		limit := envVariableSizeLimit(goos)
		t.Run("does not subtract unrelated environment variables on "+goos, func(t *testing.T) {
			env := map[string]string{}
			for i := range 24 {
				env[fmt.Sprintf("EXTRA_%d", i)] = strings.Repeat("a", 6_000)
			}
			inline, overflow, cleanup := write(t, env, map[string]jsontext.Value{"probe": encode("small")}, limit)
			defer cleanup()
			if inline["probe"] != "small" || overflow != nil {
				t.Errorf("context = %v, overflow %v, want it all inline", inline, overflow)
			}
			if len(env["EXTRA_0"]) != 6_000 || len(env["EXTRA_23"]) != 6_000 {
				t.Error("the other variables changed")
			}
		})
		t.Run("reserves the entry delimiters at the boundary on "+goos, func(t *testing.T) {
			fits := strings.Repeat("x", limit-len(envContext+"=\x00")-len(`{"value":""}`))
			env := map[string]string{}
			inline, overflow, cleanup := write(t, env, map[string]jsontext.Value{"value": encode(fits)}, limit)
			defer cleanup()
			if n := len(envContext + "=" + env[envContext] + "\x00"); n != limit || inline["value"] != fits || overflow != nil {
				t.Errorf("the context's variable takes %d bytes, with %d entries overflowed, want %d and none", n, len(overflow), limit)
			}
			inline, overflow, cleanup = write(t, map[string]string{}, map[string]jsontext.Value{"value": encode(fits + "x")}, limit)
			defer cleanup()
			if len(inline) != 0 || overflow["value"] != fits+"x" {
				t.Errorf("%d entries inline, %d overflowed, want one byte more to overflow", len(inline), len(overflow))
			}
		})
		t.Run("preserves Unicode context and cleans up overflow on "+goos, func(t *testing.T) {
			env := map[string]string{}
			first, second := strings.Repeat("é😀\"\n", limit/64), strings.Repeat("x", limit)
			inline, overflow, cleanup := write(t, env, map[string]jsontext.Value{"first": encode(first), "second": encode(second)}, limit)
			if len(inline) != 1 || inline["first"] != first || len(overflow) != 1 || overflow["second"] != second {
				t.Errorf("%d entries inline, %d overflowed, want first inline and second overflowed", len(inline), len(overflow))
			}
			cleanup()
			if _, err := os.Stat(filepath.Dir(env[envContextOverflowLocation])); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the overflow file was left behind: %v", err)
			}
			cleanup()
		})
	}
}

// Small context reaches the app in the environment, however large the other variables are.
func TestFromAppLargeEnvironment(t *testing.T) {
	io, _ := newHelper()
	env := map[string]string{"STANDIN": "ok"}
	for i := range 24 {
		env[fmt.Sprintf("EXTRA_%d", i)] = strings.Repeat("a", 6_000)
	}
	a, err := FromApp(t.Context(), io, AppOptions{App: standInApp(t), Outdir: filepath.Join(t.TempDir(), "out"), Env: env, ReadContext: func(context.Context) (map[string]jsontext.Value, error) {
		return map[string]jsontext.Value{"probe": jsontext.Value(`"small"`)}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if r := readReport(t, a); compact(r.Context["probe"]) != `"small"` || r.OverflowLocation != "" {
		t.Errorf("context[probe] = %s, with the overflow file %q, want it inline", r.Context["probe"], r.OverflowLocation)
	}
}

func TestFromAppFailure(t *testing.T) {
	work := t.TempDir()
	outdir := filepath.Join(work, "cdk.out")
	io, rec := newHelper()
	_, err := FromApp(t.Context(), io, AppOptions{App: standInApp(t), WorkingDir: work, Env: map[string]string{"STANDIN": "fail"}})
	var e *cdkerr.Error
	if !errors.As(err, &e) || e.Kind != cdkerr.KindAssembly || e.Code != "AssemblyError" || !strings.Contains(e.Msg, "subprocess exited with error 3") {
		t.Fatalf("error = %v, want an AssemblyError for exit code 3", err)
	}
	if e.SynthesisCode != "MyCode" {
		t.Errorf("SynthesisCode = %q, want MyCode", e.SynthesisCode)
	}
	if e.Err == nil || e.Err.Error() != "boom\nagain" {
		t.Errorf("cause = %v, want the stderr lines", e.Err)
	}
	if got := texts(rec.WithCode(iohost.AssemblyE1002.ID)); !slices.Equal(got, []string{"boom", "again"}) {
		t.Errorf("stderr messages = %q", got)
	}
	wantUnlocked(t, outdir)

	// An error file left by an earlier run is removed first.
	_, err = FromApp(t.Context(), io, AppOptions{App: standInApp(t), WorkingDir: work, Env: map[string]string{"STANDIN": "fail-silently"}})
	if !errors.As(err, &e) || e.SynthesisCode != "" || e.Err != nil {
		t.Errorf("silent failure: error = %v, SynthesisCode %q, cause %v", err, e.SynthesisCode, e.Err)
	}

	// An app that cannot start.
	_, err = FromApp(t.Context(), io, AppOptions{App: "true", WorkingDir: filepath.Join(work, "missing"), Outdir: filepath.Join(work, "out")})
	if !errors.As(err, &e) || !strings.Contains(e.Msg, "failed to execute CDK app") {
		t.Errorf("unstartable app: error = %v", err)
	}
	wantUnlocked(t, filepath.Join(work, "out"))

	// An output directory that cannot be created.
	file := filepath.Join(work, "file")
	os.WriteFile(file, nil, 0o644)
	_, err = FromApp(t.Context(), io, AppOptions{App: "true", WorkingDir: work, Outdir: filepath.Join(file, "out")})
	if !errors.As(err, &e) || e.Code != "OutputDirectoryCreateFailed" {
		t.Errorf("uncreatable output directory: error = %v", err)
	}
}

// failingHost fails the first message with the given code.
type failingHost struct {
	toolkittest.Recorder
	code string
	err  error
}

func (h *failingHost) Notify(ctx context.Context, msg iohost.Message) error {
	if msg.Code == h.code {
		return h.err
	}
	return h.Recorder.Notify(ctx, msg)
}

func TestFromAppHostFailure(t *testing.T) {
	host := &failingHost{code: iohost.AssemblyI1001.ID, err: errors.New("host failed")}
	work := t.TempDir()
	_, err := FromApp(t.Context(), iohelper.New(host, iohost.ActionSynth), AppOptions{App: standInApp(t), WorkingDir: work, Env: map[string]string{"STANDIN": "ok"}})
	if !errors.Is(err, host.err) {
		t.Errorf("error = %v, want the host's", err)
	}
	wantUnlocked(t, filepath.Join(work, "cdk.out"))
}

func TestGuessExecutable(t *testing.T) {
	dir := t.TempDir()
	for name, mode := range map[string]os.FileMode{"app.js": 0o644, "exec.js": 0o744, "my app.js": 0o644, "run.sh": 0o755, "a$b.sh": 0o755} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, mode); err != nil {
			t.Fatal(err)
		}
	}
	io, _ := newHelper()
	tests := []struct{ app, want string }{
		{"app.js", "node app.js"},
		{"exec.js", "exec.js"}, // executable by its owner, which upstream does not count
		{"app.js --flag", "node app.js --flag"},
		{"my app.js", `node "my app.js"`},
		{`"my app.js" --x`, `node "my app.js" --x`},
		{"run.sh arg", "run.sh arg"},
		{"a$b.sh", `"a\$b.sh"`},
		{"go run .", "go run ."},
		{"npx ts-node app.ts", "npx ts-node app.ts"},
	}
	for _, tt := range tests {
		got, err := guessExecutable(t.Context(), io, tt.app, dir)
		if err != nil || got != tt.want {
			t.Errorf("guessExecutable(%q) = %q, %v; want %q", tt.app, got, err, tt.want)
		}
	}
}

func TestQuoteShellPart(t *testing.T) {
	for in, want := range map[string]string{"/usr/bin/app": "/usr/bin/app", "my app": `"my app"`, `a"b`: `"a\"b"`, "a`b": "\"a\\`b\"", `a\b`: `"a\\b"`, "a&b": `"a&b"`} {
		if got, err := quoteShellPart(in); err != nil || got != want {
			t.Errorf("quoteShellPart(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestSplitBySize(t *testing.T) {
	c := map[string]jsontext.Value{"a": jsontext.Value(`1`), "b": jsontext.Value(`"xx"`), "c": jsontext.Value(`3`)}
	small, overflow := splitBySize(c, len(`{"a":1}`)+len(`{"b":"xx"}`))
	if len(small) != 2 || len(overflow) != 1 || overflow["c"] == nil {
		t.Errorf("split = %v, %v", small, overflow)
	}
	if small, overflow := splitBySize(c, 1000); len(small) != 3 || overflow != nil {
		t.Errorf("everything fits: split = %v, %v", small, overflow)
	}
	if small, overflow := splitBySize(c, 1); len(small) != 0 || len(overflow) != 3 {
		t.Errorf("nothing fits: split = %v, %v", small, overflow)
	}
}

func TestVersionAtMost(t *testing.T) {
	for v, want := range map[string]bool{"2.38.0": true, "2.37.9": true, "2.38.1": false, "2.39.0": false, "1.200.0": true, "3.0.0": false, "2.38.0-rc.1": true, "v2.10.0": true, "bad": false} {
		if got := versionAtMost(v, 2, 38, 0); got != want {
			t.Errorf("versionAtMost(%q) = %v, want %v", v, got, want)
		}
	}
}
