// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
)

type modePlugin struct{ got []Mode }

func (*modePlugin) Name() string                                     { return "mode" }
func (*modePlugin) Available(context.Context) (bool, error)          { return true, nil }
func (*modePlugin) CanProvide(context.Context, string) (bool, error) { return true, nil }
func (m *modePlugin) Credentials(_ context.Context, _ string, mode Mode) (aws.CredentialsProvider, error) {
	m.got = append(m.got, mode)
	return nil, nil
}

func TestPluginAdapter(t *testing.T) {
	m := &modePlugin{}
	adapted := adaptPlugins([]CredentialPlugin{m})
	if len(adapted) != 1 || adapted[0].Name() != "mode" {
		t.Fatalf("adapted = %v", adapted)
	}
	adapted[0].Credentials(t.Context(), "1", awsauth.ForReading)
	adapted[0].Credentials(t.Context(), "1", awsauth.ForWriting)
	if len(m.got) != 2 || m.got[0] != ForReading || m.got[1] != ForWriting {
		t.Errorf("modes = %v, want ForReading then ForWriting", m.got)
	}
}
