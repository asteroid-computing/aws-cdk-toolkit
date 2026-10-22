// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/contextprovider"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// pluginFunc is a ContextProviderPlugin written as a function.
type pluginFunc func(ctx context.Context, q ContextQuery) (any, error)

func (f pluginFunc) Value(ctx context.Context, q ContextQuery) (any, error) { return f(ctx, q) }

func constantPlugin(v any) ContextProviderPlugin {
	return pluginFunc(func(context.Context, ContextQuery) (any, error) { return v, nil })
}

// TestNewContextProviderPlugins is ported from upstream's plugin-host.test.ts: a plugin is registered, and a value that isn't one is refused.
func TestNewContextProviderPlugins(t *testing.T) {
	tk, err := New(Options{ContextProviderPlugins: map[string]ContextProviderPlugin{"name": constantPlugin("asdf")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(tk.contextPlugins) != 1 {
		t.Errorf("plugins = %v, want one", tk.contextPlugins)
	}

	_, err = New(Options{ContextProviderPlugins: map[string]ContextProviderPlugin{"name": nil}})
	var e *cdkerr.Error
	if !errors.As(err, &e) || e.Kind != cdkerr.KindToolkit || e.Code != "InvalidContextProvider" || !strings.Contains(e.Msg, `"name"`) {
		t.Errorf("a nil plugin: error = %v, want a toolkit error with Code InvalidContextProvider naming it", err)
	}
}

func TestContextPluginAdapter(t *testing.T) {
	type key struct{}
	ctx := context.WithValue(t.Context(), key{}, "v")
	var got ContextQuery
	var gotCtx context.Context
	p := pluginFunc(func(ctx context.Context, q ContextQuery) (any, error) { gotCtx, got = ctx, q; return "x", nil })
	q := contextprovider.Query{Key: pluginQuery.Key, Props: pluginQuery.Props, Environment: pluginQuery.Environment}
	if v, err := (contextPluginAdapter{p}).Value(ctx, q); v != "x" || err != nil {
		t.Errorf("Value = %v, %v", v, err)
	}
	if gotCtx.Value(key{}) != "v" {
		t.Error("the plugin wasn't given the context")
	}
	wantPluginQuery(t, []ContextQuery{got})
}

// TestContextProviderPluginsAreTheToolkits is ported from upstream's plugins.test.ts: two toolkits have independent plugins.
func TestContextProviderPluginsAreTheToolkits(t *testing.T) {
	plugins := map[string]ContextProviderPlugin{"a": constantPlugin("a")}
	tk1, err := New(Options{ContextProviderPlugins: plugins})
	if err != nil {
		t.Fatal(err)
	}
	tk2, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	plugins["b"] = constantPlugin("b")
	if got := tk1.services(iohost.ActionSynth).providers.Plugins; len(got) != 1 || got["a"] == nil {
		t.Errorf("first toolkit's plugins = %v, want only a: the toolkit doesn't keep its own copy", got)
	}
	if got := tk2.services(iohost.ActionSynth).providers.Plugins; len(got) != 0 {
		t.Errorf("second toolkit's plugins = %v, want none", got)
	}
}

// pluginToolkit returns a toolkit with plugins, whose AWS access goes through the fake, whose default credentials are for account 11111 in region eu-west-3.
func pluginToolkit(t *testing.T, plugins map[string]ContextProviderPlugin) *Toolkit {
	t.Helper()
	f := awsfake.New(t)
	f.RegisterUser("11111", "AKIDEXAMPLE", "")
	cfg := f.ConfigFor("eu-west-3")
	tk, err := New(Options{Host: &toolkittest.Recorder{}, AWS: AWSOptions{Config: &cfg}, ContextProviderPlugins: plugins})
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

// pluginMissing is the missing context of an app with two plugin lookups, as aws-cdk-lib reports them for a stack in account 11111 and region eu-west-3: "good", which the build-info plugin answers, and "bad", which the failing plugin fails.
const pluginMissing = `[{"key": "good", "provider": "plugin", "props": {"account": "11111", "region": "eu-west-3", "lookupRoleArn": "arn:${AWS::Partition}:iam::11111:role/cdk-hnb659fds-lookup-role-11111-eu-west-3", "pluginName": "build-info", "component": "web"}}, {"key": "bad", "provider": "plugin", "props": {"pluginName": "failing"}}]`

// pluginQuery is the query the build-info plugin is given for "good".
var pluginQuery = ContextQuery{
	Key:         "good",
	Props:       jsontext.Value(`{"account":"11111","region":"eu-west-3","lookupRoleArn":"arn:aws:iam::11111:role/cdk-hnb659fds-lookup-role-11111-eu-west-3","pluginName":"build-info","component":"web"}`),
	Environment: cloudassembly.MakeEnvironment("11111", "eu-west-3"),
}

// recordingPlugins returns the build-info plugin, which records its queries and answers {"version": "1.2.3"}, and the failing plugin.
func recordingPlugins(got *[]ContextQuery) map[string]ContextProviderPlugin {
	return map[string]ContextProviderPlugin{
		"build-info": pluginFunc(func(_ context.Context, q ContextQuery) (any, error) {
			*got = append(*got, q)
			return map[string]string{"version": "1.2.3"}, nil
		}),
		"failing": pluginFunc(func(context.Context, ContextQuery) (any, error) { return nil, errors.New("no build server") }),
	}
}

// wantPluginQuery fails the test unless got is the one query the build-info plugin should be given.
func wantPluginQuery(t *testing.T, got []ContextQuery) {
	t.Helper()
	if len(got) != 1 {
		t.Fatalf("the plugin was given %d queries, want 1", len(got))
	}
	q := got[0]
	if q.Key != pluginQuery.Key || string(q.Props) != string(pluginQuery.Props) || q.Environment != pluginQuery.Environment {
		t.Errorf("query = {%s %s %+v}, want {%s %s %+v}", q.Key, q.Props, q.Environment, pluginQuery.Key, pluginQuery.Props, pluginQuery.Environment)
	}
}

// wantPluginContext fails the test unless the cdk.context.json in dir holds the build-info plugin's value and not the failed lookup.
func wantPluginContext(t *testing.T, dir string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "cdk.context.json"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "{\n  \"good\": {\n    \"version\": \"1.2.3\"\n  }\n}\n"; string(b) != want {
		t.Errorf("cdk.context.json = %s, want %s", b, want)
	}
}

// allowEmpty selects every stack of an assembly that may have none.
var allowEmpty = SynthOptions{Stacks: cloudassembly.Selector{Strategy: cloudassembly.StrategyAllStacks, AllowEmpty: true}}

func TestContextProviderPluginLookup(t *testing.T) {
	var queries []ContextQuery
	tk := pluginToolkit(t, recordingPlugins(&queries))
	var sent []map[string]any
	builder := func(_ context.Context, p BuilderProps) (string, error) {
		sent = append(sent, p.Context)
		manifest := `{"version": "54.0.0", "artifacts": {}, "missing": ` + pluginMissing + `}`
		if _, ok := p.Context["good"]; ok {
			manifest = `{"version": "54.0.0", "artifacts": {}}`
		}
		writeTestFile(t, filepath.Join(p.Outdir, "manifest.json"), manifest)
		return p.Outdir, nil
	}
	dir := t.TempDir()
	a, err := tk.Synth(t.Context(), FromAssemblyBuilder(builder, AssemblyBuilderOptions{ContextStore: AppContext(dir, AppContextOptions{})}), allowEmpty)
	if err != nil {
		t.Fatal(err)
	}
	a.Close()

	wantPluginQuery(t, queries)
	if len(sent) != 2 {
		t.Fatalf("the app was built %d times, want 2", len(sent))
	}
	if got, err := json.Marshal(sent[1]["good"]); err != nil || string(got) != `{"version":"1.2.3"}` {
		t.Errorf("the app was sent good = %s, %v", got, err)
	}
	bad, _ := sent[1]["bad"].(map[string]any)
	if bad["$providerError"] != "no build server" || bad[TransientContextKey] != true {
		t.Errorf("the app was sent bad = %v, want a transient provider error", sent[1]["bad"])
	}
	wantPluginContext(t, dir)
}

func TestUnrecognizedContextProviderPlugin(t *testing.T) {
	tk := pluginToolkit(t, map[string]ContextProviderPlugin{"other": constantPlugin("x")})
	builder := func(_ context.Context, p BuilderProps) (string, error) {
		writeTestFile(t, filepath.Join(p.Outdir, "manifest.json"), `{"version": "54.0.0", "artifacts": {}, "missing": [{"key": "k", "provider": "plugin", "props": {"pluginName": "nope"}}]}`)
		return p.Outdir, nil
	}
	_, err := tk.Synth(t.Context(), FromAssemblyBuilder(builder, AssemblyBuilderOptions{DisableDefaultEnvironment: true}), allowEmpty)
	var e *cdkerr.Error
	if !errors.As(err, &e) || e.Kind != cdkerr.KindContextProvider || e.Code != "UnrecognizedPlugin" || !strings.Contains(e.Msg, "plugin:nope") {
		t.Errorf("error = %v, want UnrecognizedPlugin naming plugin:nope", err)
	}
}
