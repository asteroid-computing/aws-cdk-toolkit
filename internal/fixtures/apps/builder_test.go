// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"os"
	"testing"

	corpus "github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkit"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
	"github.com/aws/aws-cdk-go/awscdk/v2"
	"github.com/aws/jsii-runtime-go"
)

// TestFromBuilder synthesizes fixtures in process with aws-cdk-go, through the toolkit's FromAssemblyBuilder and Toolkit.Synth, and checks the result is the assembly `./walle fixtures synth` wrote.
// It is also the runnable example of an in-process builder: the builder passes on the output directory and context it is given, as a builder must, since the toolkit sets no environment variables.
// It needs Node, so it runs only when SYNTH_FIXTURE_APP is set:
//
//	SYNTH_FIXTURE_APP=1 go test -run FromBuilder
func TestFromBuilder(t *testing.T) {
	if os.Getenv("SYNTH_FIXTURE_APP") == "" {
		t.Skip("set SYNTH_FIXTURE_APP=1 to synthesize the fixture app, which needs Node")
	}
	t.Cleanup(jsii.Close)
	tk, err := toolkit.New(toolkit.Options{Host: &toolkittest.Recorder{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"stack-with-two-buckets", "stages"} {
		build := fixtures[name]
		builder := func(_ context.Context, p toolkit.BuilderProps) (string, error) {
			app := awscdk.NewApp(&awscdk.AppProps{Outdir: jsii.String(p.Outdir), Context: &p.Context, AnalyticsReporting: jsii.Bool(false)})
			build(app)
			return *app.Synth(nil).Directory(), nil
		}
		src := toolkit.FromAssemblyBuilder(builder, toolkit.AssemblyBuilderOptions{
			DisableDefaultEnvironment: true,
			Synth:                     toolkit.AppSynthOptions{DisableVersionReporting: true},
		})
		a, err := tk.Synth(t.Context(), src, toolkit.SynthOptions{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		corpus.CompareAssembly(t, name, a.Dir)
		a.Close()
	}
}
