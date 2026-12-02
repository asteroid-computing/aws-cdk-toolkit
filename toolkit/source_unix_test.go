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
	"maps"
	"os"
	"path/filepath"
	"strings"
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
	a, err := FromCdkApp(shellApp, CdkAppOptions{WorkingDir: work, Synth: AppSynthOptions{DisableAssetStaging: true, BundlingStacks: []string{}}}).produce(t.Context(), sv)
	if err != nil {
		t.Fatal(err)
	}
	got := sentContext(t, a)
	wantValue(t, got, "fromCdkJson", "1")
	// An empty BundlingStacks means every stack here, unlike an empty override of cdk.json's.
	wantValue(t, got, "aws:cdk:bundling-stacks", `["**"]`)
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

// dirApp is a CDK app written in shell, run from an app directory's cdk.json: it records the context, CDK_VALIDATION, CDK_DEBUG and its working directory, and writes an empty assembly.
const dirApp = `printf '%s' "$CDK_CONTEXT_JSON" > "$CDK_OUTDIR/context.json" && printf '%s %s %s' "${CDK_VALIDATION-unset}" "${CDK_DEBUG-unset}" "$(pwd -P)" > "$CDK_OUTDIR/env.txt" && printf '{"version": "54.0.0", "artifacts": {}}' > "$CDK_OUTDIR/manifest.json"`

// cdkAppDirectory returns a new app directory whose cdk.json runs dirApp and holds settings, with the other files given.
func cdkAppDirectory(t *testing.T, settings map[string]any, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	cdkJSON := map[string]any{"app": dirApp}
	maps.Copy(cdkJSON, settings)
	b, err := json.Marshal(cdkJSON)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, "cdk.json"), string(b))
	for name, contents := range files {
		writeTestFile(t, filepath.Join(dir, name), contents)
	}
	return dir
}

// produceDirectory produces the app in dir, and returns the assembly's directory, the context the app was sent, and what it recorded of its environment.
func produceDirectory(t *testing.T, dir string, opts CdkAppDirectoryOptions) (asmDir string, context map[string]jsontext.Value, validation, debug, cwd string) {
	t.Helper()
	sv, _ := testServices()
	a, err := FromCdkAppDirectory(dir, opts).produce(t.Context(), sv)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := os.ReadFile(filepath.Join(a.Dir, "env.txt"))
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.SplitN(string(b), " ", 3)
	return a.Dir, sentContext(t, a), fields[0], fields[1], fields[2]
}

func wantCode(t *testing.T, err error, code, msg string) {
	t.Helper()
	var e *cdkerr.Error
	if !errors.As(err, &e) || e.Kind != cdkerr.KindToolkit || e.Code != code || !strings.Contains(e.Msg, msg) {
		t.Errorf("error = %#v, want Kind toolkit, Code %s and a message containing %q", err, code, msg)
	}
}

// TestFromCdkAppDirectory ports upstream's describe('fromCdkAppDirectory'), and tests where the port goes further.
func TestFromCdkAppDirectory(t *testing.T) {
	// The tests' own environment must not set what the settings under test set.
	for _, k := range []string{"CDK_VALIDATION", "CDK_DEBUG"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}

	t.Run("runs the app from cdk.json, in the app directory, into cdk.out", func(t *testing.T) {
		dir := cdkAppDirectory(t, nil, nil)
		asmDir, _, _, _, cwd := produceDirectory(t, dir, CdkAppDirectoryOptions{})
		if want := filepath.Join(dir, "cdk.out"); asmDir != want {
			t.Errorf("assembly directory = %s, want %s", asmDir, want)
		}
		if want, _ := filepath.EvalSymlinks(dir); cwd != want {
			t.Errorf("the app ran in %s, want %s", cwd, want)
		}
	})

	t.Run("honors the output directory from cdk.json", func(t *testing.T) {
		dir := cdkAppDirectory(t, map[string]any{"output": "other.out"}, nil)
		asmDir, _, _, _, _ := produceDirectory(t, dir, CdkAppDirectoryOptions{})
		if want := filepath.Join(dir, "other.out"); asmDir != want {
			t.Errorf("assembly directory = %s, want %s", asmDir, want)
		}
	})

	t.Run("fails with an actionable error when there is no cdk.json", func(t *testing.T) {
		sv, _ := testServices()
		_, err := FromCdkAppDirectory(t.TempDir(), CdkAppDirectoryOptions{}).produce(t.Context(), sv)
		wantCode(t, err, "CdkJsonMissing", "cdk.json not found at")
	})

	t.Run("fails when cdk.json does not say how to run the app", func(t *testing.T) {
		dir := cdkAppDirectory(t, nil, nil)
		writeTestFile(t, filepath.Join(dir, "cdk.json"), `{"output": "cdk.out"}`)
		sv, _ := testServices()
		_, err := FromCdkAppDirectory(dir, CdkAppDirectoryOptions{}).produce(t.Context(), sv)
		wantCode(t, err, "CdkJsonIncomplete", `missing "app" field`)
	})

	t.Run("context is read from cdk.json", func(t *testing.T) {
		dir := cdkAppDirectory(t, map[string]any{"context": map[string]any{"from-cdk-json": "yes"}}, nil)
		_, got, _, _, _ := produceDirectory(t, dir, CdkAppDirectoryOptions{})
		wantValue(t, got, "from-cdk-json", `"yes"`)
	})

	t.Run("context is read from cdk.context.json, with cdk.json winning a conflict", func(t *testing.T) {
		dir := cdkAppDirectory(t, map[string]any{"context": map[string]any{"shared": "from-cdk-json"}}, map[string]string{"cdk.context.json": `{"shared": "from-context-json", "only-in-context-json": "yes"}`})
		_, got, _, _, _ := produceDirectory(t, dir, CdkAppDirectoryOptions{})
		wantValue(t, got, "shared", `"from-cdk-json"`)
		wantValue(t, got, "only-in-context-json", `"yes"`)
	})

	t.Run("settings are read from cdk.json and turned into app context", func(t *testing.T) {
		dir := cdkAppDirectory(t, map[string]any{"versionReporting": false, "pathMetadata": false, "staging": false}, nil)
		_, got, _, _, _ := produceDirectory(t, dir, CdkAppDirectoryOptions{})
		wantValue(t, got, "aws:cdk:disable-version-reporting", "true")
		wantValue(t, got, "aws:cdk:disable-asset-staging", "true")
		// Disabled settings are expressed by the absence of the enabling key.
		wantValue(t, got, "aws:cdk:enable-path-metadata", "")
		wantValue(t, got, "aws:cdk:version-reporting", "")
	})

	t.Run("settings default to on when cdk.json says nothing", func(t *testing.T) {
		dir := cdkAppDirectory(t, nil, nil)
		_, got, validation, debug, _ := produceDirectory(t, dir, CdkAppDirectoryOptions{})
		wantValue(t, got, "aws:cdk:enable-path-metadata", "true")
		wantValue(t, got, "aws:cdk:enable-asset-metadata", "true")
		wantValue(t, got, "aws:cdk:version-reporting", "true")
		wantValue(t, got, "aws:cdk:bundling-stacks", `["**"]`)
		wantValue(t, got, "aws:cdk:disable-asset-staging", "")
		if validation != "unset" || debug != "unset" {
			t.Errorf("CDK_VALIDATION = %s, CDK_DEBUG = %s, want both unset", validation, debug)
		}
	})

	t.Run("settings reach the app as an environment variable where that is how the framework reads them", func(t *testing.T) {
		dir := cdkAppDirectory(t, map[string]any{"validation": false}, nil)
		_, _, validation, _, _ := produceDirectory(t, dir, CdkAppDirectoryOptions{})
		if validation != "false" {
			t.Errorf("CDK_VALIDATION = %s, want false", validation)
		}
	})

	t.Run("settings are overridden by synth options, like the CLI command line overrides cdk.json", func(t *testing.T) {
		dir := cdkAppDirectory(t, map[string]any{"versionReporting": false, "validation": false}, nil)
		_, got, validation, _, _ := produceDirectory(t, dir, CdkAppDirectoryOptions{Synth: SynthOverrides{VersionReporting: new(true), Validation: new(true)}})
		wantValue(t, got, "aws:cdk:version-reporting", "true")
		wantValue(t, got, "aws:cdk:disable-version-reporting", "")
		// Validation is back on, so nothing switches it off for the app any more.
		if validation != "unset" {
			t.Errorf("CDK_VALIDATION = %s, want unset", validation)
		}
	})

	// Upstream's "are not clobbered by a synth option that is explicitly undefined" is this case too, since a nil field is Go's undefined.
	t.Run("settings are left alone by synth options that do not mention them", func(t *testing.T) {
		dir := cdkAppDirectory(t, map[string]any{"versionReporting": false, "pathMetadata": false}, nil)
		_, got, _, _, _ := produceDirectory(t, dir, CdkAppDirectoryOptions{Synth: SynthOverrides{VersionReporting: new(true)}})
		wantValue(t, got, "aws:cdk:version-reporting", "true")
		wantValue(t, got, "aws:cdk:enable-path-metadata", "")

		_, got, _, _, _ = produceDirectory(t, dir, CdkAppDirectoryOptions{})
		wantValue(t, got, "aws:cdk:disable-version-reporting", "true")
	})

	// Upstream's overrides for these three don't reach cdk.json's settings, whose names differ; the port's do.
	t.Run("staging, bundling and debug overrides take effect over cdk.json", func(t *testing.T) {
		dir := cdkAppDirectory(t, map[string]any{"staging": true, "bundlingStacks": []string{"A"}, "debugApp": false}, nil)
		_, got, _, debug, _ := produceDirectory(t, dir, CdkAppDirectoryOptions{Synth: SynthOverrides{AssetStaging: new(false), BundlingStacks: []string{"B"}, Debug: new(true)}})
		wantValue(t, got, "aws:cdk:disable-asset-staging", "true")
		wantValue(t, got, "aws:cdk:bundling-stacks", `["B"]`)
		if debug != "true" {
			t.Errorf("CDK_DEBUG = %s, want true", debug)
		}

		_, got, _, _, _ = produceDirectory(t, dir, CdkAppDirectoryOptions{Synth: SynthOverrides{BundlingStacks: []string{}}})
		wantValue(t, got, "aws:cdk:bundling-stacks", `[]`)
	})

	t.Run("cdk.json's debugApp, bundlingStacks and truthy settings are read as upstream reads them", func(t *testing.T) {
		dir := cdkAppDirectory(t, map[string]any{"debugApp": true, "bundlingStacks": []string{}, "pathMetadata": 0, "assetMetadata": nil, "validation": "no"}, nil)
		_, got, validation, debug, _ := produceDirectory(t, dir, CdkAppDirectoryOptions{})
		wantValue(t, got, "aws:cdk:bundling-stacks", `[]`)
		wantValue(t, got, "aws:cdk:enable-path-metadata", "")
		wantValue(t, got, "aws:cdk:enable-asset-metadata", "true")
		if debug != "true" || validation != "unset" {
			t.Errorf("CDK_DEBUG = %s, CDK_VALIDATION = %s, want true and unset", debug, validation)
		}
	})

	t.Run("the user file's context applies under the app's", func(t *testing.T) {
		dir := cdkAppDirectory(t, map[string]any{"context": map[string]any{"shared": "app"}}, nil)
		user := filepath.Join(t.TempDir(), ".cdk.json")
		writeTestFile(t, user, `{"context": {"shared": "user", "only-user": 1}}`)
		_, got, _, _, _ := produceDirectory(t, dir, CdkAppDirectoryOptions{UserFile: user})
		wantValue(t, got, "shared", `"app"`)
		wantValue(t, got, "only-user", "1")
	})

	t.Run("cdk.json is read when the source produces", func(t *testing.T) {
		dir := t.TempDir()
		src := FromCdkAppDirectory(dir, CdkAppDirectoryOptions{})
		sv, _ := testServices()
		_, err := src.produce(t.Context(), sv)
		wantCode(t, err, "CdkJsonMissing", "cdk.json not found at")
		b, _ := json.Marshal(map[string]string{"app": dirApp})
		writeTestFile(t, filepath.Join(dir, "cdk.json"), string(b))
		a, err := src.produce(t.Context(), sv)
		if err != nil {
			t.Fatal(err)
		}
		a.Close()
	})

	for _, tc := range []struct {
		name, cdkJSON, code, msg string
	}{
		{"cdk.json that is not JSON", `{"app": `, "CdkJsonInvalid", "error reading"},
		{"app that is not a string", `{"app": ["x"]}`, "CdkJsonInvalid", `"app" in`},
		{"output that is not a string", `{"app": "x", "output": 1}`, "CdkJsonInvalid", `"output" in`},
		{"bundlingStacks that are not strings", `{"app": "x", "bundlingStacks": "**"}`, "CdkJsonInvalid", `"bundlingStacks" in`},
		{"a null bundlingStacks pattern", `{"app": "x", "bundlingStacks": ["A", null]}`, "CdkJsonInvalid", `"bundlingStacks" in`},
		{"cdk.json that is an array with duplicate names in it", `[{"a": 1, "a": 2}]`, "CdkJsonIncomplete", `missing "app" field`},
		{"cdk.json that is not an object", `["app"]`, "CdkJsonIncomplete", `missing "app" field`},
		{"empty app", `{"app": ""}`, "CdkJsonIncomplete", `missing "app" field`},
	} {
		t.Run("fails on "+tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTestFile(t, filepath.Join(dir, "cdk.json"), tc.cdkJSON)
			sv, _ := testServices()
			_, err := FromCdkAppDirectory(dir, CdkAppDirectoryOptions{}).produce(t.Context(), sv)
			wantCode(t, err, tc.code, tc.msg)
		})
	}
}
