// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

//go:build unix

package toolkit

import "testing"

// pluginApp is a CDK app written in shell that reports the plugin lookups of pluginMissing until it is sent "good", and records the context it was sent.
const pluginApp = `printf '%s' "$CDK_CONTEXT_JSON" > "$CDK_OUTDIR/context.json"
case "$CDK_CONTEXT_JSON" in
*'"good"'*) printf '{"version": "54.0.0", "artifacts": {}}' ;;
*) printf '%s' '{"version": "54.0.0", "artifacts": {}, "missing": ` + pluginMissing + `}' ;;
esac > "$CDK_OUTDIR/manifest.json"`

func TestContextProviderPluginLookupFromCdkApp(t *testing.T) {
	var queries []ContextQuery
	tk := pluginToolkit(t, recordingPlugins(&queries))
	work := t.TempDir()
	a, err := tk.Synth(t.Context(), FromCdkApp(pluginApp, CdkAppOptions{WorkingDir: work}), allowEmpty)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	wantPluginQuery(t, queries)
	got := sentContext(t, a)
	wantValue(t, got, "good", `{"version": "1.2.3"}`)
	wantValue(t, got, "bad", `{"$providerError": "no build server", "$dontSaveContext": true}`)
	wantPluginContext(t, work)
}
