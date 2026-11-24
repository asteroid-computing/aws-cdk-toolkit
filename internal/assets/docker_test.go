// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package assets

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// Most of these port upstream's private/docker.test.ts and shell.test.ts.

// sent is a message a docker sent.
type sent struct {
	t    iohost.AssetEventType
	text string
}

// testDocker returns a docker that runs command, recording what it sends in msgs.
func testDocker(command string, msgs *[]sent) docker {
	return docker{Docker: Docker{Command: command}, emit: func(t iohost.AssetEventType, text string) error {
		*msgs = append(*msgs, sent{t, text})
		return nil
	}}
}

// From upstream's exists tests: docker inspect's success means the image exists, its exit codes 1 (Docker) and 125 (Podman) mean it doesn't, and anything else is an error.
func TestDockerExists(t *testing.T) {
	fake := newFakeDocker(t, "docker", `*absent-docker*) exit 1;;
*absent-podman*) exit 125;;
*other*) exit 47;;`)
	var msgs []sent
	d := testDocker("docker", &msgs)
	for _, tc := range []struct {
		tag     string
		want    bool
		wantErr string
	}{
		{"foo", true, ""},
		{"absent-docker", false, ""},
		{"absent-podman", false, ""},
		{"other", false, "docker inspect other exited with error code 47"},
	} {
		got, err := d.exists(t.Context(), tc.tag)
		if got != tc.want || (err == nil) != (tc.wantErr == "") || (err != nil && err.Error() != tc.wantErr) {
			t.Errorf("exists(%q) = %v, %v, want %v, %q", tc.tag, got, err, tc.want, tc.wantErr)
		}
	}
	if got := fake.commandLines(t); got[0] != "docker inspect foo" {
		t.Errorf("command lines = %q", got)
	}
	// Each inspect sends its command line, as upstream's has since toolkit-lib 1.43.0.
	want := []sent{{iohost.AssetEventShellOpen, "docker inspect foo"}, {iohost.AssetEventShellOpen, "docker inspect absent-docker"}, {iohost.AssetEventShellOpen, "docker inspect absent-podman"}, {iohost.AssetEventShellOpen, "docker inspect other"}}
	if !slices.Equal(msgs, want) {
		t.Errorf("inspect sent %v, want %v", msgs, want)
	}

	// An error that isn't a command's failure, such as a missing docker CLI, is an error too.
	d.Command = "no-such-docker-anywhere"
	if got, err := d.exists(t.Context(), "foo"); got || err == nil {
		t.Errorf("exists with no docker = %v, %v, want an error", got, err)
	}
}

// From upstream's "includes BUILDX_NO_DEFAULT_ATTESTATIONS env variable in commands", with a nil environment, which is the process's.
func TestDockerBuildEnvironment(t *testing.T) {
	out := filepath.Join(t.TempDir(), "env")
	newFakeDocker(t, "docker", `build*) echo "$BUILDX_NO_DEFAULT_ATTESTATIONS ${HOME:+home}" > '`+out+`';;`)
	t.Setenv("HOME", "/somewhere")
	var msgs []sent
	if err := testDocker("docker", &msgs).build(t.Context(), t.TempDir(), "bar", cloudassembly.DockerImageSource{}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(out); string(b) != "1 home\n" {
		t.Errorf("the build saw %q, want BUILDX_NO_DEFAULT_ATTESTATIONS=1 and the process's environment", b)
	}
}

// From upstream's "forwards redact flags so --build-arg/--secret values are masked in logs" and shell.test.ts's redaction tests: the command gets the real values, and the command line shown, and its failure, mask them.
func TestDockerBuildRedacts(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	fake := newFakeDocker(t, "docker", `build*) echo "$*" > '`+argsFile+`'; echo nope >&2; exit 3;;`)
	var msgs []sent
	src := cloudassembly.DockerImageSource{DockerBuildArgs: map[string]string{"TOKEN": "supersecret", "B": "2"}, DockerBuildSecrets: map[string]string{"id1": "src=/secret/file"}, DockerBuildSSH: "default"}
	err := testDocker("docker", &msgs).build(t.Context(), dir, "bar", src)
	want := "docker build --build-arg 'B=<redacted>' --build-arg 'TOKEN=<redacted>' --secret 'id=<redacted>' --ssh default --tag bar ."
	if f, ok := errors.AsType[*processFailed](err); !ok || f.exitCode != 3 || err.Error() != want+" exited with error code 3: nope" {
		t.Errorf("build = %v, want a failure showing %q", err, want)
	}
	if !slices.Equal(msgs, []sent{{iohost.AssetEventShellOpen, want}, {iohost.AssetEventShellStderr, "nope"}}) {
		t.Errorf("messages = %v", msgs)
	}
	if b, _ := os.ReadFile(argsFile); string(b) != "build --build-arg B=2 --build-arg TOKEN=supersecret --secret id=id1,src=/secret/file --ssh default --tag bar .\n" {
		t.Errorf("docker got %q, want the real values", b)
	}
	if calls := fake.calls(t); calls[0].dir != realPath(t, dir) {
		t.Errorf("build ran in %s, want %s", calls[0].dir, dir)
	}
}

func TestBuildArgs(t *testing.T) {
	src := cloudassembly.DockerImageSource{
		DockerBuildArgs:     map[string]string{"b": "2", "a": "1"},
		DockerBuildContexts: map[string]string{"ctx": "../c"},
		DockerBuildSecrets:  map[string]string{"s": "env=S"},
		DockerBuildSSH:      "default",
		DockerBuildTarget:   "stage",
		DockerFile:          "Other.Dockerfile",
		NetworkMode:         "host",
		Platform:            "linux/amd64",
		DockerOutputs:       []string{"type=docker", "type=local,dest=out"},
		CacheFrom:           []cloudassembly.DockerCacheOption{{Type: "gha"}},
		CacheTo:             &cloudassembly.DockerCacheOption{Type: "inline"},
		CacheDisabled:       true,
	}
	want := []string{"build", "--build-arg", "a=1", "--build-arg", "b=2", "--build-context", "ctx=../c", "--secret", "id=s,env=S", "--ssh", "default", "--tag", "t", "--target", "stage", "--file", "Other.Dockerfile", "--network", "host", "--platform", "linux/amd64", "--output=type=docker", "--output=type=local,dest=out", "--cache-from", "type=gha", "--cache-to", "type=inline", "--no-cache", "."}
	if got := buildArgs("t", src); !slices.Equal(got, want) {
		t.Errorf("buildArgs =\n%q\nwant\n%q", got, want)
	}
	if got := buildArgs("t", cloudassembly.DockerImageSource{}); !slices.Equal(got, []string{"build", "--tag", "t", "."}) {
		t.Errorf("buildArgs of nothing = %q", got)
	}
}

// Parameters that are there but empty leave a trailing comma, as upstream's do.
func TestCacheFlag(t *testing.T) {
	for _, tc := range []struct {
		c    cloudassembly.DockerCacheOption
		want string
	}{
		{cloudassembly.DockerCacheOption{Type: "gha"}, "type=gha"},
		{cloudassembly.DockerCacheOption{Type: "gha", Params: map[string]string{}}, "type=gha,"},
		{cloudassembly.DockerCacheOption{Type: "registry", Params: map[string]string{"ref": "r", "mode": "max"}}, "type=registry,mode=max,ref=r"},
	} {
		if got := cacheFlag(tc.c); got != tc.want {
			t.Errorf("cacheFlag(%+v) = %q, want %q", tc.c, got, tc.want)
		}
	}
}

func TestRegistryHost(t *testing.T) {
	for in, want := range map[string]string{
		"https://proxy.com/":          "proxy.com",
		"http://proxy.com":            "proxy.com",
		"proxy.com/":                  "proxy.com",
		"https://proxy.com//":         "proxy.com/",
		"https://http://proxy.com/":   "http://proxy.com",
		"HTTPS://proxy.com":           "HTTPS://proxy.com",
		"1.dkr.ecr.r.amazonaws.com":   "1.dkr.ecr.r.amazonaws.com",
		"https://1.dkr.ecr.amazonaws": "1.dkr.ecr.amazonaws",
	} {
		if got := registryHost(in); got != want {
			t.Errorf("registryHost(%q) = %q, want %q", in, got, want)
		}
	}
}

// From upstream's 'ignore' output destination in shell.ts: an ignored command sends its command line, but none of its output, on either stream.
func TestDockerIgnore(t *testing.T) {
	fake := newFakeDocker(t, "docker", `login*) echo 'WARNING! Your password will be stored unencrypted' >&2; echo 'Login Succeeded';;`)
	var msgs []sent
	out, err := testDocker("docker", &msgs).execute(t.Context(), []string{"login", "--password-stdin", "host"}, execOptions{runOptions: runOptions{stdin: "secret"}, ignore: true})
	if err != nil || out != "Login Succeeded\n" {
		t.Errorf("execute = %q, %v, want the command's standard output", out, err)
	}
	if want := []sent{{iohost.AssetEventShellOpen, "docker login --password-stdin host"}}; !slices.Equal(msgs, want) {
		t.Errorf("messages = %v, want %v", msgs, want)
	}
	if calls := fake.calls(t); len(calls) != 1 || calls[0].stdin != "secret" {
		t.Errorf("calls = %+v, want one with the password on standard input", calls)
	}
}

// docker push and tag send their command lines and output.
func TestDockerTagPush(t *testing.T) {
	fake := newFakeDocker(t, "docker", `push*) echo layer; echo done;;`)
	var msgs []sent
	d := testDocker("docker", &msgs)
	if err := d.tag(t.Context(), "a", "b"); err != nil {
		t.Fatal(err)
	}
	if err := d.push(t.Context(), "b"); err != nil {
		t.Fatal(err)
	}
	want := []sent{{iohost.AssetEventShellOpen, "docker tag a b"}, {iohost.AssetEventShellOpen, "docker push b"}, {iohost.AssetEventShellStdout, "layer"}, {iohost.AssetEventShellStdout, "done"}}
	if !slices.Equal(msgs, want) {
		t.Errorf("messages = %v, want %v", msgs, want)
	}
	fake.wantCommandLines(t, "docker tag a b", "docker push b")
}

// From upstream's execute: a docker CLI that can't be found fails with the advice to install it, whether it is named or a path; a working directory that doesn't exist fails with the system's error.
func TestDockerMissing(t *testing.T) {
	var msgs []sent
	for _, command := range []string{"no-such-docker-anywhere", filepath.Join(t.TempDir(), "docker")} {
		err := testDocker(command, &msgs).tag(t.Context(), "a", "b")
		want := "Failed to find and execute '" + command + "' while attempting to build a container asset. Please install '" + command + "' and try again. (Or set the 'CDK_DOCKER' environment variable to choose a different compatible container client.)"
		if err == nil || err.Error() != want {
			t.Errorf("error = %v, want %q", err, want)
		}
	}
	newFakeDocker(t, "docker", "")
	err := testDocker("docker", &msgs).build(t.Context(), filepath.Join(t.TempDir(), "missing"), "t", cloudassembly.DockerImageSource{})
	if !errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "Failed to find") {
		t.Errorf("build in a missing directory = %v, want the system's error", err)
	}
}

// A failure to send a message stops the command.
func TestDockerEmitFailure(t *testing.T) {
	fake := newFakeDocker(t, "docker", `push*) echo layer;;`)
	stop := errors.New("stop")
	failAt := func(at iohost.AssetEventType) docker {
		return docker{Docker: Docker{Command: "docker"}, emit: func(t iohost.AssetEventType, _ string) error {
			if t == at {
				return stop
			}
			return nil
		}}
	}
	if err := failAt(iohost.AssetEventShellOpen).push(t.Context(), "b"); err != stop {
		t.Errorf("push = %v, want the emitter's error", err)
	}
	if got := fake.commandLines(t); len(got) != 0 {
		t.Errorf("docker ran %q after its command line couldn't be sent", got)
	}
	if err := failAt(iohost.AssetEventShellStdout).push(t.Context(), "b"); err != stop {
		t.Errorf("push = %v, want the emitter's error", err)
	}
}

// From shell.test.ts: a command's standard output is returned, and its failure carries its exit code and standard error.
func TestRunWith(t *testing.T) {
	dir := t.TempDir()
	tool := script(t, dir, "tool", `printf '%s|%s|%s' "$(pwd -P)" "$FROM_CALLER" "$(cat)"
[ "$1" = fail ] && { echo boom >&2; exit 3; }
exit 0
`)
	work := t.TempDir()
	out, err := runWith(t.Context(), []string{tool}, runOptions{dir: work, env: []string{"FROM_CALLER=yes"}, stdin: "input"}, func(bool, string) error { return nil })
	if want := realPath(t, work) + "|yes|input"; out != want || err != nil {
		t.Errorf("runWith = %q, %v, want %q", out, err, want)
	}
	_, err = runWith(t.Context(), []string{tool, "fail", "--build-arg", "TOKEN=supersecret"}, runOptions{redact: []string{"--build-arg"}}, func(bool, string) error { return nil })
	f, ok := errors.AsType[*processFailed](err)
	if want := tool + " fail --build-arg 'TOKEN=<redacted>' exited with error code 3: boom"; !ok || f.exitCode != 3 || err.Error() != want {
		t.Errorf("runWith = %v, want %q", err, want)
	}
	if _, err := runWith(t.Context(), []string{"no-such-command-anywhere"}, runOptions{}, nil); !errors.Is(err, exec.ErrNotFound) {
		t.Errorf("runWith = %v, want the system's error", err)
	}
}

func TestRedactArgs(t *testing.T) {
	flags := []string{"--build-arg", "--secret"}
	for _, tc := range []struct{ in, want []string }{
		{[]string{"build", "--build-arg", "K=V=W", "--secret", "id=s,src=f", "--tag", "t"}, []string{"build", "--build-arg", "K=<redacted>", "--secret", "id=<redacted>", "--tag", "t"}},
		{[]string{"--build-arg", "novalue"}, []string{"--build-arg", "<redacted>"}},
		{[]string{"x", "--build-arg"}, []string{"x", "--build-arg"}},
		{[]string{"--build-arg", "--build-arg", "--secret", "a=b"}, []string{"--build-arg", "<redacted>", "--secret", "a=<redacted>"}},
	} {
		in := slices.Clone(tc.in)
		if got := redactArgs(in, flags); !slices.Equal(got, tc.want) {
			t.Errorf("redactArgs(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if !slices.Equal(in, tc.in) {
			t.Errorf("redactArgs changed its argument to %q", in)
		}
	}
}
