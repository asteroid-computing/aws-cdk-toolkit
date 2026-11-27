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
