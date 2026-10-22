// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit_test

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkit"
)

// buildInfo answers lookups of a component's latest build, as a plugin backed by a build server might.
type buildInfo struct {
	versions map[string]string // versions by component
}

func (b buildInfo) Value(_ context.Context, q toolkit.ContextQuery) (any, error) {
	var props struct {
		Component string `json:"component"`
	}
	if err := json.Unmarshal(q.Props, &props); err != nil {
		return nil, err
	}
	v, ok := b.versions[props.Component]
	if !ok {
		return nil, fmt.Errorf("no build of %q", props.Component)
	}
	return map[string]string{"version": v}, nil
}

// A context-provider plugin answers the lookups an app makes with provider "plugin" and the plugin's name.
// The builder here stands in for an aws-cdk-go app that makes the lookup shown on [toolkit.ContextProviderPlugin] with IncludeEnvironment false, so the query names no account or region.
func ExampleContextProviderPlugin() {
	tk, err := toolkit.New(toolkit.Options{
		Host:                   iohost.NewSlogHost(slog.New(slog.DiscardHandler)),
		ContextProviderPlugins: map[string]toolkit.ContextProviderPlugin{"build-info": buildInfo{versions: map[string]string{"web": "1.2.3"}}},
	})
	if err != nil {
		panic(err)
	}

	const key = "plugin:component=web:pluginName=build-info"
	app := func(_ context.Context, p toolkit.BuilderProps) (string, error) {
		manifest := `{"version": "54.0.0", "artifacts": {}, "missing": [{"key": "` + key + `", "provider": "plugin", "props": {"pluginName": "build-info", "component": "web"}}]}`
		if v, ok := p.Context[key]; ok {
			fmt.Println("the app was sent", v)
			manifest = `{"version": "54.0.0", "artifacts": {}}`
		}
		return p.Outdir, os.WriteFile(filepath.Join(p.Outdir, "manifest.json"), []byte(manifest), 0o644)
	}
	src := toolkit.FromAssemblyBuilder(app, toolkit.AssemblyBuilderOptions{DisableDefaultEnvironment: true})
	a, err := tk.Synth(context.Background(), src, toolkit.SynthOptions{Stacks: cloudassembly.Selector{Strategy: cloudassembly.StrategyAllStacks, AllowEmpty: true}})
	if err != nil {
		panic(err)
	}
	defer a.Close()
	// Output: the app was sent map[version:1.2.3]
}
