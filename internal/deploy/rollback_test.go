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

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The rollbackStack tests of upstream's cloudformation-deployments.test.ts, against L.1's model on the harness of changeset_test.go, where upstream's fake never changes a stack's status; then tests of G.7's fixes.

const (
	// rollbackFailsTemplate's resource fails every rollback of it.
	rollbackFailsTemplate = `{"Resources": {"Xyz": {"Type": "Test::Resource::Type", "Properties": {"FailRollback": true}}}}`
	throttled             = `<ErrorResponse><Error><Type>Sender</Type><Code>Throttling</Code><Message>Rate exceeded</Message></Error><RequestId>1</RequestId></ErrorResponse>`
)

func (e *env) rollback(t *testing.T, o RollbackStackOptions) (*RolledBack, error) {
	t.Helper()
	o.CFN, o.IO = e.cfn, e.io
	if o.StackName == "" {
		o.StackName = "boop"
	}
	return RollbackStack(t.Context(), o)
}

func (e *env) givenBoop(status, template string) {
	e.m.CreateStackSync(awsfake.StackSetup{Name: "boop", Status: status, TemplateBody: template})
}

func wantRolledBack(t *testing.T, r *RolledBack, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("RollbackStack() = %v", err)
	}
	if r.NotRollbackable || !strings.HasPrefix(r.StackARN, "arn:") {
		t.Errorf("RollbackStack() = %+v, want the stack rolled back", r)
	}
}

func (e *env) stackStatus(t *testing.T, name string) string {
	t.Helper()
	s, _ := e.m.Stack(name)
	return s.Status
}

func TestRollbackStack(t *testing.T) {
	run(t, "rollback stack allows rolling back from UPDATE_FAILED", func(t *testing.T, e *env) {
		e.givenBoop("UPDATE_FAILED", "")
		r, err := e.rollback(t, RollbackStackOptions{})
		wantRolledBack(t, r, err)
		e.wantCalls(t, "RollbackStack", 1)
		if got := e.stackStatus(t, "boop"); got != "UPDATE_ROLLBACK_COMPLETE" {
			t.Errorf("stack status = %s, want UPDATE_ROLLBACK_COMPLETE", got)
		}
	})
	run(t, "rollback stack is not failed by a throttled stack event poll", func(t *testing.T, e *env) {
		e.givenBoop("UPDATE_FAILED", "")
		e.f.OnError("DescribeStackEvents", http.StatusBadRequest, throttled)
		r, err := e.rollback(t, RollbackStackOptions{})
		wantRolledBack(t, r, err)
		if !e.hasMessage(iohost.LevelWarn, "the event log may be incomplete") {
			t.Errorf("messages = %+v, want the warning", e.rec.Messages())
		}
	})
	run(t, "rollback stack allows continue rollback from UPDATE_ROLLBACK_FAILED", func(t *testing.T, e *env) {
		e.givenBoop("UPDATE_ROLLBACK_FAILED", "")
		r, err := e.rollback(t, RollbackStackOptions{})
		wantRolledBack(t, r, err)
		e.wantCalls(t, "ContinueUpdateRollback", 1)
	})
	run(t, "rollback stack fails in UPDATE_COMPLETE state", func(t *testing.T, e *env) {
		e.givenBoop("UPDATE_COMPLETE", "")
		r, err := e.rollback(t, RollbackStackOptions{})
		if err != nil || !r.NotRollbackable {
			t.Errorf("RollbackStack() = %+v, %v; want not rollbackable", r, err)
		}
		if !e.hasMessage(iohost.LevelWarn, "Stack boop does not need a rollback: UPDATE_COMPLETE") {
			t.Errorf("messages = %+v, want the warning", e.rec.Messages())
		}
		e.wantCalls(t, "RollbackStack", 0)
	})
	run(t, "continue rollback stack with orphanFailedResources ignores any failed resources", func(t *testing.T, e *env) {
		// The model reaches UPDATE_ROLLBACK_FAILED by a rollback that fails, where upstream scripts the failed resource's event.
		e.givenBoop("UPDATE_FAILED", rollbackFailsTemplate)
		if _, err := e.rollback(t, RollbackStackOptions{}); err == nil {
			t.Fatal("first rollback succeeded, want it to fail")
		}
		r, err := e.rollback(t, RollbackStackOptions{OrphanFailedResources: true})
		wantRolledBack(t, r, err)
		calls := e.calls("ContinueUpdateRollback")
		if len(calls) != 1 {
			t.Fatalf("ContinueUpdateRollback called %d times, want once", len(calls))
		}
		awsfake.WantParams(t, calls[0], map[string]string{"ResourcesToSkip.member.1": "Xyz", "StackName": r.StackARN})
		if calls[0].Params.Get("ClientRequestToken") == "" {
			t.Error("no ClientRequestToken sent")
		}
		if !e.hasMessage(iohost.LevelWarn, "Continuing rollback of stack boop (orphaning: Xyz)") {
			t.Errorf("messages = %+v, want the warning", e.rec.Messages())
		}
	})
}

// Tests of G.7's fixes, and of what RollbackStack adds to upstream's.

func TestRollbackStackRequests(t *testing.T) {
	run(t, "RollbackStack is sent the stack's ARN, the role, a token and RetainExceptOnCreate", func(t *testing.T, e *env) {
		e.givenBoop("UPDATE_FAILED", "")
		r, err := e.rollback(t, RollbackStackOptions{RoleARN: "arn:aws:iam::123456789012:role/deployer"})
		wantRolledBack(t, r, err)
		c := e.calls("RollbackStack")[0]
		awsfake.WantParams(t, c, map[string]string{"StackName": r.StackARN, "RoleARN": "arn:aws:iam::123456789012:role/deployer", "RetainExceptOnCreate": "true"})
		if c.Params.Get("ClientRequestToken") == "" {
			t.Error("no ClientRequestToken sent")
		}
		if !e.hasMessage(iohost.LevelDebug, "Initiating rollback of stack boop") {
			t.Errorf("messages = %+v, want the debug message", e.rec.Messages())
		}
	})
	run(t, "no role leaves RoleARN out", func(t *testing.T, e *env) {
		e.givenBoop("UPDATE_FAILED", "")
		e.rollback(t, RollbackStackOptions{})
		if e.calls("RollbackStack")[0].Params.Has("RoleARN") {
			t.Error("RoleARN sent, want it left out")
		}
	})
	run(t, "a creation that failed is rolled back to ROLLBACK_COMPLETE", func(t *testing.T, e *env) {
		if _, err := e.cfn.CreateStack(t.Context(), &cloudformation.CreateStackInput{StackName: aws.String("boop"), DisableRollback: aws.Bool(true), TemplateBody: aws.String(`{"Resources": {"Good": {"Type": "Test::Resource::Type"}, "Bad": {"Type": "Test::Resource::Type", "Properties": {"Fail": true}}}}`)}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		r, err := e.rollback(t, RollbackStackOptions{})
		wantRolledBack(t, r, err)
		if got := e.stackStatus(t, "boop"); got != "ROLLBACK_COMPLETE" {
			t.Errorf("stack status = %s, want ROLLBACK_COMPLETE", got)
		}
	})
	run(t, "ROLLBACK_FAILED can't be rolled back", func(t *testing.T, e *env) {
		e.givenBoop("ROLLBACK_FAILED", "")
		r, err := e.rollback(t, RollbackStackOptions{})
		if err != nil || !r.NotRollbackable {
			t.Errorf("RollbackStack() = %+v, %v; want not rollbackable", r, err)
		}
		if !e.hasMessage(iohost.LevelWarn, "Stack boop failed creation and rollback. This state cannot be rolled back. You can recreate this stack by running 'cdk deploy'.") {
			t.Errorf("messages = %+v, want the warning", e.rec.Messages())
		}
	})
	run(t, "--force and --orphan can't be combined", func(t *testing.T, e *env) {
		_, err := e.rollback(t, RollbackStackOptions{OrphanFailedResources: true, OrphanLogicalIDs: []string{"X"}})
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Code != "ConflictingRollbackOptions" || ce.Msg != "Cannot combine --force with --orphan" {
			t.Errorf("RollbackStack() = %v, want ConflictingRollbackOptions", err)
		}
	})
	run(t, "a rollback that fails is a deployment error with upstream's advice", func(t *testing.T, e *env) {
		e.givenBoop("UPDATE_FAILED", rollbackFailsTemplate)
		_, err := e.rollback(t, RollbackStackOptions{})
		ce, ok := errors.AsType[*cdkerr.Error](err)
		if !ok || ce.Kind != cdkerr.KindDeployment || !strings.HasSuffix(ce.Msg, "(fix problem and retry, or orphan these resources using --orphan or --force)") {
			t.Errorf("RollbackStack() = %#v, want a deployment error with the advice", err)
		}
		if got := e.stackStatus(t, "boop"); got != "UPDATE_ROLLBACK_FAILED" {
			t.Errorf("stack status = %s, want UPDATE_ROLLBACK_FAILED", got)
		}
	})
	run(t, "a cancelled wait wraps the context's error, and the rollback carries on", func(t *testing.T, e *env) {
		e.givenBoop("UPDATE_FAILED", "")
		ctx, cancel := context.WithCancel(t.Context())
		e.f.Handle("RollbackStack", func(c awsfake.Call) awsfake.Response {
			cancel()
			return e.m.Serve(c)
		})
		_, err := RollbackStack(ctx, RollbackStackOptions{CFN: e.cfn, IO: e.io, StackName: "boop"})
		if !errors.Is(err, context.Canceled) || errors.Is(err, cdkerr.ErrDeployment) {
			t.Errorf("RollbackStack() = %#v, want the context's error, not a deployment error", err)
		}
		// The request was sent whole (G.10-D4), so the error is the wait's, and the rollback runs on.
		if err == nil || !strings.Contains(err.Error(), "stopped waiting for stack boop") {
			t.Errorf("RollbackStack() = %v, want the wait's error, since the request was sent", err)
		}
		time.Sleep(time.Second)
		if got := e.stackStatus(t, "boop"); got != "UPDATE_ROLLBACK_COMPLETE" {
			t.Errorf("stack status = %s, want UPDATE_ROLLBACK_COMPLETE", got)
		}
	})
}

func TestRollbackStackFixes(t *testing.T) {
	run(t, "a rollback that ends UPDATE_ROLLBACK_FAILED fails though no event was read", func(t *testing.T, e *env) {
		// G.7-D2: upstream counts a rollback whose monitor saw no failure as a success.
		e.givenBoop("UPDATE_FAILED", rollbackFailsTemplate)
		e.f.OnError("DescribeStackEvents", http.StatusBadRequest, throttled)
		_, err := e.rollback(t, RollbackStackOptions{})
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.DeploymentCode != "RollbackFailed" || !strings.Contains(ce.Msg, "UPDATE_ROLLBACK_FAILED") {
			t.Errorf("RollbackStack() = %#v, want RollbackFailed naming the status", err)
		}
	})
	run(t, "a stale read of the starting status after the request isn't taken as the outcome", func(t *testing.T, e *env) {
		// G.7-D2's guard: status-based success would otherwise turn a stale read into a false failure.
		e.givenBoop("UPDATE_FAILED", "")
		var stale string
		sent, replayed := false, false
		e.f.Handle("RollbackStack", func(c awsfake.Call) awsfake.Response {
			sent = true
			return e.m.Serve(c)
		})
		e.f.Handle("DescribeStacks", func(c awsfake.Call) awsfake.Response {
			r := e.m.Serve(c)
			switch {
			case !sent:
				stale = r.Body
			case !replayed:
				replayed = true
				return awsfake.Response{Status: http.StatusOK, Body: stale}
			}
			return r
		})
		r, err := e.rollback(t, RollbackStackOptions{})
		wantRolledBack(t, r, err)
		if !replayed {
			t.Error("the stale read wasn't served")
		}
	})
	run(t, "events stamped while the request is in flight are reported", func(t *testing.T, e *env) {
		// G.7-D3: upstream reads from after the request returns.
		e.givenBoop("UPDATE_FAILED", "")
		e.f.Handle("RollbackStack", func(c awsfake.Call) awsfake.Response {
			r := e.m.Serve(c)
			time.Sleep(time.Second) // the response is slow to come back
			return r
		})
		r, err := e.rollback(t, RollbackStackOptions{})
		wantRolledBack(t, r, err)
		found := false
		for _, m := range e.rec.Messages() {
			if a, ok := m.Data.(iohost.StackActivity); ok && aws.ToString(a.Event.LogicalResourceId) == "boop" && a.Event.ResourceStatus == types.ResourceStatusUpdateRollbackInProgress {
				found = true
			}
		}
		if !found {
			t.Errorf("messages = %+v, want UPDATE_ROLLBACK_IN_PROGRESS reported", e.rec.Messages())
		}
	})
	run(t, "a forced rollback that would skip the same resources again stops", func(t *testing.T, e *env) {
		// G.7-D4(a): the nested stack's own failure isn't a resource error, so there is nothing to skip; upstream sends the same empty list nine more times.
		e.givenBoop("UPDATE_FAILED", `{"Resources": {"Child": {"Type": "AWS::CloudFormation::Stack", "Properties": {"FailRollback": true}}}}`)
		_, err := e.rollback(t, RollbackStackOptions{OrphanFailedResources: true})
		if !errors.Is(err, cdkerr.ErrDeployment) {
			t.Errorf("RollbackStack() = %v, want the rollback's failure", err)
		}
		e.wantCalls(t, "ContinueUpdateRollback", 1)
	})
	run(t, "a nested stack's failed resource is skipped as <nested stack name>.<logical ID>", func(t *testing.T, e *env) {
		// G.7-D4(b), with the nested stack's events scripted, since the model has no nested stacks.
		e.givenBoop("UPDATE_FAILED", `{"Resources": {"Child": {"Type": "AWS::CloudFormation::Stack", "Properties": {"FailRollback": true}}}}`)
		if _, err := e.rollback(t, RollbackStackOptions{}); err == nil {
			t.Fatal("first rollback succeeded, want it to fail")
		}
		s, _ := e.m.Stack("boop")
		nested := "arn:aws:cloudformation:us-east-1:123456789012:stack/boop-Child-ABC/guid"
		at := time.Now()
		event := func(stackID, logicalID, physicalID, resourceType, status string) types.StackEvent {
			return types.StackEvent{StackId: aws.String(stackID), StackName: aws.String(stackNameOf(stackID)), EventId: aws.String(stackID + logicalID + status), LogicalResourceId: aws.String(logicalID), PhysicalResourceId: aws.String(physicalID), ResourceType: aws.String(resourceType), ResourceStatus: types.ResourceStatus(status), Timestamp: aws.Time(at), ResourceStatusReason: aws.String("failed")}
		}
		rootEvents := []types.StackEvent{
			event(s.ID, "Child", nested, "AWS::CloudFormation::Stack", "UPDATE_FAILED"),
			event(s.ID, "Child", nested, "AWS::CloudFormation::Stack", "UPDATE_ROLLBACK_IN_PROGRESS"),
			event(s.ID, "boop", s.ID, "AWS::CloudFormation::Stack", "UPDATE_ROLLBACK_IN_PROGRESS"),
		}
		nestedEvents := []types.StackEvent{event(nested, "Inner", "inner-1", "Test::Resource::Type", "UPDATE_FAILED")}
		e.f.Handle("DescribeStackEvents", func(c awsfake.Call) awsfake.Response {
			events := rootEvents
			if c.Params.Get("StackName") == nested {
				events = nestedEvents
			}
			return awsfake.Response{Status: http.StatusOK, Body: awsfake.QueryResponse("DescribeStackEvents", &cloudformation.DescribeStackEventsOutput{StackEvents: events})}
		})
		e.rollback(t, RollbackStackOptions{OrphanFailedResources: true})
		calls := e.calls("ContinueUpdateRollback")
		if len(calls) == 0 {
			t.Fatal("ContinueUpdateRollback wasn't called")
		}
		awsfake.WantParams(t, calls[0], map[string]string{"ResourcesToSkip.member.1": "boop-Child-ABC.Inner"})
	})
	run(t, "--orphan on a stack that must be rolled back first is used when the rollback fails", func(t *testing.T, e *env) {
		// G.7-D5: upstream ignores the IDs on this path.
		e.givenBoop("UPDATE_FAILED", rollbackFailsTemplate)
		r, err := e.rollback(t, RollbackStackOptions{OrphanLogicalIDs: []string{"Xyz"}})
		wantRolledBack(t, r, err)
		e.wantCalls(t, "RollbackStack", 1)
		calls := e.calls("ContinueUpdateRollback")
		if len(calls) != 1 {
			t.Fatalf("ContinueUpdateRollback called %d times, want once", len(calls))
		}
		awsfake.WantParams(t, calls[0], map[string]string{"ResourcesToSkip.member.1": "Xyz"})
	})
	run(t, "a stack that doesn't exist isn't rollbackable", func(t *testing.T, e *env) {
		// G.7-D6: upstream fails with StackNotFound.
		r, err := e.rollback(t, RollbackStackOptions{StackName: "never-deployed"})
		if err != nil || !r.NotRollbackable || r.StackARN != "" {
			t.Errorf("RollbackStack() = %+v, %v; want not rollbackable, with no ARN", r, err)
		}
		if !e.hasMessage(iohost.LevelWarn, "Stack never-deployed does not need a rollback: NOT_FOUND (Stack not found during lookup)") {
			t.Errorf("messages = %+v, want the warning", e.rec.Messages())
		}
	})
}
