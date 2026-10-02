package main

import (
	"context"
	"os"
	"testing"

	corpus "github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	toolkitsynth "github.com/asteroid-computing/aws-cdk-toolkit/internal/synth"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
	"github.com/aws/aws-cdk-go/awscdk/v2"
	"github.com/aws/jsii-runtime-go"
)

// TestFromBuilder synthesizes fixtures in process with aws-cdk-go, through the engine of the toolkit's FromAssemblyBuilder, and checks the result is the assembly `./walle fixtures synth` wrote.
// The builder passes on the output directory and context it is given, as a builder must, since the toolkit sets no environment variables.
// It needs Node, so it runs only when SYNTH_FIXTURE_APP is set:
//
//	SYNTH_FIXTURE_APP=1 go test -run FromBuilder
func TestFromBuilder(t *testing.T) {
	if os.Getenv("SYNTH_FIXTURE_APP") == "" {
		t.Skip("set SYNTH_FIXTURE_APP=1 to synthesize the fixture app, which needs Node")
	}
	t.Cleanup(jsii.Close)
	for _, name := range []string{"stack-with-two-buckets", "stages"} {
		build := fixtures[name]
		io := iohelper.New(&toolkittest.Recorder{}, iohost.ActionSynth)
		a, err := toolkitsynth.FromBuilder(t.Context(), io, toolkitsynth.BuilderOptions{
			Build: func(_ context.Context, outdir string, context map[string]any, _ map[string]string) (string, error) {
				app := awscdk.NewApp(&awscdk.AppProps{Outdir: jsii.String(outdir), Context: &context, AnalyticsReporting: jsii.Bool(false)})
				build(app)
				return *app.Synth(nil).Directory(), nil
			},
			Synth: toolkitsynth.SynthOptions{DisableVersionReporting: true},
		})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		corpus.CompareAssembly(t, name, a.Dir)
		a.Close()
	}
}
