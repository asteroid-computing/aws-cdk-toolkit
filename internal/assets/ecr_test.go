// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package assets

import (
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
)

// These port the obtainEcrCredentials cases of upstream's private/docker-credentials.test.ts, and the token cases of the docker credential helper's tests, which decode the token alike.

func encode(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestECRCredentials(t *testing.T) {
	for _, tc := range []struct {
		name, body          string
		user, pass, wantErr string
	}{
		{name: "returns the credentials", body: authorization(encode("myFoo:myBar"), "https://proxy.com/"), user: "myFoo", pass: "myBar"},
		{name: "drops anything after a second colon", body: authorization(encode("myFoo:myBar:more"), "https://proxy.com/"), user: "myFoo", pass: "myBar"},
		{name: "no authorization data", body: `{"authorizationData": []}`, wantErr: "No authorization data received from ECR"},
		{name: "not base64", body: authorization("notabase64encodedstring", "x"), wantErr: "unexpected ECR authData format"},
		{name: "invalid after the login", body: authorization(encode("myFoo:myBar")+"!", "x"), wantErr: "unexpected ECR authData format"},
		{name: "no colon", body: authorization(encode("myFoomyBar"), "x"), wantErr: "unexpected ECR authData format"},
		{name: "no user", body: authorization(encode(":myBar"), "x"), wantErr: "unexpected ECR authData format"},
		{name: "no secret", body: authorization(encode("myFoo:"), "x"), wantErr: "unexpected ECR authData format"},
		{name: "no token", body: `{"authorizationData": [{}]}`, wantErr: "unexpected ECR authData format"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.f.On("GetAuthorizationToken", tc.body)
			client := ecr.NewFromConfig(e.f.ConfigFor(region))
			var msgs []sent
			got, err := ecrCredentials(t.Context(), client, func(t iohost.AssetEventType, text string) error {
				msgs = append(msgs, sent{t, text})
				return nil
			})
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Errorf("error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != (ecrLogin{username: tc.user, password: tc.pass, endpoint: "https://proxy.com/"}) {
				t.Errorf("ecrCredentials = %+v, %v", got, err)
			}
			if len(msgs) != 1 || msgs[0] != (sent{iohost.AssetEventDebug, "Fetching ECR authorization token"}) {
				t.Errorf("messages = %v", msgs)
			}
		})
	}
}

// From upstream's "throws if ECR errors"; a failure to send the message stops before ECR is asked.
func TestECRCredentialsErrors(t *testing.T) {
	e := newEnv(t)
	e.f.OnError("GetAuthorizationToken", http.StatusInternalServerError, `{"__type": "ServerException", "message": "uhoh"}`)
	client := ecr.NewFromConfig(e.f.ConfigFor(region))
	ok := func(iohost.AssetEventType, string) error { return nil }
	if _, err := ecrCredentials(t.Context(), client, ok); err == nil || !strings.Contains(err.Error(), "uhoh") {
		t.Errorf("error = %v, want ECR's", err)
	}
	stop := errors.New("stop")
	before := len(e.f.Calls())
	if _, err := ecrCredentials(t.Context(), client, func(iohost.AssetEventType, string) error { return stop }); err != stop {
		t.Errorf("error = %v, want the emitter's", err)
	}
	if len(e.f.Calls()) != before {
		t.Error("ECR was asked after the message couldn't be sent")
	}
}

// TestDecodeToken pins the strict decoding, an approved divergence that the docker credential helper shares (H.3, #64).
func TestDecodeToken(t *testing.T) {
	if got, err := decodeToken("bXlGb286bXlCYXI="); err != nil || string(got) != "myFoo:myBar" {
		t.Errorf("decodeToken(valid) = %q, %v, want %q", got, err, "myFoo:myBar")
	}
	if _, err := decodeToken("bXlGb286bXlCYXI=!"); err == nil {
		t.Error("decodeToken(invalid after the login) error = nil, want one")
	}
}

func TestImageExists(t *testing.T) {
	e := newEnv(t)
	client := ecr.NewFromConfig(e.f.ConfigFor(region))
	e.f.On("DescribeImages", `{}`)
	if ok, err := imageExists(t.Context(), client, "repo", "tag"); !ok || err != nil {
		t.Errorf("imageExists = %v, %v, want true", ok, err)
	}
	e.f.OnError("DescribeImages", http.StatusBadRequest, notFoundBody)
	if ok, err := imageExists(t.Context(), client, "repo", "tag"); ok || err != nil {
		t.Errorf("imageExists = %v, %v, want false", ok, err)
	}
	e.f.OnError("DescribeImages", http.StatusBadRequest, `{"__type": "RepositoryNotFoundException", "message": "gone"}`)
	if ok, err := imageExists(t.Context(), client, "repo", "tag"); ok || err == nil {
		t.Errorf("imageExists = %v, %v, want an error", ok, err)
	}
}
