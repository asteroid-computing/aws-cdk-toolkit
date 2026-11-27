// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package diagnose

import (
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// The pure helpers' tests from upstream's resource-investigation.test.ts that the resource investigations use.

func TestParseECSService(t *testing.T) {
	for _, tt := range []struct {
		name, physicalID, cluster, service string
	}{
		{"long-format service ARN", "arn:aws:ecs:us-east-1:123456789012:service/my-cluster/my-service", "my-cluster", "my-service"},
		{"cluster/service path", "my-cluster/my-service", "my-cluster", "my-service"},
		{"bare service name", "my-service", "", "my-service"},
		{"unrecognized multi-segment string", "a/b/c", "", ""},
		{"other partitions", "arn:aws-cn:ecs:cn-north-1:123456789012:service/my-cluster/my-service", "my-cluster", "my-service"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if cluster, service := parseECSService(tt.physicalID); cluster != tt.cluster || service != tt.service {
				t.Errorf("parseECSService(%q) = %q, %q, want %q, %q", tt.physicalID, cluster, service, tt.cluster, tt.service)
			}
		})
	}
}

func TestServiceTokenReference(t *testing.T) {
	for _, tt := range []struct {
		name, token, want string
	}{
		{"Fn::GetAtt", `{"Fn::GetAtt": ["MyFn", "Arn"]}`, "MyFn"},
		{"Ref", `{"Ref": "MyFn"}`, "MyFn"},
		{"literal string", `"arn:aws:lambda:us-east-1:123456789012:function:my-fn"`, ""},
		{"unrecognized object", `{"Fn::Sub": "x"}`, ""},
		{"Fn::GetAtt in its string form", `{"Fn::GetAtt": "ProviderFn.Arn"}`, "ProviderFn"},
		{"empty Fn::GetAtt", `{"Fn::GetAtt": []}`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v, err := cfntemplate.ParseJSON([]byte(tt.token))
			if err != nil {
				t.Fatal(err)
			}
			if got := serviceTokenReference(v); got != tt.want {
				t.Errorf("serviceTokenReference(%s) = %q, want %q", tt.token, got, tt.want)
			}
		})
	}
}

func TestFunctionName(t *testing.T) {
	for _, tt := range []struct {
		name, in, want string
	}{
		{"function ARN", "arn:aws:lambda:us-east-1:123456789012:function:my-fn", "my-fn"},
		{"function ARN with version suffix", "arn:aws:lambda:us-east-1:123456789012:function:my-fn:42", "my-fn"},
		{"other partitions", "arn:aws-cn:lambda:cn-north-1:123456789012:function:my-fn", "my-fn"},
		{"bare function name", "my-fn", "my-fn"},
		{"non-lambda ARN", "arn:aws:sns:us-east-1:123456789012:my-topic", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := functionName(tt.in); got != tt.want {
				t.Errorf("functionName(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestLogStreamFromReason(t *testing.T) {
	for _, tt := range []struct {
		name, reason, want string
	}{
		{"cfn-response stream", "See the details in CloudWatch Log Stream: 2026/06/15/[$LATEST]abc123", "2026/06/15/[$LATEST]abc123"},
		{"no stream", "Some other failure reason", ""},
		{"no message", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := logStreamFromReason(tt.reason); got != tt.want {
				t.Errorf("logStreamFromReason(%q) = %q, want %q", tt.reason, got, tt.want)
			}
		})
	}
	if got := logStreamFromPhysicalID("2026/06/15/[$LATEST]abc123"); got != "2026/06/15/[$LATEST]abc123" {
		t.Errorf("logStreamFromPhysicalID of a stream = %q, want it", got)
	}
	if got := logStreamFromPhysicalID("my-resource"); got != "" {
		t.Errorf("logStreamFromPhysicalID of another ID = %q, want none", got)
	}
}

func TestConsoleURLs(t *testing.T) {
	if got, want := cloudWatchLogsURL("us-east-1", "/aws/lambda/my fn"), "https://us-east-1.console.aws.amazon.com/cloudwatch/home?region=us-east-1#logsV2:log-groups/log-group/$252Faws$252Flambda$252Fmy$2520fn"; got != want {
		t.Errorf("cloudWatchLogsURL = %q, want %q", got, want)
	}
	if got, want := encodeURIComponent("a-_.!~*'()b c/é"), "a-_.!~*'()b%20c%2F%C3%A9"; got != want {
		t.Errorf("encodeURIComponent = %q, want %q", got, want)
	}
	if got, want := ecsStoppedTasksURL("eu-west-1", "my-cluster", "my-service"), "https://eu-west-1.console.aws.amazon.com/ecs/v2/clusters/my-cluster/services/my-service/tasks?status=STOPPED&region=eu-west-1"; got != want {
		t.Errorf("ecsStoppedTasksURL = %q, want %q", got, want)
	}
}
