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
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The direct cases of upstream's deploy-stack.test.ts, deploy-stack-error-surfacing.test.ts, deploy-stack-event-poll-failures.test.ts and deploy-stack-polling-interval.test.ts, on the harness of changeset_test.go; then tests of G.2's fixes.

// direct looks the stack up and deploys it directly, as K.3 will for upstream's direct method.
func (e *env) direct(t *testing.T, o options) (Result, error) {
	t.Helper()
	ctx := o.ctx
	if ctx == nil {
		ctx = t.Context()
	}
	stack := o.stack
	if stack == nil {
		stack = fakeStack(t)
	}
	target, err := e.target(t, ctx, o, stack)
	if err != nil {
		return nil, err
	}
	body, err := cfnstack.BodyParameter(ctx, e.io, stack, testEnvironment, nil, nil, nil)
	if err != nil {
		return nil, err
	}
	template, err := cfntemplate.ReadTemplateFile(stack.TemplatePath())
	if err != nil {
		t.Fatal(err)
	}
	params, err := StackParameters{}.Resolve(NewTemplateParameters(template), stack.StackName, nil, target.Deployed.Parameters())
	if err != nil {
		return nil, err
	}
	return Direct(ctx, DirectOptions{Target: target, StackInputs: StackInputs{Template: body, Parameters: params.API, Tags: StackTags(nil, stack.Tags), RollbackConfiguration: o.rollbackConf}})
}

func (e *env) mustDirect(t *testing.T, o options) *Deployed {
	t.Helper()
	res, err := e.direct(t, o)
	if err != nil {
		t.Fatalf("Direct() = %v", err)
	}
	d, ok := res.(*Deployed)
	if !ok {
		t.Fatalf("Direct() = %#v, want *Deployed", res)
	}
	return d
}

func TestDirect(t *testing.T) {
	run(t, "call CreateStack when method=direct and the stack doesnt exist yet", func(t *testing.T, e *env) {
		e.mustDirect(t, options{})
		if n := len(e.calls("CreateStack")); n != 1 {
			t.Errorf("CreateStack called %d times, want once", n)
		}
		if s, _ := e.m.Stack("withouterrors"); s.Status != "CREATE_COMPLETE" {
			t.Errorf("stack status = %s, want CREATE_COMPLETE", s.Status)
		}
	})
	run(t, "call UpdateStack when method=direct and the stack exists already", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		e.mustDirect(t, options{})
		if n := len(e.calls("UpdateStack")); n != 1 {
			t.Errorf("UpdateStack called %d times, want once", n)
		}
		if s, _ := e.m.Stack("withouterrors"); s.Status != "UPDATE_COMPLETE" {
			t.Errorf("stack status = %s, want UPDATE_COMPLETE", s.Status)
		}
	})
	run(t, "method=direct and no updates to be performed", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) {
			s.TemplateBody = defaultTargetTemplate
			s.Outputs = []types.Output{{OutputKey: aws.String("Out"), OutputValue: aws.String("v")}}
		})
		d := e.mustDirect(t, options{})
		if !d.NoOp || d.Outputs["Out"] != "v" || !strings.HasPrefix(d.StackARN, "arn:") {
			t.Errorf("Direct() = %+v, want a no-op with the stack's ARN and outputs", d)
		}
	})
	run(t, "passes EXPRESS mode in DeploymentConfig when creating a stack via method=direct", func(t *testing.T, e *env) {
		e.mustDirect(t, options{express: true})
		awsfake.WantParams(t, e.calls("CreateStack")[0], map[string]string{"DeploymentConfig.Mode": "EXPRESS"})
	})
	run(t, "passes EXPRESS mode in DeploymentConfig when updating an existing stack via method=direct", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		e.mustDirect(t, options{express: true})
		awsfake.WantParams(t, e.calls("UpdateStack")[0], map[string]string{"DeploymentConfig.Mode": "EXPRESS"})
	})
	run(t, "express mode with rollback=true passes DisableRollback: false", func(t *testing.T, e *env) {
		e.mustDirect(t, options{express: true, rollback: RollbackEnabled})
		awsfake.WantParams(t, e.calls("CreateStack")[0], map[string]string{"DeploymentConfig.Mode": "EXPRESS", "DeploymentConfig.DisableRollback": "false"})
	})
	run(t, "express mode without rollback does not pass DisableRollback", func(t *testing.T, e *env) {
		e.mustDirect(t, options{express: true})
		p := e.calls("CreateStack")[0].Params
		if p.Has("DeploymentConfig.DisableRollback") || p.Has("DisableRollback") {
			t.Errorf("CreateStack = %v, want no DisableRollback", p)
		}
	})
}

func TestDirectErrorSurfacing(t *testing.T) {
	// The direct cases of deploy-stack-error-surfacing.test.ts.
	wantDiagnosed := func(t *testing.T, err error, pattern string) {
		t.Helper()
		wantErrorMatching(t, err, pattern)
		if err != nil && strings.Contains(err.Error(), "does not hold a stack") {
			t.Errorf("error = %v, want no internal NoStack error", err)
		}
		if !errors.Is(err, cdkerr.ErrDeployment) {
			t.Errorf("error = %#v, want a deployment error", err)
		}
	}
	run(t, "a failing direct deployment of a new stack reports the CloudFormation failure rather than an internal NoStack error", func(t *testing.T, e *env) {
		_, err := e.direct(t, options{stack: failingStack(t)})
		wantDiagnosed(t, err, `freshstack/Bad|ROLLBACK_COMPLETE`)
	})
	run(t, "a failing direct deployment of a new stack reports the CloudFormation failure when rollback is disabled", func(t *testing.T, e *env) {
		_, err := e.direct(t, options{stack: failingStack(t), rollback: RollbackDisabled})
		wantDiagnosed(t, err, `freshstack/Bad|CREATE_FAILED`)
	})
}

func TestDirectEventPollFailures(t *testing.T) {
	// The direct case of deploy-stack-event-poll-failures.test.ts.
	run(t, "a successful direct deployment is not failed by a throttled stack event poll", func(t *testing.T, e *env) {
		e.f.OnError("DescribeStackEvents", http.StatusBadRequest, `<ErrorResponse><Error><Type>Sender</Type><Code>Throttling</Code><Message>Rate exceeded</Message></Error><RequestId>1</RequestId></ErrorResponse>`)
		e.mustDirect(t, options{})
		if !e.hasMessage(iohost.LevelWarn, "the event log may be incomplete") {
			t.Errorf("messages = %+v, want the warning", e.rec.Messages())
		}
	})
}

func TestDirectPollingInterval(t *testing.T) {
	// The deployStack cases of deploy-stack-polling-interval.test.ts, on the method upstream tests them on, by when the stack's events and status are read after CreateStack.
	pollTimes := func(e *env) (events, stacks *[]time.Duration) {
		created, events, stacks := new(time.Time), new([]time.Duration), new([]time.Duration)
		e.f.Handle("CreateStack", func(c awsfake.Call) awsfake.Response {
			*created = time.Now()
			return e.m.Serve(c)
		})
		e.f.Handle("DescribeStackEvents", func(c awsfake.Call) awsfake.Response {
			if !created.IsZero() {
				*events = append(*events, time.Since(*created))
			}
			return e.m.Serve(c)
		})
		e.f.Handle("DescribeStacks", func(c awsfake.Call) awsfake.Response {
			if !created.IsZero() {
				*stacks = append(*stacks, time.Since(*created))
			}
			return e.m.Serve(c)
		})
		return events, stacks
	}
	run(t, "passes stackEventPollingInterval to the monitor and as the stabilization interval", func(t *testing.T, e *env) {
		events, stacks := pollTimes(e)
		e.mustDirect(t, options{pollingInterval: 10 * time.Second})
		if len(*stacks) < 2 || (*stacks)[1]-(*stacks)[0] != 10*time.Second {
			t.Errorf("status read at %v after creation, want reads 10s apart", *stacks)
		}
		if len(*events) == 0 || (*events)[0] < 10*time.Second {
			t.Errorf("events read at %v after creation, want the first at 10s or later", *events)
		}
	})
	run(t, "monitor defaults to 2 second polling, and stabilization to 5, when stackEventPollingInterval is not set", func(t *testing.T, e *env) {
		events, stacks := pollTimes(e)
		e.mustDirect(t, options{})
		if len(*stacks) < 2 || (*stacks)[1]-(*stacks)[0] != 5*time.Second {
			t.Errorf("status read at %v after creation, want reads 5s apart", *stacks)
		}
		if len(*events) == 0 || (*events)[0] != 2*time.Second {
			t.Errorf("events read at %v after creation, want the first at 2s", *events)
		}
	})
}

// Tests of G.2's fixes, and of what Direct adds to upstream's.

func TestDirectRequests(t *testing.T) {
	run(t, "a new stack is created with its termination protection, a client token and rollback disabled when asked", func(t *testing.T, e *env) {
		stack := writeStack(t, "withouterrors", defaultTargetTemplate, `, "terminationProtection": true`)
		e.mustDirect(t, options{stack: stack, rollback: RollbackDisabled})
		p := e.calls("CreateStack")[0].Params
		awsfake.WantParams(t, e.calls("CreateStack")[0], map[string]string{"EnableTerminationProtection": "true", "DisableRollback": "true", "DeploymentConfig.Mode": "STANDARD", "Capabilities.member.1": "CAPABILITY_IAM"})
		if !strings.HasPrefix(p.Get("ClientRequestToken"), "create") {
			t.Errorf("ClientRequestToken = %q, want create<uuid>", p.Get("ClientRequestToken"))
		}
		if s, _ := e.m.Stack("withouterrors"); !s.TerminationProtection {
			t.Error("stack isn't termination protected")
		}
	})
	run(t, "a new stack without termination protection doesn't send the field", func(t *testing.T, e *env) {
		e.mustDirect(t, options{})
		if p := e.calls("CreateStack")[0].Params; p.Has("EnableTerminationProtection") || p.Has("DisableRollback") {
			t.Errorf("CreateStack = %v, want neither EnableTerminationProtection nor DisableRollback", p)
		}
	})
	run(t, "an update sets termination protection first, and sends an update token", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		stack := writeStack(t, "withouterrors", defaultTargetTemplate, `, "terminationProtection": true`)
		var order []string
		for _, op := range []string{"UpdateTerminationProtection", "UpdateStack"} {
			e.f.Handle(op, func(c awsfake.Call) awsfake.Response {
				order = append(order, op)
				return e.m.Serve(c)
			})
		}
		e.mustDirect(t, options{stack: stack})
		if strings.Join(order, ",") != "UpdateTerminationProtection,UpdateStack" {
			t.Errorf("calls = %v, want termination protection set before the update", order)
		}
		if tok := e.calls("UpdateStack")[0].Params.Get("ClientRequestToken"); !strings.HasPrefix(tok, "update") {
			t.Errorf("ClientRequestToken = %q, want update<uuid>", tok)
		}
	})
	run(t, "a new stack is created with the rollback configuration", func(t *testing.T, e *env) {
		e.mustDirect(t, options{rollbackConf: rollbackConf(15, alarm)})
		awsfake.WantParams(t, e.calls("CreateStack")[0], map[string]string{
			"RollbackConfiguration.RollbackTriggers.member.1.Arn":  alarm,
			"RollbackConfiguration.RollbackTriggers.member.1.Type": "AWS::CloudWatch::Alarm",
			"RollbackConfiguration.MonitoringTimeInMinutes":        "15",
		})
		if s, _ := e.m.Stack("withouterrors"); aws.ToInt32(s.RollbackConfiguration.MonitoringTimeInMinutes) != 15 {
			t.Errorf("stack's rollback configuration = %+v, want the one sent", s.RollbackConfiguration)
		}
	})
	run(t, "an update with no triggers sends an empty list, which removes the stack's", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) {
			s.TemplateBody = defaultTargetTemplate
			s.RollbackConfiguration = rollbackConf(-1, alarm)
		})
		e.mustDirect(t, options{rollbackConf: rollbackConf(-1)})
		c := e.calls("UpdateStack")[0]
		awsfake.WantParams(t, c, map[string]string{"RollbackConfiguration.RollbackTriggers": ""})
		if c.Params.Has("RollbackConfiguration.MonitoringTimeInMinutes") {
			t.Errorf("UpdateStack = %v, want no monitoring time", c.Params)
		}
		if s, _ := e.m.Stack("withouterrors"); len(s.RollbackConfiguration.RollbackTriggers) != 0 {
			t.Errorf("stack's triggers = %+v, want none", s.RollbackConfiguration.RollbackTriggers)
		}
	})
	run(t, "an update without a rollback configuration sends none", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		e.mustDirect(t, options{})
		for k := range e.calls("UpdateStack")[0].Params {
			if strings.HasPrefix(k, "RollbackConfiguration") {
				t.Errorf("UpdateStack sent %s, want no rollback configuration", k)
			}
		}
	})
	run(t, "redeploying with a parameter's deployed value kept is a no-op", func(t *testing.T, e *env) {
		template := `{"Parameters": {"P": {"Type": "String", "Default": "d"}}, "Resources": {"R": {"Type": "Test::Resource::Type"}}}`
		e.givenStackExists(func(s *awsfake.StackSetup) {
			s.TemplateBody = template
			s.Parameters = []types.Parameter{{ParameterKey: aws.String("P"), ParameterValue: aws.String("kept")}}
		})
		d := e.mustDirect(t, options{stack: writeStack(t, "withouterrors", template, "")})
		if !d.NoOp {
			t.Errorf("Direct() = %+v, want a no-op", d)
		}
		awsfake.WantParams(t, e.calls("UpdateStack")[0], map[string]string{"Parameters.member.1.UsePreviousValue": "true"})
	})
	run(t, "a stack with legacy asset metadata is refused before anything is sent", func(t *testing.T, e *env) {
		stack := writeStack(t, "withouterrors", defaultTargetTemplate, "")
		stack.Assets = []cloudassembly.AssetMetadata{{}}
		_, err := e.direct(t, options{stack: stack})
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Code != "LegacyAssetsNotSupported" {
			t.Errorf("Direct() = %v, want LegacyAssetsNotSupported", err)
		}
		if n := len(e.calls("CreateStack")); n != 0 {
			t.Errorf("CreateStack called %d times, want none", n)
		}
	})
}

func TestDirectPausedStack(t *testing.T) {
	// G.2-D2: CloudFormation updates a paused stack only with rollback disabled.
	for _, status := range []string{"CREATE_FAILED", "UPDATE_FAILED", "UPDATE_ROLLBACK_FAILED"} {
		run(t, "a "+status+" stack deployed with rollback needs a rollback first, and nothing is sent", func(t *testing.T, e *env) {
			e.givenStackExists(func(s *awsfake.StackSetup) { s.Status = status })
			res, err := e.direct(t, options{})
			if err != nil {
				t.Fatal(err)
			}
			if r, ok := res.(*NeedsRollbackFirst); !ok || r.Reason != NeedsRollbackForRollback || r.Status != status {
				t.Errorf("Direct() = %#v, want NeedsRollbackFirst for %s", res, status)
			}
			if n := len(e.calls("UpdateStack")) + len(e.calls("UpdateTerminationProtection")); n != 0 {
				t.Errorf("%d updates sent, want none", n)
			}
		})
	}
	run(t, "an UPDATE_FAILED stack deployed with rollback disabled is updated", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.Status = "UPDATE_FAILED" })
		e.mustDirect(t, options{rollback: RollbackDisabled})
		awsfake.WantParams(t, e.calls("UpdateStack")[0], map[string]string{"DisableRollback": "true"})
	})
}

func TestDirectReviewInProgress(t *testing.T) {
	// Upstream sends CreateStack onto the shell, which CloudFormation may refuse.
	run(t, "an empty REVIEW_IN_PROGRESS stack is deleted, then created", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.Status = "REVIEW_IN_PROGRESS"; s.TemplateBody = "" })
		e.mustDirect(t, options{})
		if n := len(e.calls("DeleteStack")); n != 1 {
			t.Errorf("DeleteStack called %d times, want once", n)
		}
		if s, _ := e.m.Stack("withouterrors"); s.Status != "CREATE_COMPLETE" {
			t.Errorf("stack status = %s, want CREATE_COMPLETE", s.Status)
		}
	})
	run(t, "a REVIEW_IN_PROGRESS stack holding change sets is refused, naming them", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.Status = "REVIEW_IN_PROGRESS"; s.TemplateBody = "" })
		e.givenChangeSetExists(awsfake.ChangeSetSetup{Name: "someone-elses", Type: "CREATE"})
		_, err := e.direct(t, options{})
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Kind != cdkerr.KindDeployment || ce.DeploymentCode != "StackHasPendingChangeSets" || !strings.Contains(ce.Msg, "someone-elses") {
			t.Errorf("Direct() = %#v, want StackHasPendingChangeSets naming the change set", err)
		}
		if n := len(e.calls("DeleteStack")) + len(e.calls("CreateStack")); n != 0 {
			t.Errorf("%d stack calls made, want none", n)
		}
	})
}

func TestDirectMonitorStart(t *testing.T) {
	// G.2-D5: the events of a stack Direct creates are all reported, whatever CloudFormation's clock says.
	run(t, "a new stack's events are reported even when stamped before the local clock", func(t *testing.T, e *env) {
		e.f.Handle("CreateStack", func(c awsfake.Call) awsfake.Response {
			r := e.m.Serve(c)
			// CloudFormation's clock is a minute behind.
			e.m.EditStack("withouterrors", func(st *awsfake.FakeStack) {
				for i := range st.Events {
					st.Events[i].Timestamp = aws.Time(st.Events[i].Timestamp.Add(-time.Minute))
				}
			})
			return r
		})
		e.mustDirect(t, options{})
		found := false
		for _, m := range e.rec.Messages() {
			if a, ok := m.Data.(iohost.StackActivity); ok && aws.ToString(a.Event.LogicalResourceId) == "withouterrors" && a.Event.ResourceStatus == types.ResourceStatusCreateInProgress {
				found = true
			}
		}
		if !found {
			t.Errorf("messages = %+v, want the stack's CREATE_IN_PROGRESS reported", e.rec.Messages())
		}
	})
}

func TestDirectCancellation(t *testing.T) {
	// G.10-D4: CreateStack and UpdateStack are sent whole, so a cancellation mid-flight leaves the operation started and known, and the error is the wait's.
	run(t, "a creation cancelled mid-flight", func(t *testing.T, e *env) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		e.f.Handle("CreateStack", func(c awsfake.Call) awsfake.Response {
			cancel()
			return e.m.Serve(c)
		})
		if _, err := e.direct(t, options{ctx: ctx}); !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "stopped waiting for stack withouterrors") {
			t.Errorf("Direct() error = %v, want the context's, from the wait", err)
		}
		if _, ok := e.m.Stack("withouterrors"); !ok {
			t.Error("no stack, want the creation sent")
		}
		wantNoCallsAfter(t, e.f)
	})
	run(t, "an update cancelled mid-flight", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		e.f.Handle("UpdateStack", func(c awsfake.Call) awsfake.Response {
			cancel()
			return e.m.Serve(c)
		})
		if _, err := e.direct(t, options{ctx: ctx, stack: writeStack(t, "withouterrors", defaultTargetTemplate, "")}); !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "stopped waiting for stack withouterrors") {
			t.Errorf("Direct() error = %v, want the context's, from the wait", err)
		}
		wantNoCallsAfter(t, e.f)
	})
	run(t, "a context cancelled before the request sends nothing", func(t *testing.T, e *env) {
		ctx, cancel := context.WithCancel(t.Context())
		e.io = iohelper.New(&cancelHost{Host: e.rec, want: "creating stack", cancel: cancel}, iohost.ActionDeploy)
		if _, err := e.direct(t, options{ctx: ctx}); !errors.Is(err, context.Canceled) {
			t.Errorf("Direct() error = %v, want the context's", err)
		}
		if n := len(e.calls("CreateStack")); n != 0 {
			t.Errorf("%d calls to CreateStack, want none", n)
		}
	})
}
