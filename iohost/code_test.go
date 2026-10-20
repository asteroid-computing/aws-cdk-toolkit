// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package iohost_test

import (
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// payload stands in for a ported payload type.
type payload struct{ Stack string }

var testCode = iohost.Code[payload]{ID: "CDK_TOOLKIT_I5100", Level: iohost.LevelInfo, Description: "Stack deploy progress"}

func TestCodeIsAndData(t *testing.T) {
	msg := testCode.Msg("deploying", payload{Stack: "MyStack"})
	if msg.Code != testCode.ID || msg.Level != iohost.LevelInfo || msg.Text != "deploying" {
		t.Errorf("Msg = %+v, want the code's ID and level and the text", msg)
	}
	if !testCode.Is(msg) {
		t.Error("Is(own message) = false, want true")
	}
	got, ok := testCode.Data(msg)
	if !ok || got.Stack != "MyStack" {
		t.Errorf("Data = %+v, %v, want the payload, true", got, ok)
	}

	other := iohost.Message{Code: "CDK_TOOLKIT_I5101", Data: payload{Stack: "MyStack"}}
	if testCode.Is(other) {
		t.Error("Is(message with another code) = true, want false")
	}
	if _, ok := testCode.Data(other); ok {
		t.Error("Data(message with another code) ok = true, want false")
	}

	wrongType := iohost.Message{Code: testCode.ID, Data: "not a payload"}
	if _, ok := testCode.Data(wrongType); ok {
		t.Error("Data(message with a payload of another type) ok = true, want false")
	}
}

func TestConfirmCodeDefaultsToYes(t *testing.T) {
	req := iohost.ToolkitI5060.Req("deploy these changes?", iohost.DeployConfirmationRequest{})
	if req.Default != true {
		t.Errorf("Default = %v, want true", req.Default)
	}
	if req.Code != "CDK_TOOLKIT_I5060" || req.Level != iohost.LevelInfo || !iohost.ToolkitI5060.Is(req.Message) {
		t.Errorf("Req = %+v, want the code's ID and level", req)
	}
}

func TestQuestionCodeCarriesItsDefault(t *testing.T) {
	req := iohost.SDKI1100.Req("MFA token for arn:aws:iam::123456789012:mfa/me", iohost.MFATokenRequest{DeviceARN: "arn:aws:iam::123456789012:mfa/me"}, "")
	if req.Default != "" {
		t.Errorf("Default = %#v, want the given default", req.Default)
	}
	if !iohost.SDKI1100.Is(req.Message) {
		t.Error("Is(own request) = false, want true")
	}
}

// TestGeneratedCodes spot-checks the generated registry; ./walle check verifies the whole file against upstream.
func TestGeneratedCodes(t *testing.T) {
	tests := []struct {
		id   string
		code interface{ Is(iohost.Message) bool }
	}{
		{"CDK_TOOLKIT_W0100", iohost.ToolkitW0100},
		{"CDK_TOOLKIT_I5502", iohost.ToolkitI5502},
		{"CDK_TOOLKIT_I4592", iohost.ToolkitI4592},
		{"CDK_ASSEMBLY_E9999", iohost.AssemblyE9999},
		{"CDK_SDK_I1100", iohost.SDKI1100},
	}
	for _, tt := range tests {
		if !tt.code.Is(iohost.Message{Code: tt.id}) {
			t.Errorf("code for %s does not match its own ID", tt.id)
		}
	}
	if iohost.ToolkitI4592.Level != iohost.LevelResult {
		t.Errorf("ToolkitI4592.Level = %v, want result", iohost.ToolkitI4592.Level)
	}
}
