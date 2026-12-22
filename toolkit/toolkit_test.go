// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost/console"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
	"github.com/aws/aws-sdk-go-v2/aws"
)

func TestNewDefaultHost(t *testing.T) {
	tk, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	h, ok := tk.host.(textHost)
	if !ok {
		t.Fatalf("host is %T, want textHost", tk.host)
	}
	if _, ok := h.host.(*console.NonInteractive); !ok {
		t.Errorf("default host is %T, want *console.NonInteractive", h.host)
	}
}

func TestNewRetryOptions(t *testing.T) {
	for _, r := range []RetryOptions{{}, {MaxAttempts: 1, Mode: aws.RetryModeStandard}, {MaxAttempts: 10, Mode: aws.RetryModeAdaptive}} {
		if _, err := New(Options{AWS: AWSOptions{Retry: r}}); err != nil {
			t.Errorf("New with %+v = %v, want no error", r, err)
		}
	}
	for _, r := range []RetryOptions{{MaxAttempts: -1}, {Mode: "adaptve"}} {
		if _, err := New(Options{AWS: AWSOptions{Retry: r}}); errorCode(err) != "InvalidRetryConfiguration" {
			t.Errorf("New with %+v = %v, want InvalidRetryConfiguration", r, err)
		}
	}
}

func TestTextHost(t *testing.T) {
	tests := []struct {
		name              string
		noEmojis, noColor bool
		in, want          string
	}{
		{"trims always", false, false, "\n✨  Synthesis time: 1.5s\n", "✨  Synthesis time: 1.5s"},
		{"trims as JavaScript does", false, false, "\uFEFF a \u00a0", "a"},
		{"keeps NEL, which JavaScript doesn't trim", false, false, "\u0085a", "\u0085a"},
		{"keeps colour", false, false, "\x1b[31mred\x1b[39m", "\x1b[31mred\x1b[39m"},
		// From upstream's "whitespace inside color codes is trimmed from a message".
		{"trims inside colour", false, false, "\x1b[1m\n\x1b[32m test message \x1b[39m\n\x1b[22m", "\x1b[1m\x1b[32mtest message\x1b[39m\x1b[22m"},
		{"trims inside colour, past empty text", false, false, " \x1b[1m \x1b[32m\x1b[2m a b \x1b[0m \x1b[0m ", "\x1b[1m\x1b[32m\x1b[2ma b\x1b[0m\x1b[0m"},
		{"trims only whitespace and colour to the codes", false, false, "\x1b[1m \n \x1b[22m", "\x1b[1m\x1b[22m"},
		{"keeps whitespace between colour inside the message", false, false, "a \x1b[1m b \x1b[22m c", "a \x1b[1m b \x1b[22m c"},
		{"no emojis trims inside colour", true, false, "\x1b[32m✨  done\x1b[39m", "\x1b[32mdone\x1b[39m"},
		{"no emojis", true, false, "✅  Stack (no changes)", "Stack (no changes)"},
		{"no emojis keeps text-presentation symbols", true, false, "⚠ warning", "⚠ warning"},
		{"no emojis removes flags and new emojis", true, false, "🇬🇧🫨 done", "done"},
		{"no colour", false, true, "\x1b[1m\x1b[32mbold green\x1b[39m\x1b[22m and \u009b0mplain", "bold green and plain"},
		{"both", true, true, "\x1b[32m✨  done\x1b[39m", "done"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := &toolkittest.Recorder{}
			h := textHost{host: rec, noEmojis: tt.noEmojis, noColor: tt.noColor}
			if err := h.Notify(t.Context(), iohost.Message{Code: "CDK_TOOLKIT_I0000", Text: tt.in}); err != nil {
				t.Fatal(err)
			}
			if _, err := h.Request(t.Context(), iohost.Request{Message: iohost.Message{Text: tt.in}, Default: true}); err != nil {
				t.Fatal(err)
			}
			if got := rec.Messages()[0]; got.Text != tt.want || got.Code != "CDK_TOOLKIT_I0000" {
				t.Errorf("message = %q (%s), want %q", got.Text, got.Code, tt.want)
			}
			if got := rec.Requests()[0].Text; got != tt.want {
				t.Errorf("request text = %q, want %q", got, tt.want)
			}
		})
	}
}

// fakeToolkit returns a toolkit whose AWS access goes through the fake, whose default credentials are for account 11111 in region eu-west-3.
func fakeToolkit(t *testing.T) (*Toolkit, *toolkittest.Recorder, *awsfake.Server) {
	t.Helper()
	f := awsfake.New(t)
	f.RegisterUser("11111", "AKIDEXAMPLE", "")
	cfg := f.ConfigFor("eu-west-3")
	rec := &toolkittest.Recorder{}
	tk, err := New(Options{Host: rec, AWS: AWSOptions{Config: &cfg}})
	if err != nil {
		t.Fatal(err)
	}
	return tk, rec, f
}

func TestAWSAccessIsLazy(t *testing.T) {
	tk, _, _ := fakeToolkit(t)
	sv := tk.services(iohost.ActionSynth)
	a, err := FromAssemblyDirectory(fixtures.CloudAssembly(t, "stages"), AssemblyDirectoryOptions{}).produce(t.Context(), sv)
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	if tk.provider != nil {
		t.Error("reading an assembly directory built the AWS access")
	}
}

func TestAWSAccessGivesAppsTheDefaultEnvironment(t *testing.T) {
	tk, rec, f := fakeToolkit(t)
	var env map[string]string
	builder := func(_ context.Context, p BuilderProps) (string, error) {
		env = p.Env
		writeTestFile(t, filepath.Join(p.Outdir, "manifest.json"), `{"version": "54.0.0", "artifacts": {}}`)
		return p.Outdir, nil
	}
	for range 2 {
		a, err := FromAssemblyBuilder(builder, AssemblyBuilderOptions{}).produce(t.Context(), tk.services(iohost.ActionSynth))
		if err != nil {
			t.Fatal(err)
		}
		a.Close()
	}
	if env["CDK_DEFAULT_REGION"] != "eu-west-3" || env["CDK_DEFAULT_ACCOUNT"] != "11111" {
		t.Errorf("env = %v", env)
	}
	if n := len(f.CallsTo("GetCallerIdentity")); n != 1 {
		t.Errorf("GetCallerIdentity called %d times, want 1: the access isn't kept", n)
	}
	if len(rec.WithCode(iohost.AssemblyI0010.ID)) == 0 {
		t.Error("no CDK_ASSEMBLY_I0010 message: the access doesn't send its messages to the toolkit's host")
	}
}

func TestAWSAccessConcurrent(t *testing.T) {
	tk, _, _ := fakeToolkit(t)
	var wg sync.WaitGroup
	got := make([]*awsauth.Provider, 8)
	for i := range got {
		wg.Go(func() {
			p, err := tk.services(iohost.ActionSynth).aws(t.Context())
			if err != nil {
				t.Error(err)
			}
			got[i] = p
		})
	}
	wg.Wait()
	for _, p := range got {
		if p == nil || p != got[0] {
			t.Fatal("concurrent callers got different AWS access")
		}
	}
}

func TestAWSAccessFailureIsNotKept(t *testing.T) {
	for _, k := range []string{"AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_REGION", "AWS_DEFAULT_REGION", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	dir := t.TempDir()
	config := filepath.Join(dir, "config")
	writeTestFile(t, config, "")
	t.Setenv("AWS_CONFIG_FILE", config)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "credentials"))
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")

	tk, err := New(Options{Host: &toolkittest.Recorder{}, AWS: AWSOptions{Profile: "dev"}})
	if err != nil {
		t.Fatal(err)
	}
	get := tk.services(iohost.ActionSynth).aws
	if _, err := get(t.Context()); !errors.Is(err, cdkerr.ErrAuthentication) {
		t.Fatalf("with no such profile: err = %v, want an authentication error", err)
	}
	writeTestFile(t, config, "[profile dev]\nregion = eu-west-1\n")
	p, err := get(t.Context())
	if err != nil {
		t.Fatalf("after adding the profile: %v", err)
	}
	if p.DefaultRegion() != "eu-west-1" {
		t.Errorf("region = %q, want eu-west-1", p.DefaultRegion())
	}
}
