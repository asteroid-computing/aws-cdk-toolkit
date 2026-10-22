// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package toolkittest_test

import (
	"errors"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

func TestRecorder(t *testing.T) {
	r := &toolkittest.Recorder{Responses: map[string]any{"CDK_TOOLKIT_I5060": false}}
	ctx := t.Context()

	if err := r.Notify(ctx, iohost.Message{Code: "CDK_TOOLKIT_I5100", Text: "deploying"}); err != nil {
		t.Fatal(err)
	}
	canned, err := r.Request(ctx, iohost.ToolkitI5060.Req("deploy?", iohost.DeployConfirmationRequest{}))
	if err != nil || canned != false {
		t.Errorf("Request with a canned response = %v, %v, want false", canned, err)
	}
	def, err := r.Request(ctx, iohost.SDKI1100.Req("MFA token:", iohost.MFATokenRequest{}, ""))
	if err != nil || def != nil {
		t.Errorf("Request without a canned response = %v, %v, want nil (the default)", def, err)
	}

	if got := len(r.Messages()); got != 3 {
		t.Errorf("Messages() has %d entries, want 3 (requests included)", got)
	}
	if got := len(r.Requests()); got != 2 {
		t.Errorf("Requests() has %d entries, want 2", got)
	}
	if got := r.WithCode("CDK_TOOLKIT_I5100"); len(got) != 1 || got[0].Text != "deploying" {
		t.Errorf("WithCode(I5100) = %+v, want the one deploy message", got)
	}
}

func TestRecorderErr(t *testing.T) {
	failure := errors.New("host failed")
	r := &toolkittest.Recorder{Err: failure}
	if err := r.Notify(t.Context(), iohost.Message{}); !errors.Is(err, failure) {
		t.Errorf("Notify error = %v, want %v", err, failure)
	}
	if _, err := r.Request(t.Context(), iohost.Request{Default: true}); !errors.Is(err, failure) {
		t.Errorf("Request error = %v, want %v", err, failure)
	}
	if got := len(r.Messages()); got != 2 {
		t.Errorf("a failing Recorder recorded %d messages, want 2", got)
	}
}
