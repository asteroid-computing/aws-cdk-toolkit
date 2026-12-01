// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package awsfake

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
)

func TestGetFunctionConfiguration(t *testing.T) {
	f := New(t)
	f.On("GetFunctionConfiguration", `{"FunctionName": "my-fn", "LoggingConfig": {"LogGroup": "/custom/group"}}`)
	client := lambda.NewFromConfig(f.ConfigFor("us-east-1"))

	for _, name := range []string{"my-fn", "arn:aws:lambda:us-east-1:123456789012:function:my-fn"} {
		out, err := client.GetFunctionConfiguration(t.Context(), &lambda.GetFunctionConfigurationInput{FunctionName: aws.String(name)})
		if err != nil {
			t.Fatal(err)
		}
		if out.LoggingConfig == nil || aws.ToString(out.LoggingConfig.LogGroup) != "/custom/group" {
			t.Errorf("LoggingConfig = %+v, want the log group answered", out.LoggingConfig)
		}
	}
	calls := f.CallsTo("GetFunctionConfiguration")
	if len(calls) != 2 {
		t.Fatalf("calls = %+v, want two GetFunctionConfiguration", f.Calls())
	}
	WantParams(t, calls[0], map[string]string{"FunctionName": "my-fn"})
	WantParams(t, calls[1], map[string]string{"FunctionName": "arn:aws:lambda:us-east-1:123456789012:function:my-fn"})
}

func TestLambdaRoutes(t *testing.T) {
	f := New(t)
	for _, op := range []string{"GetFunction", "UpdateFunctionCode", "UpdateFunctionConfiguration", "PublishVersion", "UpdateAlias", "Invoke"} {
		f.On(op, `{}`)
	}
	client := lambda.NewFromConfig(f.ConfigFor("us-east-1"))
	ctx := t.Context()
	name := aws.String("arn:aws:lambda:us-east-1:123456789012:function:my-fn")
	steps := []struct {
		op   string
		call func() error
	}{
		{"GetFunction", func() error {
			_, err := client.GetFunction(ctx, &lambda.GetFunctionInput{FunctionName: name})
			return err
		}},
		{"UpdateFunctionCode", func() error {
			_, err := client.UpdateFunctionCode(ctx, &lambda.UpdateFunctionCodeInput{FunctionName: name, S3Key: aws.String("k")})
			return err
		}},
		{"UpdateFunctionConfiguration", func() error {
			_, err := client.UpdateFunctionConfiguration(ctx, &lambda.UpdateFunctionConfigurationInput{FunctionName: name, Description: aws.String("d")})
			return err
		}},
		{"PublishVersion", func() error {
			_, err := client.PublishVersion(ctx, &lambda.PublishVersionInput{FunctionName: name})
			return err
		}},
		{"UpdateAlias", func() error {
			_, err := client.UpdateAlias(ctx, &lambda.UpdateAliasInput{FunctionName: name, Name: aws.String("live"), FunctionVersion: aws.String("2")})
			return err
		}},
		{"Invoke", func() error {
			_, err := client.Invoke(ctx, &lambda.InvokeInput{FunctionName: name, Payload: []byte(`{"a":1}`)})
			return err
		}},
	}
	for _, s := range steps {
		if err := s.call(); err != nil {
			t.Fatalf("%s: %v", s.op, err)
		}
		calls := f.CallsTo(s.op)
		if len(calls) != 1 {
			t.Fatalf("calls = %+v, want one %s", f.Calls(), s.op)
		}
		WantParams(t, calls[0], map[string]string{"FunctionName": *name})
	}
	WantParams(t, f.CallsTo("UpdateAlias")[0], map[string]string{"Name": "live"})
	if got := f.CallsTo("Invoke")[0].Body; got != `{"a":1}` {
		t.Errorf("Invoke body = %q, want the payload", got)
	}
}
