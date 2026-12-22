// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package synth

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/buildinfo"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/lock"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The environment variables the toolkit sets for a CDK app, as aws-cdk-lib's cx-api names them.
const (
	envOutdir                  = "CDK_OUTDIR"
	envContext                 = "CDK_CONTEXT_JSON"
	envContextOverflowLocation = "CONTEXT_OVERFLOW_LOCATION_ENV"
	envErrorFile               = "CDK_ERROR_FILE"
	envAssemblyVersion         = "CDK_CLI_ASM_VERSION"
	envToolkitVersion          = "CDK_TOOLKIT_VERSION"
)

// SynthOptions are the settings an app is synthesized with, sent to it through context and the environment: upstream's AppSynthOptions.
// The zero value is upstream's default.
type SynthOptions struct {
	Debug                   bool
	DisablePathMetadata     bool
	DisableVersionReporting bool
	DisableAssetMetadata    bool
	DisableAssetStaging     bool
	DisableValidation       bool

	// BundlingStacks are patterns for the stacks whose assets are bundled; nil means every stack, and empty means none.
	BundlingStacks []string
}

// context returns the context the options set, as upstream's contextFromSettings does.
func (o SynthOptions) context() map[string]jsontext.Value {
	c := map[string]jsontext.Value{}
	if !o.DisablePathMetadata {
		c["aws:cdk:enable-path-metadata"] = jsontext.Value("true")
	}
	if !o.DisableAssetMetadata {
		c["aws:cdk:enable-asset-metadata"] = jsontext.Value("true")
	}
	if o.DisableVersionReporting {
		c["aws:cdk:disable-version-reporting"] = jsontext.Value("true")
	} else {
		c["aws:cdk:version-reporting"] = jsontext.Value("true")
	}
	if o.DisableAssetStaging {
		c["aws:cdk:disable-asset-staging"] = jsontext.Value("true")
	}
	stacks := o.BundlingStacks
	if stacks == nil {
		stacks = []string{"**"}
	}
	b, _ := json.Marshal(stacks) // strings always marshal
	c["aws:cdk:bundling-stacks"] = b
	// The toolkit reports validation itself, so the app never fails for it.
	c["@aws-cdk/core:failSynthOnValidationErrors"] = jsontext.Value("false")
	return c
}

// env sets the environment variables the options call for in env, as upstream's synthParametersFromSettings means to.
func (o SynthOptions) env(env map[string]string) {
	if o.Debug {
		env["CDK_DEBUG"] = "true"
		// Left alone when set, so a user can turn it off with JSII_HOST_STACK_TRACES=0.
		if _, ok := env["JSII_HOST_STACK_TRACES"]; !ok {
			env["JSII_HOST_STACK_TRACES"] = "1"
		}
	}
	if o.DisableValidation {
		env["CDK_VALIDATION"] = "false"
	}
}

// AppOptions are the options for [FromApp].
type AppOptions struct {
	// App is the command that runs the app, as cdk.json's "app" holds it, such as "go run .".
	App string

	// WorkingDir is the directory the app runs in; empty means the process's directory.
	WorkingDir string

	// Outdir is the directory the app synthesizes into; empty means WorkingDir/cdk.out.
	// A relative Outdir is relative to the process's directory, as upstream resolves it.
	Outdir string

	// DisposeOutdir removes Outdir when the assembly is closed.
	DisposeOutdir bool

	// DefaultEnv holds CDK_DEFAULT_REGION and CDK_DEFAULT_ACCOUNT, which override the process's and which Env overrides.
	DefaultEnv map[string]string

	// Env holds environment variables to set for the app, on top of the process's own.
	Env map[string]string

	// UnsetEnv names environment variables of the process's that the app must not see.
	UnsetEnv []string

	// ReadContext returns the stored context, which the synthesis settings' context overrides.
	ReadContext func(ctx context.Context) (map[string]jsontext.Value, error)

	Synth SynthOptions

	SkipVersionCheck bool
}

// FromApp synthesizes the CDK app opts.App into its output directory, under a write lock, and loads the result under a read lock: one round of upstream's fromCdkApp.
//
// It fails with a [cdkerr.Error] of Kind [cdkerr.KindAssembly] and Code "AssemblyError" when the app cannot be run or fails; when the app wrote an error code to CDK_ERROR_FILE, the error's SynthesisCode carries it.
func FromApp(ctx context.Context, io *iohelper.Helper, opts AppOptions) (*Assembly, error) {
	outdir := opts.Outdir
	if outdir == "" {
		outdir = filepath.Join(opts.WorkingDir, "cdk.out")
	}
	outdir, err := filepath.Abs(outdir)
	if err == nil {
		err = os.MkdirAll(outdir, 0o755)
	}
	if err != nil {
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "OutputDirectoryCreateFailed", Msg: fmt.Sprintf("could not create output directory at '%s'", outdir), Err: err}
	}
	w, err := lock.Write(outdir)
	if err != nil {
		return nil, err
	}
	a, err := synthesize(ctx, io, opts, outdir, w)
	if err != nil {
		w.Release()
		return nil, err
	}
	if opts.DisposeOutdir {
		a.remove = outdir
	}
	return a, nil
}

// synthesize runs the app into outdir, which w write-locks, and loads the result; on success w has become a read lock the assembly holds.
func synthesize(ctx context.Context, io *iohelper.Helper, opts AppOptions, outdir string, w *lock.Lock) (*Assembly, error) {
	commandLine, err := guessExecutable(ctx, io, opts.App, opts.WorkingDir)
	if err != nil {
		return nil, err
	}

	stored := map[string]jsontext.Value{}
	if opts.ReadContext != nil {
		if stored, err = opts.ReadContext(ctx); err != nil {
			return nil, err
		}
	}
	fullContext := maps.Clone(stored)
	if fullContext == nil {
		fullContext = map[string]jsontext.Value{}
	}
	maps.Copy(fullContext, opts.Synth.context())
	if err := io.Debugf(ctx, "context: %s", encodeContext(fullContext)); err != nil {
		return nil, err
	}

	env, err := appEnv(ctx, io, opts, outdir)
	if err != nil {
		return nil, err
	}
	errorFile := env[envErrorFile]
	if err := os.Remove(errorFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: "removing " + errorFile, Err: err}
	}
	overflowed, cleanup, err := writeContextToEnv(env, fullContext, envVariableSizeLimit(runtime.GOOS))
	if err != nil {
		return nil, err
	}
	err = run(ctx, io, commandLine, opts.WorkingDir, env, errorFile)
	cleanup()
	if err != nil {
		return nil, err
	}

	r, err := w.ToRead()
	if err != nil {
		return nil, err
	}
	a, err := load(ctx, io, outdir, r, cloudassembly.LoadOptions{SkipVersionCheck: opts.SkipVersionCheck})
	if err != nil {
		return nil, err
	}
	if overflowed {
		if err := checkContextOverflowSupport(ctx, io, a.Assembly); err != nil {
			a.Close()
			return nil, err
		}
	}
	return a, nil
}

// appEnv returns the app's environment: the process's, then opts.DefaultEnv, opts.Env and opts.UnsetEnv, then the toolkit's own variables, then those the synthesis settings call for.
func appEnv(ctx context.Context, io *iohelper.Helper, opts AppOptions, outdir string) (map[string]string, error) {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			env[k] = v
		}
	}
	maps.Copy(env, opts.DefaultEnv)
	maps.Copy(env, opts.Env)
	for _, k := range opts.UnsetEnv {
		delete(env, k)
	}
	// Python defaults to cp1252 on Windows when not attached to a terminal, and the output is read as UTF-8.
	if _, ok := env["PYTHONIOENCODING"]; !ok {
		env["PYTHONIOENCODING"] = "utf-8"
	}

	toolkitEnv := versionEnv(outdir)
	toolkitEnv[envErrorFile] = filepath.Join(outdir, "error.txt")
	if err := notifyEnv(ctx, io, outdir, toolkitEnv); err != nil {
		return nil, err
	}
	maps.Copy(env, toolkitEnv)
	opts.Synth.env(env)
	return env, nil
}

// versionEnv returns the variables that tell an app its output directory and the versions of the toolkit and its assembly schema.
func versionEnv(outdir string) map[string]string {
	return map[string]string{
		envOutdir:          outdir,
		envAssemblyVersion: cloudassembly.SchemaVersion,
		envToolkitVersion:  buildinfo.ModulePath + "@" + buildinfo.Version(),
	}
}

// notifyEnv reports the output directory and the toolkit's variables to the host, as upstream's defaultEnvVars does.
func notifyEnv(ctx context.Context, io *iohelper.Helper, outdir string, env map[string]string) error {
	if err := io.Notify(ctx, iohost.AssemblyI0010.Msg("outdir: "+outdir, nil)); err != nil {
		return err
	}
	return io.Notify(ctx, iohost.AssemblyI0010.Msg(fmt.Sprintf("env: %v", env), nil))
}

// encodeContext returns c as a JSON object with its keys sorted, so the same context always encodes the same way.
func encodeContext(c map[string]jsontext.Value) []byte {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range slices.Sorted(maps.Keys(c)) {
		if i > 0 {
			b.WriteByte(',')
		}
		name, _ := jsontext.AppendQuote(nil, k)
		b.Write(name)
		b.WriteByte(':')
		v := jsontext.Value(slices.Clone(c[k]))
		v.Compact()
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes()
}

// envVariableSizeLimit is the most bytes one environment variable of the app may take, its name, "=" and final NUL included, on the operating system goos.
// On Windows cmd.exe, which runs the app, ignores a variable longer than 8191 characters (https://learn.microsoft.com/en-us/troubleshoot/windows-client/shell-experience/command-line-string-limitation); elsewhere it is Linux's limit.
func envVariableSizeLimit(goos string) int {
	if goos == "windows" {
		return 8191
	}
	return 131072
}

// writeContextToEnv puts as much of context in CDK_CONTEXT_JSON as fits in limit bytes with the variable's name, "=" and final NUL, and the rest in a temporary file named by CONTEXT_OVERFLOW_LOCATION_ENV: upstream's writeContextToEnv.
// It reports whether anything overflowed, and returns a function that removes the temporary file.
func writeContextToEnv(env map[string]string, context map[string]jsontext.Value, limit int) (bool, func(), error) {
	small, overflow := splitBySize(context, max(0, limit-len(envContext+"=\x00")))
	env[envContext] = string(encodeContext(small))
	if len(overflow) == 0 {
		return false, func() {}, nil
	}
	dir, err := os.MkdirTemp("", "cdk-context")
	if err != nil {
		return false, nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: "writing the context overflow file", Err: err}
	}
	file := filepath.Join(dir, "context-overflow.json")
	if err := os.WriteFile(file, append(encodeContext(overflow), '\n'), 0o644); err != nil {
		os.RemoveAll(dir)
		return false, nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: "writing the context overflow file", Err: err}
	}
	env[envContextOverflowLocation] = file
	return true, func() { os.RemoveAll(dir) }, nil
}

// splitBySize splits context in two, in key order: the first part is as many entries as fit in maxBytes once encoded, and the second is the rest, as upstream's splitBySize does.
func splitBySize(context map[string]jsontext.Value, maxBytes int) (small, overflow map[string]jsontext.Value) {
	keys := slices.Sorted(maps.Keys(context))
	if maxBytes < 2 {
		return map[string]jsontext.Value{}, context
	}
	total := 0
	for i, k := range keys {
		total += len(encodeContext(map[string]jsontext.Value{k: context[k]}))
		if total > maxBytes {
			small, overflow = map[string]jsontext.Value{}, map[string]jsontext.Value{}
			for _, k := range keys[:i] {
				small[k] = context[k]
			}
			for _, k := range keys[i:] {
				overflow[k] = context[k]
			}
			return small, overflow
		}
	}
	return context, nil
}

// checkContextOverflowSupport warns when the app's aws-cdk-lib is too old to read the context overflow file, which this synthesis needed.
// Upstream warns on the version alone; this only runs when context actually overflowed.
func checkContextOverflowSupport(ctx context.Context, io *iohelper.Helper, a *cloudassembly.Assembly) error {
	tree, err := a.ReadTree()
	if err != nil {
		return io.Tracef(ctx, "Failed to get tree.json file: %v. Proceeding with empty tree.", err)
	}
	if v := cloudassembly.ConstructLibraryVersion(tree); v != "" && versionAtMost(v, 2, 38, 0) {
		return io.Notify(ctx, iohost.AssemblyW0010.Msg("Part of the context could not be sent to the application. Please update the AWS CDK library to the latest version.", nil))
	}
	return nil
}

var versionPattern = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(-.+)?$`)

// versionAtMost reports whether the semantic version v is at most major.minor.patch; a prerelease comes before its release.
// A version that cannot be parsed is not at most anything.
func versionAtMost(v string, major, minor, patch int) bool {
	m := versionPattern.FindStringSubmatch(v)
	if m == nil {
		return false
	}
	got := make([]int, 3)
	for i := range got {
		got[i], _ = strconv.Atoi(m[i+1])
	}
	if c := slices.Compare(got, []int{major, minor, patch}); c != 0 {
		return c < 0
	}
	return true // equal, or a prerelease of it
}

// output is one line of the app's output.
type output struct {
	line   string
	stderr bool
}

// run runs commandLine in a shell in dir, with env, sending each line of its output to the host as it comes.
func run(ctx context.Context, io *iohelper.Helper, commandLine, dir string, env map[string]string, errorFile string) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := shellCommand(runCtx, commandLine, env)
	cmd.Dir = dir
	cmd.Env = make([]string, 0, len(env))
	for _, k := range slices.Sorted(maps.Keys(env)) {
		cmd.Env = append(cmd.Env, k+"="+env[k])
	}
	cmd.WaitDelay = 5 * time.Second

	lines := make(chan output)
	stdout, stderr := &lineWriter{ch: lines}, &lineWriter{ch: lines, stderr: true}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Start(); err != nil {
		return &cdkerr.Error{Kind: cdkerr.KindAssembly, Code: "AssemblyError", Msg: "failed to execute CDK app: " + commandLine, Err: err}
	}

	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		stdout.flush()
		stderr.flush()
		close(lines)
	}()

	var stderrLines []string
	var notifyErr error
	for o := range lines {
		msg := iohost.AssemblyI1001.Msg(o.line, nil)
		if o.stderr {
			stderrLines = append(stderrLines, o.line)
			msg = iohost.AssemblyE1002.Msg(o.line, nil)
		}
		if notifyErr == nil {
			if notifyErr = io.Notify(ctx, msg); notifyErr != nil {
				cancel()
			}
		}
	}
	// The channel is closed after Wait returns, so waitErr is set.

	if notifyErr != nil {
		return notifyErr
	}
	if ctx.Err() != nil {
		return &cdkerr.Error{Kind: cdkerr.KindAssembly, Code: "AssemblyError", Msg: commandLine + ": synthesis was cancelled", Err: ctx.Err()}
	}
	var exitErr *exec.ExitError
	if waitErr == nil || (errors.Is(waitErr, exec.ErrWaitDelay) && cmd.ProcessState.Success()) {
		return nil
	}
	if !errors.As(waitErr, &exitErr) {
		return &cdkerr.Error{Kind: cdkerr.KindAssembly, Code: "AssemblyError", Msg: "failed to execute CDK app: " + commandLine, Err: waitErr}
	}
	failure := fmt.Sprintf("exited with error %d", exitErr.ExitCode())
	if exitErr.ExitCode() < 0 {
		failure = "was killed with " + exitErr.ProcessState.String()
	}
	e := &cdkerr.Error{Kind: cdkerr.KindAssembly, Code: "AssemblyError", Msg: commandLine + ": subprocess " + failure}
	if len(stderrLines) > 0 {
		e.Err = errors.New(strings.Join(stderrLines, "\n"))
	}
	if b, err := os.ReadFile(errorFile); err == nil {
		first, _, _ := strings.Cut(string(b), "\n")
		e.SynthesisCode = first
	}
	return e
}

// lineWriter splits what is written to it into lines, without their line endings, and sends each to ch.
type lineWriter struct {
	ch     chan<- output
	stderr bool

	mu  sync.Mutex
	buf []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		w.send(bytes.TrimSuffix(w.buf[:i], []byte("\r")))
		w.buf = w.buf[i+1:]
	}
	return len(p), nil
}

// flush sends the last line, if it had no line ending.
func (w *lineWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.send(w.buf)
		w.buf = nil
	}
}

func (w *lineWriter) send(line []byte) {
	w.ch <- output{line: strings.ToValidUTF8(string(line), "�"), stderr: w.stderr}
}

// guessExecutable returns the command line to run app with, as upstream's guessExecutable does, but looking for files in dir rather than the process's directory.
// If app, or its first word, names a file, the file is quoted for the shell, and a JavaScript file that is not executable gets "node" in front.
// Anything else is used as it is.
func guessExecutable(ctx context.Context, io *iohelper.Helper, app, dir string) (string, error) {
	if exe, ok := checkFile(app, dir); ok {
		return guessInterpreter(app, exe)
	}
	first, rest := splitFirstShellWord(app)
	if exe, ok := checkFile(first, dir); ok {
		cmd, err := guessInterpreter(first, exe)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(cmd + " " + rest), nil
	}
	if err := io.Debugf(ctx, "Not a file: '%s'. Using '%s' as command-line", app, app); err != nil {
		return "", err
	}
	return app, nil
}

// checkFile reports whether name, relative to dir, is a file, and whether it is executable by anyone.
func checkFile(name, dir string) (executable, ok bool) {
	if name == "" {
		return false, false
	}
	path := name
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	fi, err := os.Stat(path)
	if err != nil {
		return false, false
	}
	return fi.Mode()&0o111 != 0, true
}

func guessInterpreter(file string, executable bool) (string, error) {
	q, err := quoteShellPart(file)
	if err != nil {
		return "", err
	}
	if filepath.Ext(file) == ".js" && (!executable || runtime.GOOS == "windows") {
		return "node " + q, nil
	}
	return q, nil
}

// splitFirstShellWord splits off the first word of commandLine, which may be in double quotes, with no escapes.
func splitFirstShellWord(commandLine string) (string, string) {
	commandLine = strings.TrimSpace(commandLine)
	if strings.HasPrefix(commandLine, `"`) {
		if end := strings.Index(commandLine[1:], `"`); end >= 0 {
			return commandLine[1 : end+1], strings.TrimSpace(commandLine[end+2:])
		}
		return commandLine, ""
	}
	if first, rest, ok := strings.Cut(commandLine, " "); ok {
		return first, rest
	}
	return commandLine, ""
}

var (
	safeShellPart        = regexp.MustCompile(`^[A-Za-z0-9_+=:,.@/-]+$`)
	safeWindowsShellPart = regexp.MustCompile(`^[A-Za-z0-9_+=:,.@\\/-]+$`)
	windowsVariable      = regexp.MustCompile(`%[^%]*%`)
	posixQuoted          = regexp.MustCompile("([\\\\\"$`])")
)

// quoteShellPart quotes a file path the toolkit found for the shell, as upstream does.
// On Windows, a path holding a %...% reference is refused, because cmd.exe would expand it even in quotes.
func quoteShellPart(part string) (string, error) {
	if runtime.GOOS == "windows" {
		if safeWindowsShellPart.MatchString(part) {
			return part, nil
		}
		if windowsVariable.MatchString(part) {
			return "", &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "UnsafeWindowsPath", Msg: fmt.Sprintf("cannot safely run a path containing a '%%...%%' substring through the Windows shell: '%s'. Rename the file or directory to remove the percent signs", part)}
		}
		return `"` + part + `"`, nil
	}
	if safeShellPart.MatchString(part) {
		return part, nil
	}
	return `"` + posixQuoted.ReplaceAllString(part, `\$1`) + `"`, nil
}
