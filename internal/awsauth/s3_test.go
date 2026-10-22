// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package awsauth

import (
	"os"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func TestAccessForDestination(t *testing.T) {
	f := assumeRoleFake(t, "11111")
	f.RegisterRole("88888", "arn:aws:iam::88888:role/publish", "11111")
	a, p := newAccess(t, nil)
	env := cloudassembly.MakeEnvironment("88888", "eu-west-1")
	d := cloudassembly.AWSDestination{Region: "us-east-2", AssumeRoleARN: "arn:aws:iam::88888:role/publish"}
	tgt, err := a.ForDestination(t.Context(), env, d)
	if err != nil {
		t.Fatal(err)
	}
	if !tgt.AssumedRole || tgt.Environment != cloudassembly.MakeEnvironment("88888", "us-east-2") || tgt.Config.Region != "us-east-2" {
		t.Errorf("target = %+v, want the role assumed in the destination's region", tgt)
	}
	if acc, err := p.CurrentAccount(t.Context(), tgt.Config); err != nil || acc.ID != "88888" {
		t.Errorf("CurrentAccount = %+v, %v, want the role's account", acc, err)
	}

	// The access is shared with every other for the same environment, mode and role.
	if _, err := a.ForDestination(t.Context(), env, d); err != nil {
		t.Fatal(err)
	}
	if n := len(f.AssumedRoles()); n != 1 {
		t.Errorf("assumed the role %d times, want once", n)
	}

	// Without a region, the destination is in the stack's.
	d.Region = ""
	tgt, err = a.ForDestination(t.Context(), env, d)
	if err != nil || tgt.Environment != env {
		t.Errorf("target = %+v, %v, want the stack's environment", tgt, err)
	}
	// Publishing is writing: a stack whose deploy role is the destination's shares its access for writing.
	before := len(f.AssumedRoles())
	s := &cloudassembly.Stack{DisplayName: "Stack", Environment: env, AssumeRoleARN: "arn:aws:iam::88888:role/publish"}
	if _, err := a.ForStack(t.Context(), s, ForWriting); err != nil {
		t.Fatal(err)
	}
	if n := len(f.AssumedRoles()) - before; n != 0 {
		t.Errorf("assumed the role %d times, want once, shared with the destination's access", n)
	}
	if a.Provider() != p {
		t.Error("Provider isn't the access's provider")
	}
}

func TestS3Options(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		want bool
	}{
		{"nothing set", nil, false},
		{"forced", map[string]string{ForcePathStyleEnv: "1"}, true},
		{"forced with false, which is set", map[string]string{ForcePathStyleEnv: "false"}, true},
		{"localhost", map[string]string{"AWS_ENDPOINT_URL_S3": "http://localhost:4566"}, true},
		{"upper-case localhost", map[string]string{"AWS_ENDPOINT_URL": "http://LOCALHOST:4566"}, true},
		{"127.0.0.2", map[string]string{"AWS_ENDPOINT_URL_S3": "http://127.0.0.2:9000"}, true},
		{"::1", map[string]string{"AWS_ENDPOINT_URL": "http://[::1]:4566"}, true},
		{"a host name", map[string]string{"AWS_ENDPOINT_URL_S3": "https://s3.example.com"}, false},
		{"no scheme", map[string]string{"AWS_ENDPOINT_URL_S3": "localhost:4566"}, false},
		{"unparsable", map[string]string{"AWS_ENDPOINT_URL_S3": "http://[::1"}, false},
		{"the S3 variable beats the general one", map[string]string{"AWS_ENDPOINT_URL_S3": "https://s3.example.com", "AWS_ENDPOINT_URL": "http://localhost"}, false},
		{"an empty S3 variable beats the general one, as upstream's ?? keeps it", map[string]string{"AWS_ENDPOINT_URL_S3": "", "AWS_ENDPOINT_URL": "http://localhost"}, false},
		{"the general one when the S3 one is unset", map[string]string{"AWS_ENDPOINT_URL": "http://localhost"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range []string{ForcePathStyleEnv, "AWS_ENDPOINT_URL_S3", "AWS_ENDPOINT_URL"} {
				t.Setenv(k, "")
				os.Unsetenv(k)
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			var o s3.Options
			S3Options(&o)
			if o.UsePathStyle != tc.want {
				t.Errorf("UsePathStyle = %v, want %v", o.UsePathStyle, tc.want)
			}
		})
	}
}
