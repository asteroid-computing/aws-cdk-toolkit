// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"encoding/json/jsontext"
	"fmt"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/contextprovider"
)

// ContextProviderPlugin answers the context lookups an app makes with provider "plugin" and this plugin's name: upstream's ContextProviderPlugin, as a Go value in [Options.ContextProviderPlugins] rather than an npm module loaded by name (Epic C's C.9).
//
// An aws-cdk-go app reaches the plugin registered as "build-info" with a lookup such as:
//
//	awscdk.ContextProvider_GetValue(stack, &awscdk.GetContextValueOptions{
//		Provider:   jsii.String("plugin"),
//		Props:      &map[string]any{"pluginName": "build-info", "component": "web"},
//		DummyValue: "dummy",
//	})
//
// It is experimental upstream, as here.
//
// The toolkit gives a plugin no AWS credentials, as upstream gives its plugins none: a plugin that calls AWS is constructed with the configuration it should use.
// The toolkit may call a plugin from several goroutines at once, since a [Toolkit] is safe for concurrent use.
type ContextProviderPlugin interface {
	// Value returns the value of the lookup, which the toolkit encodes as JSON and gives the app.
	// An error doesn't fail the synthesis: its message becomes the value, which the app reports and which is never saved.
	Value(ctx context.Context, q ContextQuery) (any, error)
}

// ContextQuery is one lookup a [ContextProviderPlugin] answers.
type ContextQuery struct {
	// Key is the context key the value is saved under.
	Key string

	// Props is the app's query, a JSON object: what upstream passes to getValue.
	// It holds pluginName, and account, region and lookupRoleArn when the app included its environment, the role's placeholders, such as ${AWS::Partition}, replaced.
	Props jsontext.Value

	// Environment is the query's account and region, resolved, or "?" for each when the query names none.
	Environment cloudassembly.Environment
}

// contextPluginAdapter gives a [ContextProviderPlugin] to package contextprovider.
type contextPluginAdapter struct{ ContextProviderPlugin }

func (a contextPluginAdapter) Value(ctx context.Context, q contextprovider.Query) (any, error) {
	return a.ContextProviderPlugin.Value(ctx, ContextQuery{Key: q.Key, Props: q.Props, Environment: q.Environment})
}

// adaptContextPlugins returns a copy of plugins for package contextprovider.
// It fails with a [cdkerr.Error] of Kind [cdkerr.KindToolkit] and Code "InvalidContextProvider" when a plugin is nil, as upstream's registerContextProviderAlpha refuses a provider without getValue.
func adaptContextPlugins(plugins map[string]ContextProviderPlugin) (map[string]contextprovider.Provider, error) {
	out := make(map[string]contextprovider.Provider, len(plugins))
	for name, p := range plugins {
		if p == nil {
			return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "InvalidContextProvider", Msg: fmt.Sprintf("context-provider plugin %q is nil", name)}
		}
		out[name] = contextPluginAdapter{p}
	}
	return out, nil
}
