// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

//go:build unix

package toolkit

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/contextprovider"
)

// shellApp is a CDK app written in shell: it records the context it was sent, and writes an empty assembly.
const shellApp = `printf '%s' "$CDK_CONTEXT_JSON" > "$CDK_OUTDIR/context.json" && printf '{"version": "54.0.0", "artifacts": {}}' > "$CDK_OUTDIR/manifest.json"`

func TestFromCdkApp(t *testing.T) {
	work := t.TempDir()
	writeTestFile(t, filepath.Join(work, "cdk.json"), `{"app": "x", "context": {"fromCdkJson": 1}}`)
	sv, _ := testServices()

	// By default the context comes from the app directory, as the CLI keeps it.
	a, err := FromCdkApp(shellApp, CdkAppOptions{WorkingDir: work, Synth: AppSynthOptions{DisableAssetStaging: true}}).produce(t.Context(), sv)
	if err != nil {
		t.Fatal(err)
	}
	got := sentContext(t, a)
	wantValue(t, got, "fromCdkJson", "1")
	wantValue(t, got, "aws:cdk:disable-asset-staging", "true")
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}

	store := MemoryContext(map[string]jsontext.Value{"fromStore": jsontext.Value(`"s"`)})
	a, err = FromCdkApp(shellApp, CdkAppOptions{WorkingDir: work, ContextStore: store}).produce(t.Context(), sv)
	if err != nil {
		t.Fatal(err)
	}
	got = sentContext(t, a)
	wantValue(t, got, "fromStore", `"s"`)
	wantValue(t, got, "fromCdkJson", "")
	a.Close()
}

func sentContext(t *testing.T, a *Assembly) map[string]jsontext.Value {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(a.Dir, "context.json"))
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]jsontext.Value
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

// lookupApp is a CDK app written in shell that reports the context keys "good" and "bad" missing until it is sent them.
const lookupApp = `case "$CDK_CONTEXT_JSON" in
*'"good"'*) printf '{"version": "54.0.0", "artifacts": {}}' ;;
*) printf '{"version": "54.0.0", "artifacts": {}, "missing": [{"key": "good", "provider": "testprovider", "props": {}}, {"key": "bad", "provider": "testprovider", "props": {}}]}' ;;
esac > "$CDK_OUTDIR/manifest.json"`

func TestFromCdkAppLookups(t *testing.T) {
	work := t.TempDir()
	sv, _ := testServices()
	sv.providers.Providers = contextprovider.Registry{"testprovider": providerFunc(func(_ context.Context, q contextprovider.Query) (any, error) {
		if q.Key == "bad" {
			return nil, errors.New("lookup failed")
		}
		return "found", nil
	})}
	a, err := FromCdkApp(lookupApp, CdkAppOptions{WorkingDir: work}).produce(t.Context(), sv)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Manifest.Missing) != 0 {
		t.Errorf("still missing %v", a.Manifest.Missing)
	}
	a.Close()
	b, err := os.ReadFile(filepath.Join(work, "cdk.context.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "{\n  \"good\": \"found\"\n}\n" {
		t.Errorf("cdk.context.json = %s, want the value found and not the failed lookup", b)
	}

	// With lookups disabled, missing context fails.
	if _, err := FromCdkApp(lookupApp, CdkAppOptions{WorkingDir: t.TempDir(), DisableLookups: true}).produce(t.Context(), sv); !errors.Is(err, cdkerr.ErrContextLookupsDisabled) {
		t.Errorf("lookups disabled: error = %v", err)
	}
}

// envApp is a CDK app written in shell: it records its default environment, and writes an empty assembly.
const envApp = `printf '%s %s' "${CDK_DEFAULT_REGION-unset}" "${CDK_DEFAULT_ACCOUNT-unset}" > "$CDK_OUTDIR/env.txt" && printf '{"version": "54.0.0", "artifacts": {}}' > "$CDK_OUTDIR/manifest.json"`

func TestFromCdkAppDefaultEnvironment(t *testing.T) {
	for _, k := range []string{"CDK_DEFAULT_REGION", "CDK_DEFAULT_ACCOUNT"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	sv, f := awsServices(t)
	for _, tc := range []struct {
		name string
		opts CdkAppOptions
		want string
	}{
		{"default", CdkAppOptions{}, "eu-west-3 11111"},
		{"the caller's Env wins", CdkAppOptions{Env: map[string]string{"CDK_DEFAULT_ACCOUNT": "99999"}}, "eu-west-3 99999"},
		{"disabled", CdkAppOptions{DisableDefaultEnvironment: true}, "unset unset"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.opts.WorkingDir = t.TempDir()
			a, err := FromCdkApp(envApp, tc.opts).produce(t.Context(), sv)
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			b, err := os.ReadFile(filepath.Join(a.Dir, "env.txt"))
			if err != nil || string(b) != tc.want {
				t.Errorf("the app saw %q, %v, want %q", b, err, tc.want)
			}
		})
	}
	if n := len(f.CallsTo("GetCallerIdentity")); n != 1 {
		t.Errorf("GetCallerIdentity called %d times, want 1", n)
	}
}
