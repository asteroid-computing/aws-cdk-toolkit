// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package deploy

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
)

// contextsOf returns the sources and messages of the contexts of the diagnosis err carries, by problem, as "source: message | message".
func contextsOf(t *testing.T, err error) []string {
	t.Helper()
	ce, ok := errors.AsType[*cdkerr.Error](err)
	if !ok || ce.Diagnosis == nil {
		t.Fatalf("error = %v, want a diagnosed deployment error", err)
	}
	var out []string
	for _, p := range ce.Diagnosis.Problems {
		for _, c := range p.AdditionalContext {
			out = append(out, p.LogicalID+" "+c.Source+": "+strings.Join(c.Messages, " | "))
		}
	}
	return out
}

// failsWith answers DescribeStackEvents with a CREATE_FAILED event for the resource, as CloudFormation reports a resource that fails a change set's execution, which the model doesn't, and returns the event's time.
func failsWith(e *env, logicalID, resourceType, physicalID string) time.Time {
	at := time.Now().Truncate(time.Second).Add(time.Second)
	e.f.Handle("DescribeStackEvents", func(c awsfake.Call) awsfake.Response {
		event := types.StackEvent{StackId: aws.String(c.Params.Get("StackName")), StackName: aws.String("freshstack"), EventId: aws.String("failed"), LogicalResourceId: aws.String(logicalID), PhysicalResourceId: aws.String(physicalID), ResourceType: aws.String(resourceType), ResourceStatus: types.ResourceStatusCreateFailed, ResourceStatusReason: aws.String("Resource handler returned message: failed"), Timestamp: aws.Time(at)}
		return awsfake.Response{Status: http.StatusOK, Body: awsfake.QueryResponse("DescribeStackEvents", &cloudformation.DescribeStackEventsOutput{StackEvents: []types.StackEvent{event}})}
	})
	return at
}

func TestDeployInvestigatesFailures(t *testing.T) {
	run(t, "a failed ECS service is looked into", func(t *testing.T, e *env) {
		e.f.On("DescribeServices", `{"services": [{"serviceName": "the-service", "taskDefinition": "arn:aws:ecs:bermuda-triangle-1337:123456789:task-definition/app:1", "events": [{"message": "(service the-service) failed to launch a task."}]}]}`)
		e.f.On("ListTasks", `{"taskArns": []}`)
		e.f.On("DescribeTaskDefinition", `{"taskDefinition": {"containerDefinitions": [{"name": "app", "logConfiguration": {"logDriver": "awslogs", "options": {"awslogs-group": "/ecs/app"}}}]}}`)
		e.f.On("FilterLogEvents", `{"events": [{"message": "exec format error"}]}`)
		failed := failsWith(e, "Service", "AWS::ECS::Service", "arn:aws:ecs:bermuda-triangle-1337:123456789:service/the-cluster/the-service")
		stack := writeStack(t, "freshstack", `{"Resources": {"Service": {"Type": "AWS::ECS::Service", "Properties": {"Fail": true}}}}`, "")
		_, err := e.deploy(t, options{stack: stack, rollback: RollbackDisabled, exploration: func(context.Context) (aws.Config, error) { return e.f.ConfigFor("bermuda-triangle-1337"), nil }})
		want := []string{"Service ECS Stopped Tasks: (service the-service) failed to launch a task.", "Service CloudWatch Logs: /ecs/app (container: app): exec format error"}
		if got := contextsOf(t, err); !slices.Equal(got, want) {
			t.Errorf("contexts = %q, want %q", got, want)
		}
		// The logs are read around the failure's time, which the deployment's events give.
		var window struct {
			StartTime int64 `json:"startTime"`
			EndTime   int64 `json:"endTime"`
		}
		if err := json.Unmarshal([]byte(e.f.CallsTo("FilterLogEvents")[0].Body), &window); err != nil {
			t.Fatal(err)
		}
		if start, end := failed.Add(-30*time.Minute).UnixMilli(), failed.Add(2*time.Minute).UnixMilli(); window.StartTime != start || window.EndTime != end {
			t.Errorf("logs read from %d to %d, want %d to %d", window.StartTime, window.EndTime, start, end)
		}
	})
	run(t, "a failed custom resource's function logs are looked into", func(t *testing.T, e *env) {
		e.f.On("FilterLogEvents", `{"events": [{"message": "2026-06-19T18:25:11.112Z\treq-1\tERROR\tAccessDenied: not allowed"}]}`)
		failsWith(e, "Logger", "Custom::Logger", "logger-1")
		stack := writeStack(t, "freshstack", `{"Resources": {"Logger": {"Type": "Custom::Logger", "Properties": {"ServiceToken": "arn:aws:lambda:bermuda-triangle-1337:123456789:function:logger", "Fail": true}}}}`, "")
		_, err := e.deploy(t, options{stack: stack, exploration: func(context.Context) (aws.Config, error) { return e.f.ConfigFor("bermuda-triangle-1337"), nil }})
		want := []string{"Logger Custom Resource Lambda Logs: Logs from /aws/lambda/logger: | ERROR AccessDenied: not allowed"}
		if got := contextsOf(t, err); !slices.Equal(got, want) {
			t.Errorf("contexts = %q, want %q", got, want)
		}
	})
	run(t, "a failed function's denied calls are found in CloudTrail", func(t *testing.T, e *env) {
		// The function is a principal only by its failure event, since the stack holds nothing once it has rolled back.
		event := `{"eventTime": "2026-06-19T11:59:00Z", "eventSource": "s3.amazonaws.com", "eventName": "CreateBucket", "errorCode": "AccessDenied", "errorMessage": "denied", "userIdentity": {"arn": "arn:aws:sts::123456789:assumed-role/some-role/freshstack-Fn-abc123"}}`
		body, err := json.Marshal(map[string]any{"Events": []any{map[string]any{"CloudTrailEvent": event}}})
		if err != nil {
			t.Fatal(err)
		}
		e.f.Handle("LookupEvents", func(awsfake.Call) awsfake.Response {
			return awsfake.Response{Status: http.StatusOK, Body: string(body)}
		})
		failsWith(e, "Fn", "AWS::Lambda::Function", "freshstack-Fn-abc123")
		stack := writeStack(t, "freshstack", `{"Resources": {"Fn": {"Type": "AWS::Lambda::Function", "Properties": {"Fail": true}}}}`, "")
		_, err = e.deploy(t, options{stack: stack, exploration: func(context.Context) (aws.Config, error) { return e.f.ConfigFor("bermuda-triangle-1337"), nil }})
		want := []string{"Fn CloudTrail Errors: AccessDenied on s3.amazonaws.com:CreateBucket — denied"}
		if got := contextsOf(t, err); !slices.Equal(got, want) {
			t.Errorf("contexts = %q, want %q", got, want)
		}
	})
	run(t, "without exploration access, nothing is looked into", func(t *testing.T, e *env) {
		failsWith(e, "Service", "AWS::ECS::Service", "arn:aws:ecs:bermuda-triangle-1337:123456789:service/the-cluster/the-service")
		stack := writeStack(t, "freshstack", `{"Resources": {"Service": {"Type": "AWS::ECS::Service", "Properties": {"Fail": true}}}}`, "")
		_, err := e.deploy(t, options{stack: stack, rollback: RollbackDisabled})
		if got := contextsOf(t, err); len(got) != 0 {
			t.Errorf("contexts = %q, want none", got)
		}
	})
}
