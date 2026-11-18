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
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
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
	run(t, "continue rollback stack with orphanFailedResources forces the rollback", func(t *testing.T, e *env) {
		e.givenBoop("UPDATE_ROLLBACK_FAILED", "")
		r, err := e.rollback(t, RollbackStackOptions{OrphanFailedResources: true})
		wantRolledBack(t, r, err)
		calls := e.calls("ContinueUpdateRollback")
		if len(calls) != 1 {
			t.Fatalf("ContinueUpdateRollback called %d times, want once", len(calls))
		}
		// CloudFormation picks the resources to skip; they aren't listed here.
		awsfake.WantParams(t, calls[0], map[string]string{"ForceRollback": "true", "StackName": r.StackARN})
		if calls[0].Params.Get("ClientRequestToken") == "" {
			t.Error("no ClientRequestToken sent")
		}
		if calls[0].Params.Has("ResourcesToSkip.member.1") {
			t.Errorf("ContinueUpdateRollback params %v, want no ResourcesToSkip", calls[0].Params)
		}
	})
	run(t, "continue rollback stack with orphanLogicalIds skips exactly those resources", func(t *testing.T, e *env) {
		// The model accepts only resources that failed the last rollback, so a rollback fails first, where upstream's fake takes any ID.
		e.givenBoop("UPDATE_FAILED", rollbackFailsTemplate)
		if _, err := e.rollback(t, RollbackStackOptions{}); err == nil {
			t.Fatal("first rollback succeeded, want it to fail")
		}
		r, err := e.rollback(t, RollbackStackOptions{OrphanLogicalIDs: []string{"Xyz"}})
		wantRolledBack(t, r, err)
		calls := e.calls("ContinueUpdateRollback")
		if len(calls) != 1 {
			t.Fatalf("ContinueUpdateRollback called %d times, want once", len(calls))
		}
		awsfake.WantParams(t, calls[0], map[string]string{"ResourcesToSkip.member.1": "Xyz", "StackName": r.StackARN})
		if calls[0].Params.Get("ClientRequestToken") == "" {
			t.Error("no ClientRequestToken sent")
		}
		// The rollback isn't forced, and the resources are announced up front.
		if calls[0].Params.Has("ForceRollback") {
			t.Errorf("ContinueUpdateRollback params %v, want no ForceRollback", calls[0].Params)
		}
		if !e.hasMessage(iohost.LevelWarn, "Continuing rollback of stack boop (orphaning: Xyz)") {
			t.Errorf("messages = %+v, want the warning", e.rec.Messages())
		}
	})
	run(t, "rollback reports the resources CloudFormation skipped", func(t *testing.T, e *env) {
		// The model reaches UPDATE_ROLLBACK_FAILED by a rollback that fails, and reports the skipped resource's event itself, where upstream scripts it.
		e.givenBoop("UPDATE_FAILED", rollbackFailsTemplate)
		if _, err := e.rollback(t, RollbackStackOptions{}); err == nil {
			t.Fatal("first rollback succeeded, want it to fail")
		}
		r, err := e.rollback(t, RollbackStackOptions{OrphanFailedResources: true})
		wantRolledBack(t, r, err)
		if !e.hasMessage(iohost.LevelWarn, "Resources orphaned while rolling back stack boop: Xyz") {
			t.Errorf("messages = %+v, want the warning", e.rec.Messages())
		}
		// Only resources named to skip are announced before the request, and a forced pass names none.
		if !e.hasMessage(iohost.LevelWarn, "Continuing rollback of stack boop") || e.hasMessage(iohost.LevelWarn, "orphaning:") {
			t.Errorf("messages = %+v, want the warning without a list", e.rec.Messages())
		}
	})
	run(t, "rollback reports skipped resources in nested stacks qualified by their parent stacks", func(t *testing.T, e *env) {
		e.givenBoop("UPDATE_ROLLBACK_FAILED", "")
		s, _ := e.m.Stack("boop")
		nested := "arn:aws:cloudformation:us-east-1:123456789012:stack/boopNested/guid"
		// After the monitor starts reading, which is just before the request.
		at := time.Now().Add(time.Minute)
		event := func(stackID, id, logicalID, physicalID, resourceType, status, reason string, after time.Duration) types.StackEvent {
			return types.StackEvent{StackId: aws.String(stackID), EventId: aws.String(id), LogicalResourceId: aws.String(logicalID), PhysicalResourceId: optional(physicalID), ResourceType: aws.String(resourceType), ResourceStatus: types.ResourceStatus(status), ResourceStatusReason: optional(reason), Timestamp: aws.Time(at.Add(after))}
		}
		rootEvents := []types.StackEvent{
			event(s.ID, "toplevel-skipped", "TopLevel", "", "AWS::S3::Bucket", "UPDATE_COMPLETE", "Resource skipped during UpdateRollback", time.Second),
			// Makes the poller read the nested stack.
			event(s.ID, "nested-stack-rolling-back", "Parent", nested, "AWS::CloudFormation::Stack", "UPDATE_ROLLBACK_IN_PROGRESS", "", 0),
		}
		nestedEvents := []types.StackEvent{event(nested, "nested-skipped", "Child", "", "AWS::S3::Bucket", "UPDATE_COMPLETE", "Resource skipped during UpdateRollback", 2*time.Second)}
		e.f.Handle("DescribeStackEvents", func(c awsfake.Call) awsfake.Response {
			events := rootEvents
			if c.Params.Get("StackName") == nested {
				events = nestedEvents
			}
			return awsfake.Response{Status: http.StatusOK, Body: awsfake.QueryResponse("DescribeStackEvents", &cloudformation.DescribeStackEventsOutput{StackEvents: events})}
		})
		r, err := e.rollback(t, RollbackStackOptions{OrphanFailedResources: true})
		wantRolledBack(t, r, err)
		// Resources in nested stacks are reported as Parent.Child, top-level ones unqualified.
		if !e.hasMessage(iohost.LevelWarn, "Resources orphaned while rolling back stack boop: TopLevel, Parent.Child") {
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
	run(t, "a forced rollback that skipped nothing and still failed stops", func(t *testing.T, e *env) {
		// G.7-D4, as revised: set up directly, the stack has no resource whose last rollback failed, so ForceRollback skips nothing and the rollback fails again; upstream sends the same request nine more times.
		e.givenBoop("UPDATE_ROLLBACK_FAILED", rollbackFailsTemplate)
		_, err := e.rollback(t, RollbackStackOptions{OrphanFailedResources: true})
		if !errors.Is(err, cdkerr.ErrDeployment) {
			t.Errorf("RollbackStack() = %v, want the rollback's failure", err)
		}
		e.wantCalls(t, "ContinueUpdateRollback", 1)
		if e.hasMessage(iohost.LevelWarn, "Resources orphaned") {
			t.Errorf("messages = %+v, want no resources reported skipped", e.rec.Messages())
		}
	})
	run(t, "a forced rollback that skipped something is continued while it fails", func(t *testing.T, e *env) {
		// The first forced pass skips Xyz, and Other fails in its place; the second skips Other.
		e.givenBoop("UPDATE_FAILED", rollbackFailsTemplate)
		if _, err := e.rollback(t, RollbackStackOptions{}); err == nil {
			t.Fatal("first rollback succeeded, want it to fail")
		}
		template := func(body string) {
			v, err := cfntemplate.ParseJSON([]byte(body))
			if err != nil {
				t.Fatal(err)
			}
			e.m.EditStack("boop", func(s *awsfake.FakeStack) { s.Template = v.(*cfntemplate.Object) })
		}
		template(`{"Resources": {"Xyz": {"Type": "Test::Resource::Type", "Properties": {"FailRollback": true}}, "Other": {"Type": "Test::Resource::Type", "Properties": {"FailRollback": true}}}}`)
		passes := 0
		e.f.Handle("ContinueUpdateRollback", func(c awsfake.Call) awsfake.Response {
			if passes++; passes == 2 {
				// The model doesn't remember that Xyz was skipped, so it stops failing.
				template(`{"Resources": {"Xyz": {"Type": "Test::Resource::Type"}, "Other": {"Type": "Test::Resource::Type", "Properties": {"FailRollback": true}}}}`)
			}
			return e.m.Serve(c)
		})
		r, err := e.rollback(t, RollbackStackOptions{OrphanFailedResources: true})
		wantRolledBack(t, r, err)
		e.wantCalls(t, "ContinueUpdateRollback", 2)
		if !e.hasMessage(iohost.LevelWarn, "Resources orphaned while rolling back stack boop: Xyz") || !e.hasMessage(iohost.LevelWarn, "Resources orphaned while rolling back stack boop: Other") {
			t.Errorf("messages = %+v, want each pass's skipped resources", e.rec.Messages())
		}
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
