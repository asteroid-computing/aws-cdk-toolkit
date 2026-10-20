// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package deploy

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The destroyStack cases of upstream's deploy-stack-polling-interval.test.ts and deploy-stack-event-poll-failures.test.ts, on the harness of changeset_test.go; then tests of G.8's step.

// destroy destroys the stack withouterrors, edited by edit.
func (e *env) destroy(t *testing.T, ctx context.Context, edit func(*DestroyOptions)) (*Destroyed, error) {
	t.Helper()
	opts := DestroyOptions{CFN: e.cfn, IO: e.io, Artifact: fakeStack(t), Name: "withouterrors"}
	if edit != nil {
		edit(&opts)
	}
	return Destroy(ctx, opts)
}

func TestDestroyPollingInterval(t *testing.T) {
	// By when the stack's events and status are read after DeleteStack, where upstream checks what the monitor and the wait were given.
	pollTimes := func(e *env) (events, stacks *[]time.Duration) {
		deleted, events, stacks := new(time.Time), new([]time.Duration), new([]time.Duration)
		e.f.Handle("DeleteStack", func(c awsfake.Call) awsfake.Response {
			*deleted = time.Now()
			return e.m.Serve(c)
		})
		e.f.Handle("DescribeStackEvents", func(c awsfake.Call) awsfake.Response {
			if !deleted.IsZero() {
				*events = append(*events, time.Since(*deleted))
			}
			return e.m.Serve(c)
		})
		e.f.Handle("DescribeStacks", func(c awsfake.Call) awsfake.Response {
			if !deleted.IsZero() {
				*stacks = append(*stacks, time.Since(*deleted))
			}
			return e.m.Serve(c)
		})
		return events, stacks
	}
	run(t, "passes stackEventPollingInterval to the monitor and as the stabilization interval", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		events, stacks := pollTimes(e)
		if _, err := e.destroy(t, t.Context(), func(o *DestroyOptions) { o.PollingInterval = 10 * time.Second }); err != nil {
			t.Fatal(err)
		}
		if len(*stacks) < 2 || (*stacks)[1]-(*stacks)[0] != 10*time.Second {
			t.Errorf("status read at %v after the deletion, want reads 10s apart", *stacks)
		}
		if len(*events) == 0 || (*events)[0] < 10*time.Second {
			t.Errorf("events read at %v after the deletion, want the first at 10s or later", *events)
		}
	})
	run(t, "monitor defaults to 2 second polling, and stabilization to 5, when stackEventPollingInterval is not set", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		events, stacks := pollTimes(e)
		if _, err := e.destroy(t, t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		if len(*stacks) < 2 || (*stacks)[1]-(*stacks)[0] != 5*time.Second {
			t.Errorf("status read at %v after the deletion, want reads 5s apart", *stacks)
		}
		if len(*events) == 0 || (*events)[0] != 2*time.Second {
			t.Errorf("events read at %v after the deletion, want the first at 2s", *events)
		}
	})
}

func TestDestroyEventPollFailures(t *testing.T) {
	run(t, "a successful destroy is not failed by a throttled stack event poll", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		e.f.OnError("DescribeStackEvents", http.StatusBadRequest, `<ErrorResponse><Error><Type>Sender</Type><Code>Throttling</Code><Message>Rate exceeded</Message></Error><RequestId>1</RequestId></ErrorResponse>`)
		d, err := e.destroy(t, t.Context(), nil)
		if err != nil || d.StackARN == "" {
			t.Fatalf("Destroy() = %+v, %v; want the stack's ARN", d, err)
		}
		if !e.hasMessage(iohost.LevelWarn, "the event log may be incomplete") {
			t.Errorf("messages = %+v, want the warning", e.rec.Messages())
		}
	})
}

func TestDestroy(t *testing.T) {
	run(t, "deletes the stack, by its ARN, and waits for it to go", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		id := e.stackID(t)
		d, err := e.destroy(t, t.Context(), nil)
		if err != nil || d.StackARN != id {
			t.Fatalf("Destroy() = %+v, %v; want the stack's ARN %s", d, err, id)
		}
		if got := e.stackStatus(t, id); got != "DELETE_COMPLETE" {
			t.Errorf("stack status = %s, want DELETE_COMPLETE", got)
		}
		calls := e.calls("DeleteStack")
		if len(calls) != 1 {
			t.Fatalf("%d calls to DeleteStack, want 1", len(calls))
		}
		awsfake.WantParams(t, calls[0], map[string]string{"StackName": id, "DeploymentConfig.Mode": "STANDARD"})
		if _, ok := calls[0].Params["RoleARN"]; ok {
			t.Errorf("RoleARN = %q, want none", calls[0].Params.Get("RoleARN"))
		}
		if token := calls[0].Params.Get("ClientRequestToken"); len(token) != 36 {
			t.Errorf("ClientRequestToken = %q, want a UUID", token)
		}
	})
	run(t, "the monitor reports each resource's deletion", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		if _, err := e.destroy(t, t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, m := range e.rec.Messages() {
			if m.Code == iohost.ToolkitI5502.ID && strings.Contains(m.Text, "MyResource") && strings.Contains(m.Text, "DELETE_COMPLETE") {
				found = true
			}
		}
		if !found {
			t.Errorf("messages = %+v, want MyResource's deletion reported", e.rec.Messages())
		}
	})
	run(t, "sends the role and express mode", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		if _, err := e.destroy(t, t.Context(), func(o *DestroyOptions) { o.RoleARN, o.Express = "arn:aws:iam::123456789:role/exec", true }); err != nil {
			t.Fatal(err)
		}
		awsfake.WantParams(t, e.calls("DeleteStack")[0], map[string]string{"RoleARN": "arn:aws:iam::123456789:role/exec", "DeploymentConfig.Mode": "EXPRESS"})
	})
	run(t, "a stack that doesn't exist isn't touched", func(t *testing.T, e *env) {
		d, err := e.destroy(t, t.Context(), nil)
		if err != nil || d.StackARN != "" {
			t.Fatalf("Destroy() = %+v, %v; want no ARN", d, err)
		}
		if calls := e.f.Calls(); len(calls) != 1 || calls[0].Op != "DescribeStacks" {
			t.Errorf("calls = %v, want one DescribeStacks", ops(calls))
		}
	})
	run(t, "a REVIEW_IN_PROGRESS shell is deleted", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.Status = "REVIEW_IN_PROGRESS" })
		id := e.stackID(t)
		if _, err := e.destroy(t, t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		if got := e.stackStatus(t, id); got != "DELETE_COMPLETE" {
			t.Errorf("stack status = %s, want DELETE_COMPLETE", got)
		}
	})
	run(t, "express mode's stabilizing resources are returned", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		id := e.stackID(t)
		e.f.Handle("DescribeStackEvents", func(awsfake.Call) awsfake.Response {
			return awsfake.Response{Status: http.StatusOK, Body: awsfake.QueryResponse("DescribeStackEvents", &cloudformation.DescribeStackEventsOutput{StackEvents: []types.StackEvent{{EventId: aws.String("e1"), StackId: aws.String(id), StackName: aws.String("withouterrors"), LogicalResourceId: aws.String("Service"), ResourceType: aws.String("AWS::ECS::Service"), ResourceStatus: types.ResourceStatusDeleteComplete, ResourceStatusReason: aws.String("Resource is stabilizing"), Timestamp: aws.Time(time.Now())}}})}
		})
		d, err := e.destroy(t, t.Context(), func(o *DestroyOptions) { o.Express = true })
		if err != nil || len(d.StabilizingResources) != 1 || d.StabilizingResources[0].LogicalResourceID != "Service" {
			t.Errorf("Destroy() = %+v, %v; want Service stabilizing", d, err)
		}
	})
}

// Tests of G.8-D3: a failed deletion is one deployment error, read after the monitor's last poll, and any other error is returned as it is.
func TestDestroyErrors(t *testing.T) {
	run(t, "a stack left DELETE_FAILED fails with the resources' errors and their root cause", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) {
			s.TemplateBody = `{"Resources": {"Stuck": {"Type": "AWS::SNS::Topic", "Properties": {"FailDelete": true}}}}`
		})
		_, err := e.destroy(t, t.Context(), nil)
		ce, ok := errors.AsType[*cdkerr.Error](err)
		if !ok || ce.Kind != cdkerr.KindDeployment || ce.DeploymentCode != "SNSTopic:GeneralServiceException" {
			t.Fatalf("Destroy() = %#v, want a deployment error whose code is the root cause", err)
		}
		if !strings.HasPrefix(ce.Msg, "The stack named withouterrors is in a failed state. You may need to delete it from the AWS console : DELETE_FAILED") || !strings.Contains(ce.Msg, "Stuck can't be deleted") {
			t.Errorf("message = %q, want upstream's, with Stuck's failure appended", ce.Msg)
		}
	})
	run(t, "a stack that stabilizes undeleted fails with StackDestroyFailed", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		// CloudFormation accepts the request but the stack stays: the model's DeleteStack is bypassed.
		e.f.Handle("DeleteStack", func(awsfake.Call) awsfake.Response {
			return awsfake.Response{Status: http.StatusOK, Body: awsfake.QueryResponse("DeleteStack", &cloudformation.DeleteStackOutput{})}
		})
		_, err := e.destroy(t, t.Context(), nil)
		ce, ok := errors.AsType[*cdkerr.Error](err)
		if !ok || ce.Kind != cdkerr.KindDeployment || ce.DeploymentCode != "StackDestroyFailed" || ce.Msg != "Failed to destroy withouterrors: CREATE_COMPLETE" {
			t.Errorf("Destroy() = %#v, want StackDestroyFailed", err)
		}
	})
	run(t, "termination protection's refusal is the API's error, not a failed deletion", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.TerminationProtection = true })
		_, err := e.destroy(t, t.Context(), nil)
		if apiErr, ok := errors.AsType[smithy.APIError](err); !ok || !strings.Contains(apiErr.ErrorMessage(), "TerminationProtection") {
			t.Errorf("Destroy() = %v, want CloudFormation's refusal", err)
		}
		if errors.Is(err, cdkerr.ErrDeployment) {
			t.Errorf("Destroy() = %v, a deployment error, want the API's error as it is", err)
		}
		if !e.hasCode(iohost.ToolkitI5503.ID) {
			t.Errorf("messages = %+v, want the monitor stopped", e.rec.Messages())
		}
	})
}

// Tests of G.10's rules for the step.
func TestDestroyCancellation(t *testing.T) {
	run(t, "a cancelled wait wraps the context's error, and the deletion carries on", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		id := e.stackID(t)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		// The stack reads DELETE_IN_PROGRESS until the deadline.
		e.f.Handle("DescribeStacks", func(c awsfake.Call) awsfake.Response {
			r := e.m.Serve(c)
			if ctx.Err() == nil {
				r.Body = strings.Replace(r.Body, "<StackStatus>DELETE_COMPLETE</StackStatus>", "<StackStatus>DELETE_IN_PROGRESS</StackStatus>", 1)
			}
			return r
		})
		_, err := e.destroy(t, ctx, nil)
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, cdkerr.ErrDeployment) || !strings.Contains(err.Error(), "stopped waiting for stack withouterrors, last seen DELETE_IN_PROGRESS") {
			t.Errorf("Destroy() = %v, want the context's error from the wait, not a deployment error", err)
		}
		if got := e.stackStatus(t, id); got != "DELETE_COMPLETE" {
			t.Errorf("stack status = %s, want the deletion carried on", got)
		}
		wantNoCallsAfter(t, e.f)
	})
	run(t, "a deletion cancelled mid-flight is sent, and the error is the wait's", func(t *testing.T, e *env) {
		// G.10-D4.
		e.givenStackExists(nil)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		e.f.Handle("DeleteStack", func(c awsfake.Call) awsfake.Response {
			cancel()
			return e.m.Serve(c)
		})
		_, err := e.destroy(t, ctx, nil)
		if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "stopped waiting for stack withouterrors") {
			t.Errorf("Destroy() = %v, want the context's error from the wait", err)
		}
		wantNoCallsAfter(t, e.f)
	})
	run(t, "a context cancelled before the deletion sends nothing", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := e.destroy(t, ctx, nil); !errors.Is(err, context.Canceled) {
			t.Errorf("Destroy() = %v, want the context's error", err)
		}
		if n := len(e.calls("DeleteStack")); n != 0 {
			t.Errorf("%d calls to DeleteStack, want none", n)
		}
	})
}

// hasCode reports whether a message with the code was sent.
func (e *env) hasCode(code string) bool {
	for _, m := range e.rec.Messages() {
		if m.Code == code {
			return true
		}
	}
	return false
}

// stackID returns the ARN of the stack withouterrors.
func (e *env) stackID(t *testing.T) string {
	t.Helper()
	s, ok := e.m.Stack("withouterrors")
	if !ok {
		t.Fatal("no stack withouterrors")
	}
	return s.ID
}

func ops(calls []awsfake.Call) []string {
	var out []string
	for _, c := range calls {
		out = append(out, c.Op)
	}
	return out
}
