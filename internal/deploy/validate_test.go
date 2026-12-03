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

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/diagnose"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// Tests of ValidationChangeSet, M.10's change set, against L.1's model: upstream tests createValidationChangeSet only through mocks of it, so these are of M.10-D3's cleanup and the request upstream's code sends.

// validationOptions returns the options of a validation of stack, looked up as the validate action looks it up, without deleting a failed creation.
func (e *env) validationOptions(t *testing.T, stack *cloudassembly.Stack, inputs StackInputs) ValidationChangeSetOptions {
	t.Helper()
	deployed, err := cfnstack.Lookup(t.Context(), e.cfn, stack.StackName, false)
	if err != nil {
		t.Fatal(err)
	}
	d := diagnose.New(diagnose.Options{CFN: e.cfn, IO: e.io, Tracer: diagnose.NewStackTracer(stack), TopLevelStackHierarchicalID: stack.HierarchicalID()})
	if inputs.Template == (cfnstack.TemplateBody{}) {
		inputs.Template = cfnstack.TemplateBody{Body: defaultTargetTemplate}
	}
	return ValidationChangeSetOptions{Target: Target{CFN: e.cfn, IO: e.io, Deployed: deployed, Artifact: stack, Diagnoser: d}, StackInputs: inputs}
}

// validate creates the validation change set of fakeStack with inputs.
func (e *env) validate(t *testing.T, ctx context.Context, inputs StackInputs) (diagnose.Report, error) {
	t.Helper()
	return ValidationChangeSet(ctx, e.validationOptions(t, fakeStack(t), inputs))
}

// earlyValidationError is an early-validation failure of the resource MyResource.
var earlyValidationError = awsfake.EarlyValidationError{LogicalID: "MyResource", ResourceType: "Test::Resource::Type", StatusReason: "Resource with name x already exists", Path: "/Resources/MyResource/Properties/Bar"}

// wantNothingLeft fails the test unless the stack withouterrors is gone, the change set with it.
func (e *env) wantNothingLeft(t *testing.T) {
	t.Helper()
	if s, ok := e.m.Stack("withouterrors"); ok {
		t.Errorf("stack = %s with %d change sets, want it deleted", s.Status, len(s.ChangeSets))
	}
}

// accessDenied is a query-protocol error response refusing a call.
const accessDenied = `<ErrorResponse><Error><Type>Sender</Type><Code>AccessDenied</Code><Message>not allowed</Message></Error><RequestId>1</RequestId></ErrorResponse>`

// refuseOnce makes the next call to op fail with accessDenied, and later calls reach the model.
func (e *env) refuseOnce(op string) {
	refused := false
	e.f.Handle(op, func(c awsfake.Call) awsfake.Response {
		if !refused {
			refused = true
			return awsfake.Response{Status: http.StatusBadRequest, Body: accessDenied}
		}
		return e.m.Serve(c)
	})
}

func TestValidationChangeSetRequest(t *testing.T) {
	run(t, "a new stack's change set is a CREATE with upstream's fields", func(t *testing.T, e *env) {
		params := []types.Parameter{{ParameterKey: aws.String("P"), ParameterValue: aws.String("v")}}
		tags := []types.Tag{{Key: aws.String("k"), Value: aws.String("v")}}
		if _, err := e.validate(t, t.Context(), StackInputs{Parameters: params, Tags: tags, RoleARN: "arn:aws:iam::123456789:role/exec", NotificationARNs: []string{"arn:aws:sns:us-east-1:123456789:topic"}, RollbackConfiguration: &types.RollbackConfiguration{RollbackTriggers: []types.RollbackTrigger{{Arn: aws.String(alarm), Type: aws.String("AWS::CloudWatch::Alarm")}}}}); err != nil {
			t.Fatal(err)
		}
		calls := e.calls("CreateChangeSet")
		if len(calls) != 1 {
			t.Fatalf("%d CreateChangeSet calls, want 1", len(calls))
		}
		name := calls[0].Params.Get("ChangeSetName")
		id, ok := strings.CutPrefix(name, "cdk-validate-")
		if !ok || len(id) != 36 {
			t.Fatalf("ChangeSetName = %q, want cdk-validate-<uuid>", name)
		}
		awsfake.WantParams(t, calls[0], map[string]string{
			"StackName":                          "withouterrors",
			"ChangeSetType":                      "CREATE",
			"Description":                        "CDK Changeset for validation " + id,
			"ClientToken":                        "validate" + id,
			"IncludeNestedStacks":                "true",
			"RoleARN":                            "arn:aws:iam::123456789:role/exec",
			"TemplateBody":                       defaultTargetTemplate,
			"Parameters.member.1.ParameterKey":   "P",
			"Parameters.member.1.ParameterValue": "v",
			"Tags.member.1.Key":                  "k",
			"Tags.member.1.Value":                "v",
			"Capabilities.member.1":              "CAPABILITY_IAM",
			"Capabilities.member.2":              "CAPABILITY_NAMED_IAM",
			"Capabilities.member.3":              "CAPABILITY_AUTO_EXPAND",
		})
		// Upstream's validation sends none of what a deployment's change set adds.
		for _, p := range []string{"NotificationARNs.member.1", "RollbackConfiguration.RollbackTriggers.member.1.Arn", "ImportExistingResources", "DeploymentConfig.Mode", "TemplateURL", "ResourcesToImport"} {
			e.wantNoParam(t, "CreateChangeSet", p)
		}
		// The name is new, so no change set of the same name is deleted first; the lookup comes before.
		if got := ops(e.f.Calls()); got[1] != "CreateChangeSet" {
			t.Errorf("calls = %v, want CreateChangeSet first", got)
		}
	})
	run(t, "an existing stack's change set is an UPDATE, without a role when there is none", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		if _, err := e.validate(t, t.Context(), StackInputs{Template: cfnstack.TemplateBody{URL: "https://bucket.s3.amazonaws.com/t.json"}}); err != nil {
			t.Fatal(err)
		}
		e.wantParam(t, "CreateChangeSet", "ChangeSetType", "UPDATE")
		e.wantParam(t, "CreateChangeSet", "TemplateURL", "https://bucket.s3.amazonaws.com/t.json")
		for _, p := range []string{"RoleARN", "TemplateBody"} {
			e.wantNoParam(t, "CreateChangeSet", p)
		}
	})
	run(t, "a REVIEW_IN_PROGRESS stack's change set is a CREATE", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.Status = "REVIEW_IN_PROGRESS" })
		if _, err := e.validate(t, t.Context(), StackInputs{}); err != nil {
			t.Fatal(err)
		}
		e.wantParam(t, "CreateChangeSet", "ChangeSetType", "CREATE")
	})
}

func TestNewChangeSetEnv(t *testing.T) {
	for _, tc := range []struct {
		status        string // empty for a stack that doesn't exist
		exists        bool
		existedBefore bool
	}{
		{"", false, false},
		{"CREATE_COMPLETE", true, true},
		{"UPDATE_ROLLBACK_COMPLETE", true, true},
		{"REVIEW_IN_PROGRESS", false, true},
		{"DELETE_IN_PROGRESS", false, true},
	} {
		run(t, "status "+tc.status, func(t *testing.T, e *env) {
			if tc.status != "" {
				e.givenStackExists(func(s *awsfake.StackSetup) { s.Status = tc.status })
			}
			deployed, err := cfnstack.Lookup(t.Context(), e.cfn, "withouterrors", false)
			if err != nil {
				t.Fatal(err)
			}
			want := changeSetEnv{exists: tc.exists, existedBefore: tc.existedBefore}
			if got := newChangeSetEnv(deployed); got != want {
				t.Errorf("newChangeSetEnv() = %+v, want %+v", got, want)
			}
		})
	}
}

func TestValidationChangeSetReport(t *testing.T) {
	run(t, "early validation is a problem, not an error, and a new stack is deleted with its change set", func(t *testing.T, e *env) {
		e.m.OverrideNextEarlyValidationErrors(earlyValidationError)
		r, err := e.validate(t, t.Context(), StackInputs{})
		if err != nil {
			t.Fatal(err)
		}
		if r.Diagnosis.Kind != diagnose.Problem || len(r.Diagnosis.Problem.Problems) != 1 || r.Diagnosis.Problem.Problems[0].LogicalID != "MyResource" {
			t.Fatalf("diagnosis = %+v, want the early-validation problem of MyResource", r.Diagnosis)
		}
		if r.ChangeSet == nil || r.ChangeSet.Status != types.ChangeSetStatusFailed {
			t.Errorf("change set = %+v, want the failed one", r.ChangeSet)
		}
		e.wantNothingLeft(t)
		// The change set is deleted by its ARN, the stack too, and the deletion waited for.
		if got, want := ops(e.f.Calls())[1:], []string{"CreateChangeSet", "DescribeChangeSet", "DescribeChangeSet", "DescribeEvents", "DeleteChangeSet", "DeleteStack", "DescribeStacks"}; strings.Join(got[:len(want)], " ") != strings.Join(want, " ") {
			t.Errorf("calls = %v, want them to start %v", got, want)
		}
		if got := e.calls("DeleteChangeSet")[0].Params.Get("ChangeSetName"); !strings.HasPrefix(got, "arn:") {
			t.Errorf("DeleteChangeSet ChangeSetName = %q, want the change set's ARN", got)
		}
		if got := e.calls("DeleteStack")[0].Params.Get("StackName"); !strings.HasPrefix(got, "arn:") {
			t.Errorf("DeleteStack StackName = %q, want the stack's ARN", got)
		}
		if !e.hasMessage(iohost.LevelDebug, "Removing existing change set with name cdk-validate-") {
			t.Error("want the debug message naming the change set by its name")
		}
	})
	run(t, "an existing stack is left as it was, without the change set", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		e.m.OverrideNextEarlyValidationErrors(earlyValidationError)
		r, err := e.validate(t, t.Context(), StackInputs{})
		if err != nil {
			t.Fatal(err)
		}
		if r.Diagnosis.Kind != diagnose.Problem {
			t.Errorf("diagnosis = %+v, want a problem", r.Diagnosis)
		}
		s, ok := e.m.Stack("withouterrors")
		if !ok || s.Status != "CREATE_COMPLETE" || len(s.ChangeSets) != 0 {
			t.Errorf("stack = %+v (found %t), want it CREATE_COMPLETE with no change sets", s.Status, ok)
		}
		e.wantCalls(t, "DeleteStack", 0)
	})
	run(t, "a REVIEW_IN_PROGRESS stack that existed before is kept, with its other change sets", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.Status = "REVIEW_IN_PROGRESS" })
		e.givenChangeSetExists(awsfake.ChangeSetSetup{Name: "someone-elses", Type: "CREATE"})
		if _, err := e.validate(t, t.Context(), StackInputs{}); err != nil {
			t.Fatal(err)
		}
		s, ok := e.m.Stack("withouterrors")
		if !ok || s.Status != "REVIEW_IN_PROGRESS" || len(s.ChangeSets) != 1 || s.ChangeSets[0].Name != "someone-elses" {
			t.Errorf("stack = %+v, want it REVIEW_IN_PROGRESS with someone else's change set only", s)
		}
		e.wantCalls(t, "DeleteStack", 0)
	})
	run(t, "a change set with no changes is no problem", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.TemplateBody = defaultTargetTemplate })
		r, err := e.validate(t, t.Context(), StackInputs{})
		if err != nil {
			t.Fatal(err)
		}
		if r.Diagnosis.Kind != diagnose.NoProblem {
			t.Errorf("diagnosis = %+v, want no problem", r.Diagnosis)
		}
	})
	run(t, "a refused CreateChangeSet fails, with nothing to clean up", func(t *testing.T, e *env) {
		e.f.OnError("CreateChangeSet", http.StatusBadRequest, accessDenied)
		if _, err := e.validate(t, t.Context(), StackInputs{}); err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Errorf("error = %v, want the refusal", err)
		}
		e.wantCalls(t, "DeleteChangeSet", 0)
		e.wantCalls(t, "DeleteStack", 0)
	})
}

func TestValidationChangeSetCleanupFailures(t *testing.T) {
	run(t, "a failed DeleteChangeSet is a warning, and the new stack is still deleted", func(t *testing.T, e *env) {
		e.refuseOnce("DeleteChangeSet")
		if _, err := e.validate(t, t.Context(), StackInputs{}); err != nil {
			t.Fatal(err)
		}
		if !e.hasMessage(iohost.LevelWarn, "Failed to clean up validation change set: ") || !e.hasMessage(iohost.LevelWarn, "not allowed") {
			t.Error("want the warning with the refusal")
		}
		e.wantCalls(t, "DeleteStack", 1)
	})
	run(t, "a failed DeleteStack is a warning, and the deletion is still waited for", func(t *testing.T, e *env) {
		e.refuseOnce("DeleteStack")
		if _, err := e.validate(t, t.Context(), StackInputs{}); err != nil {
			t.Fatal(err)
		}
		if !e.hasMessage(iohost.LevelWarn, "Failed to clean up REVIEW_IN_PROGRESS stack: ") {
			t.Error("want the warning")
		}
		if n := len(e.calls("DescribeStacks")); n == 0 {
			t.Error("want the deletion waited for")
		}
	})
	run(t, "a failed wait for the deletion is a warning", func(t *testing.T, e *env) {
		opts := e.validationOptions(t, fakeStack(t), StackInputs{})
		e.f.OnError("DescribeStacks", http.StatusBadRequest, accessDenied)
		if _, err := ValidationChangeSet(t.Context(), opts); err != nil {
			t.Fatal(err)
		}
		if !e.hasMessage(iohost.LevelWarn, "Failed to wait for REVIEW_IN_PROGRESS stack cleanup: ") {
			t.Error("want the warning")
		}
	})
	run(t, "a host failing a cleanup warning fails the step", func(t *testing.T, e *env) {
		e.refuseOnce("DeleteChangeSet")
		e.io = iohelper.New(&refuseLevel{Host: e.rec, level: iohost.LevelWarn}, iohost.ActionValidate)
		if _, err := e.validate(t, t.Context(), StackInputs{}); err == nil || !strings.Contains(err.Error(), "host refused") {
			t.Errorf("error = %v, want the host's", err)
		}
	})
	run(t, "a host failing the debug message before DeleteChangeSet is a warning", func(t *testing.T, e *env) {
		e.io = iohelper.New(&refuseText{Host: e.rec, text: "Removing existing change set"}, iohost.ActionValidate)
		if _, err := e.validate(t, t.Context(), StackInputs{}); err != nil {
			t.Fatal(err)
		}
		if !e.hasMessage(iohost.LevelWarn, "Failed to clean up validation change set: host refused") {
			t.Error("want the warning with the host's error")
		}
		// The change set wasn't deleted, but the stack was, and with it the change set.
		e.wantCalls(t, "DeleteChangeSet", 0)
		e.wantNothingLeft(t)
	})
}

func TestValidationChangeSetCancellation(t *testing.T) {
	run(t, "a cancelled wait deletes the change set and the new stack", func(t *testing.T, e *env) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := e.validate(t, ctx, StackInputs{})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("error = %v, want the context's", err)
		}
		e.wantNothingLeft(t)
		e.wantCalls(t, "DeleteChangeSet", 1)
		wantNoCallsAfter(t, e.f)
	})
	run(t, "a request cancelled mid-flight is sent whole, and cleaned up", func(t *testing.T, e *env) {
		// G.10-D4: CreateChangeSet is sent under context.WithoutCancel, so the step has the change set's ARN to clean up with.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		opts := e.validationOptions(t, fakeStack(t), StackInputs{})
		e.f.Handle("CreateChangeSet", func(c awsfake.Call) awsfake.Response {
			cancel()
			return e.m.Serve(c)
		})
		if _, err := ValidationChangeSet(ctx, opts); !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want the context's", err)
		}
		e.wantNothingLeft(t)
		wantNoCallsAfter(t, e.f)
	})
	run(t, "a context done before the request creates nothing", func(t *testing.T, e *env) {
		ctx, cancel := context.WithCancel(t.Context())
		opts := e.validationOptions(t, fakeStack(t), StackInputs{})
		cancel()
		if _, err := ValidationChangeSet(ctx, opts); !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want the context's", err)
		}
		e.wantCalls(t, "CreateChangeSet", 0)
	})
}

// refuseLevel is a host that fails the messages of one level.
type refuseLevel struct {
	iohost.Host
	level iohost.Level
}

func (h *refuseLevel) Notify(ctx context.Context, msg iohost.Message) error {
	if msg.Level == h.level {
		return errors.New("host refused " + msg.Text)
	}
	return h.Host.Notify(ctx, msg)
}

// refuseText is a host that fails the messages containing text.
type refuseText struct {
	iohost.Host
	text string
}

func (h *refuseText) Notify(ctx context.Context, msg iohost.Message) error {
	if strings.Contains(msg.Text, h.text) {
		return errors.New("host refused")
	}
	return h.Host.Notify(ctx, msg)
}

func TestChangeSetNameFromARN(t *testing.T) {
	for in, want := range map[string]string{
		"cdk-validate-1": "cdk-validate-1",
		"arn:aws:cloudformation:us-east-1:123456789:changeSet/cdk-validate-1/abc": "cdk-validate-1",
	} {
		if got := changeSetNameFromARN(in); got != want {
			t.Errorf("changeSetNameFromARN(%q) = %q, want %q", in, got, want)
		}
	}
}
