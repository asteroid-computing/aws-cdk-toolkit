// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package synth

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
)

// TestFromAppFixtureApp synthesizes fixtures with the fixture app in internal/fixtures/apps, run as a CDK app, and checks the result is the assembly `./walle fixtures synth` wrote.
// It needs Node and takes minutes, so it runs only when SYNTH_FIXTURE_APP is set:
//
//	SYNTH_FIXTURE_APP=1 go test ./internal/synth -run FixtureApp
func TestFromAppFixtureApp(t *testing.T) {
	if os.Getenv("SYNTH_FIXTURE_APP") == "" {
		t.Skip("set SYNTH_FIXTURE_APP=1 to synthesize the fixture app, which needs Node")
	}
	apps, err := filepath.Abs("../fixtures/apps")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"stack-with-two-buckets", "stages"} {
		io, _ := newHelper()
		a, err := FromApp(t.Context(), io, AppOptions{
			App:        "go run . " + name,
			WorkingDir: apps,
			Outdir:     filepath.Join(t.TempDir(), "cdk.out"),
			Synth:      SynthOptions{DisableVersionReporting: true},
		})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		fixtures.CompareAssembly(t, name, a.Dir)
		a.Close()
	}
}
