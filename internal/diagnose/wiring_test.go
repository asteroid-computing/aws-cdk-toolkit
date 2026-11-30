// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package diagnose_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/diagnose"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/stackevents"
)

// The CloudTrail investigation wiring tests of upstream's stack-diagnoser.test.ts.

const wiringStackARN = "arn:aws:cloudformation:us-east-1:123456789012:stack/MyStack/abc"

// trailAnswers answers ListStackResources with the resources and LookupEvents with the CloudTrail events.
func (e *env) trailAnswers(t *testing.T, resources []types.StackResourceSummary, events ...map[string]any) {
	t.Helper()
	e.f.On("ListStackResources", awsfake.QueryResponse("ListStackResources", &cloudformation.ListStackResourcesOutput{StackResourceSummaries: resources}))
	var list []any
	for _, ev := range events {
		b, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		list = append(list, map[string]any{"CloudTrailEvent": string(b)})
	}
	b, err := json.Marshal(map[string]any{"Events": list})
	if err != nil {
		t.Fatal(err)
	}
	e.f.Handle("LookupEvents", func(awsfake.Call) awsfake.Response { return awsfake.Response{Status: http.StatusOK, Body: string(b)} })
}

// failedHandler is upstream's makeErrors: the function CrHandler failed an hour ago.
func failedHandler() []stackevents.ResourceError {
	return []stackevents.ResourceError{{StackARN: wiringStackARN, LogicalID: "CrHandler", PhysicalID: "MyStack-CrHandler-abc123def456", ResourceType: "AWS::Lambda::Function", Message: "Handler error", Timestamp: time.Now().Add(-time.Hour)}}
}

// trailContext returns the CloudTrail Errors context of the diagnosis' first problem, or nil.
func trailContext(t *testing.T, d diagnose.Diagnosis) *cdkerr.DiagnosticContext {
	t.Helper()
	p := wantProblem(t, d, cdkerr.ProblemSourceDeployment)
	for i, c := range p.Problems[0].AdditionalContext {
		if c.Source == "CloudTrail Errors" {
			return &p.Problems[0].AdditionalContext[i]
		}
	}
	return nil
}

func TestCloudTrailWiring(t *testing.T) {
	t.Run("attaches correlated CloudTrail errors to the failed resource on any path", func(t *testing.T) {
		e := newEnv(t)
		e.trailAnswers(t, []types.StackResourceSummary{{LogicalResourceId: aws.String("CrHandler"), ResourceType: aws.String("AWS::Lambda::Function"), PhysicalResourceId: aws.String("MyStack-CrHandler-abc123def456"), ResourceStatus: types.ResourceStatusCreateFailed, LastUpdatedTimestamp: aws.Time(time.Now())}}, map[string]any{
			"eventTime":    "2026-06-19T11:59:00Z",
			"eventSource":  "s3.amazonaws.com",
			"eventName":    "CreateBucket",
			"errorCode":    "AccessDenied",
			"errorMessage": "not authorized to perform: s3:CreateBucket",
			"userIdentity": map[string]any{"arn": "arn:aws:sts::123456789012:assumed-role/some-role/MyStack-CrHandler-abc123def456"},
		})
		c := trailContext(t, e.diagnoser(e.exploring).FromErrors(t.Context(), failedHandler(), updateFailed, diagnose.ErrorsOptions{}))
		if c == nil || !regexp.MustCompile(`AccessDenied on s3\.amazonaws\.com:CreateBucket`).MatchString(c.Messages[0]) {
			t.Errorf("CloudTrail context = %+v, want the denied call", c)
		}
	})
	t.Run("correlates via roles seen in the operation's stack events, even if no longer in the stack", func(t *testing.T) {
		e := newEnv(t)
		// The role was rolled back, so the stack no longer holds it.
		e.trailAnswers(t, nil, map[string]any{
			"eventTime":   "2026-06-19T11:59:00Z",
			"eventSource": "ec2.amazonaws.com",
			"eventName":   "CreateNetworkInterface",
			"errorCode":   "Client.UnauthorizedOperation",
			"userIdentity": map[string]any{
				"arn":            "arn:aws:sts::123456789012:assumed-role/MyStack-NewRole-abc123def456/awslambda_1_2",
				"sessionContext": map[string]any{"sessionIssuer": map[string]any{"arn": "arn:aws:iam::123456789012:role/MyStack-NewRole-abc123def456"}},
			},
		})
		principals := []stackevents.OperationPrincipal{
			{StackARN: wiringStackARN, LogicalID: "CrHandler", ResourceType: "AWS::Lambda::Function", PhysicalID: "MyStack-CrHandler-abc123def456"},
			{StackARN: wiringStackARN, LogicalID: "NewRole", ResourceType: "AWS::IAM::Role", PhysicalID: "MyStack-NewRole-abc123def456"},
		}
		stack := updateFailed
		stack.StackStatus = types.StackStatusUpdateRollbackComplete
		c := trailContext(t, e.diagnoser(e.exploring).FromErrors(t.Context(), failedHandler(), stack, diagnose.ErrorsOptions{Principals: principals}))
		if c == nil || !regexp.MustCompile(`^NewRole \(AWS::IAM::Role\): Client\.UnauthorizedOperation`).MatchString(c.Messages[0]) {
			t.Errorf("CloudTrail context = %+v, want the rolled-back role's call, labelled with it", c)
		}
	})
	t.Run("does not run the investigation without an exploration SDK", func(t *testing.T) {
		e := newEnv(t)
		wantProblem(t, e.diagnoser().FromErrors(t.Context(), failedHandler(), updateFailed, diagnose.ErrorsOptions{}), cdkerr.ProblemSourceDeployment)
		if n := len(e.f.CallsTo("LookupEvents")); n != 0 {
			t.Errorf("LookupEvents called %d times, want none", n)
		}
	})
	t.Run("the resource investigations and the sweep share one exploration", func(t *testing.T) {
		e := newEnv(t)
		e.f.On("DescribeServices", `{"services": []}`)
		e.trailAnswers(t, nil, map[string]any{"eventTime": "2026-06-19T11:59:00Z", "eventSource": "s3.amazonaws.com", "eventName": "CreateBucket", "errorCode": "AccessDenied", "userIdentity": map[string]any{"arn": "arn:aws:sts::123456789012:assumed-role/MyStack-Role-abc123/session"}})
		calls := 0
		counting := func(o *diagnose.Options) {
			o.Exploration = func(context.Context) (aws.Config, error) { calls++; return e.f.ConfigFor("us-east-1"), nil }
		}
		errs := []stackevents.ResourceError{{StackARN: wiringStackARN, LogicalID: "Service", ResourceType: "AWS::ECS::Service", PhysicalID: "my-cluster/my-service", Message: "failed", Timestamp: time.Now().Add(-time.Hour)}}
		principals := []stackevents.OperationPrincipal{{StackARN: wiringStackARN, LogicalID: "Role", ResourceType: "AWS::IAM::Role", PhysicalID: "MyStack-Role-abc123"}}
		p := wantProblem(t, e.diagnoser(counting).FromErrors(t.Context(), errs, updateFailed, diagnose.ErrorsOptions{RollbackEnabled: true, Principals: principals}), cdkerr.ProblemSourceDeployment)
		var got []string
		for _, c := range p.Problems[0].AdditionalContext {
			got = append(got, c.Source)
		}
		if want := []string{"ECS Service", "CloudTrail Errors"}; !slices.Equal(got, want) || calls != 1 {
			t.Errorf("context sources = %q after %d explorations, want %q after one", got, calls, want)
		}
	})
	t.Run("a cancellation during the sweep fails the diagnosis with the context's error, and nothing more is read", func(t *testing.T) {
		e := newEnv(t)
		e.f.On("ListStackResources", awsfake.QueryResponse("ListStackResources", &cloudformation.ListStackResourcesOutput{StackResourceSummaries: []types.StackResourceSummary{{LogicalResourceId: aws.String("CrHandler"), ResourceType: aws.String("AWS::Lambda::Function"), PhysicalResourceId: aws.String("MyStack-CrHandler-abc123def456")}}}))
		ctx, cancel := context.WithCancel(t.Context())
		e.f.Handle("LookupEvents", func(awsfake.Call) awsfake.Response {
			cancel()
			return awsfake.Response{Status: http.StatusOK, Body: `{"Events": []}`}
		})
		// A recent failure, whose sweep a delivery probe would follow.
		errs := failedHandler()
		errs[0].Timestamp = time.Now()
		d := e.diagnoser(e.exploring).FromErrors(ctx, errs, updateFailed, diagnose.ErrorsOptions{})
		if d.Kind != diagnose.ErrorDiagnosing || !errors.Is(d.Err(), context.Canceled) {
			t.Errorf("diagnosis = %+v, want an error diagnosing that is the cancellation", d)
		}
		if n := len(e.f.CallsTo("LookupEvents")); n != 1 {
			t.Errorf("LookupEvents called %d times, want the sweep's one call", n)
		}
	})
	t.Run("adds each finding to its resource's problem by stack and logical ID, and the rest, with the notes, to the first", func(t *testing.T) {
		// Both problems are a function named Fn, in two stacks; StackA's role isn't a problem, so its finding follows the first problem's own.
		const stackA, stackB = "arn:aws:cloudformation:us-east-1:123456789012:stack/StackA/a", "arn:aws:cloudformation:us-east-1:123456789012:stack/StackB/b"
		e := newEnv(t)
		e.f.Handle("ListStackResources", func(awsfake.Call) awsfake.Response {
			return awsfake.Response{Status: http.StatusOK, Body: awsfake.QueryResponse("ListStackResources", &cloudformation.ListStackResourcesOutput{})}
		})
		event := func(eventTime, eventName, callerARN string) map[string]any {
			return map[string]any{"CloudTrailEvent": map[string]any{"eventTime": eventTime, "eventSource": "s3.amazonaws.com", "eventName": eventName, "errorCode": "AccessDenied", "userIdentity": map[string]any{"arn": callerARN}}}
		}
		sweep := []any{event("2026-06-19T11:59:00Z", "PutObject", "arn:aws:sts::123456789012:assumed-role/some-role/StackB-Fn-xyz789"), event("2026-06-19T11:58:00Z", "GetObject", "arn:aws:sts::123456789012:assumed-role/StackA-Role-abc123/session"), event("2026-06-19T11:59:30Z", "ListBuckets", "arn:aws:sts::123456789012:assumed-role/some-role/StackA-Fn-abc123")}
		for _, ev := range sweep {
			b, err := json.Marshal(ev.(map[string]any)["CloudTrailEvent"])
			if err != nil {
				t.Fatal(err)
			}
			ev.(map[string]any)["CloudTrailEvent"] = string(b)
		}
		e.f.Handle("LookupEvents", func(c awsfake.Call) awsfake.Response {
			events := sweep
			if strings.Contains(c.Body, `"MaxResults":1`) {
				events = []any{}
			}
			b, err := json.Marshal(map[string]any{"Events": events})
			if err != nil {
				t.Error(err)
			}
			return awsfake.Response{Status: http.StatusOK, Body: string(b)}
		})
		errs := []stackevents.ResourceError{
			{StackARN: stackA, LogicalID: "Fn", ResourceType: "AWS::Lambda::Function", PhysicalID: "StackA-Fn-abc123", Message: "failed", Timestamp: time.Now()},
			{StackARN: stackB, LogicalID: "Fn", ResourceType: "AWS::Lambda::Function", PhysicalID: "StackB-Fn-xyz789", Message: "failed", Timestamp: time.Now()},
		}
		principals := []stackevents.OperationPrincipal{
			{StackARN: stackA, LogicalID: "Role", ResourceType: "AWS::IAM::Role", PhysicalID: "StackA-Role-abc123"},
			{StackARN: stackA, LogicalID: "Fn", ResourceType: "AWS::Lambda::Function", PhysicalID: "StackA-Fn-abc123"},
			{StackARN: stackB, LogicalID: "Fn", ResourceType: "AWS::Lambda::Function", PhysicalID: "StackB-Fn-xyz789"},
		}
		p := wantProblem(t, e.diagnoser(e.exploring).FromErrors(t.Context(), errs, updateFailed, diagnose.ErrorsOptions{Principals: principals}), cdkerr.ProblemSourceDeployment)
		var got [][]string
		for _, pr := range p.Problems {
			var cs []string
			for _, c := range pr.AdditionalContext {
				cs = append(cs, c.Source+": "+strings.Join(c.Messages, " | "))
			}
			got = append(got, cs)
		}
		want := [][]string{
			{"CloudTrail Errors: AccessDenied on s3.amazonaws.com:ListBuckets", "CloudTrail Errors: Role (AWS::IAM::Role): AccessDenied on s3.amazonaws.com:GetObject", "CloudTrail: CloudTrail delivery can lag up to 15 minutes behind the failure; re-run `cdk diagnose` in a few minutes to check for additional control-plane errors (e.g. AccessDenied)."},
			{"CloudTrail Errors: AccessDenied on s3.amazonaws.com:PutObject"},
		}
		if !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("contexts = %q, want %q", got, want)
		}
	})
	t.Run("a stack's events give the investigation its principals when it is diagnosed from them", func(t *testing.T) {
		e := newEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "MyStack", Status: "UPDATE_FAILED"})
		role := failedEvent("NewRole", "AWS::IAM::Role", "")
		role.EventId, role.ResourceStatus, role.ResourceStatusReason, role.PhysicalResourceId = aws.String("evt-0"), types.ResourceStatusCreateComplete, nil, aws.String("MyStack-NewRole-abc123def456")
		bucket := failedEvent("MyBucket", "AWS::S3::Bucket", "Access Denied")
		bucket.PhysicalResourceId = aws.String("my-bucket-123")
		e.addEvents("MyStack", role, bucket)
		e.trailAnswers(t, nil, map[string]any{
			"eventTime":    "2026-06-19T11:59:00Z",
			"eventSource":  "s3.amazonaws.com",
			"eventName":    "PutBucketPolicy",
			"errorCode":    "AccessDenied",
			"userIdentity": map[string]any{"arn": "arn:aws:sts::123456789012:assumed-role/MyStack-NewRole-abc123def456/awslambda_1_2"},
		})
		c := trailContext(t, e.diagnoser(e.exploring).FromFresh(t.Context(), "MyStack"))
		if c == nil || !regexp.MustCompile(`^NewRole \(AWS::IAM::Role\): AccessDenied on s3\.amazonaws\.com:PutBucketPolicy$`).MatchString(c.Messages[0]) {
			t.Errorf("CloudTrail context = %+v, want the role's call, labelled with it", c)
		}
	})
}
