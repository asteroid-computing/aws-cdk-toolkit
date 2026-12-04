// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package deploy

import (
	"context"
	"errors"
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

// Tests of DiffChangeSet, J.6's change set, against L.1's model: upstream tests createDiffChangeSet through the diff action's tests, which the toolkit's port runs, so these are of the request upstream's code sends and J.6-D7's cleanup.

// diffChangeSet creates the diff change set of fakeStack with inputs and the other options in opts, and, when that succeeds, cleans it up as the diff action does once it has read it, and returns its description.
func (e *env) diffChangeSet(t *testing.T, ctx context.Context, opts DiffChangeSetOptions) (*cloudformation.DescribeChangeSetOutput, error) {
	t.Helper()
	v := e.validationOptions(t, fakeStack(t), opts.StackInputs)
	opts.Target, opts.StackInputs = v.Target, v.StackInputs
	c, err := DiffChangeSet(ctx, opts)
	if err != nil {
		return nil, err
	}
	return c.Description(), c.Cleanup(ctx)
}

func TestDiffChangeSetRequest(t *testing.T) {
	run(t, "a new stack's change set is a CREATE with upstream's fields", func(t *testing.T, e *env) {
		params := []types.Parameter{{ParameterKey: aws.String("P"), ParameterValue: aws.String("v")}}
		tags := []types.Tag{{Key: aws.String("k"), Value: aws.String("v")}}
		if _, err := e.diffChangeSet(t, t.Context(), DiffChangeSetOptions{StackInputs: StackInputs{Parameters: params, Tags: tags, RoleARN: "arn:aws:iam::123456789:role/exec", NotificationARNs: []string{"arn:aws:sns:us-east-1:123456789:topic"}, RollbackConfiguration: &types.RollbackConfiguration{RollbackTriggers: []types.RollbackTrigger{{Arn: aws.String(alarm), Type: aws.String("AWS::CloudWatch::Alarm")}}}}}); err != nil {
			t.Fatal(err)
		}
		calls := e.calls("CreateChangeSet")
		if len(calls) != 1 {
			t.Fatalf("%d CreateChangeSet calls, want 1", len(calls))
		}
		name := calls[0].Params.Get("ChangeSetName")
		id, ok := strings.CutPrefix(name, "cdk-diff-change-set-")
		if !ok || len(id) != 36 {
			t.Fatalf("ChangeSetName = %q, want cdk-diff-change-set-<uuid>", name)
		}
		awsfake.WantParams(t, calls[0], map[string]string{
			"StackName":                          "withouterrors",
			"ChangeSetType":                      "CREATE",
			"Description":                        "CDK Changeset for diff " + id,
			"ClientToken":                        "diff" + id,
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
		for _, p := range []string{"NotificationARNs.member.1", "RollbackConfiguration.RollbackTriggers.member.1.Arn", "ImportExistingResources", "DeploymentConfig.Mode", "TemplateURL", "ResourcesToImport"} {
			e.wantNoParam(t, "CreateChangeSet", p)
		}
		// A new stack has no change set of the same name to delete first.
		e.wantCalls(t, "DeleteChangeSet", 1)
		if !e.hasMessage(iohost.LevelInfo, "Hold on while we create a read-only change set") {
			t.Error("want upstream's info before the change set is created")
		}
	})
	run(t, "an existing stack's change set is an UPDATE, after the change set of its name is deleted", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		e.givenChangeSetExists(awsfake.ChangeSetSetup{Name: "my-diff"})
		if _, err := e.diffChangeSet(t, t.Context(), DiffChangeSetOptions{Name: "my-diff", ImportExistingResources: true}); err != nil {
			t.Fatal(err)
		}
		e.wantParam(t, "CreateChangeSet", "ChangeSetType", "UPDATE")
		e.wantParam(t, "CreateChangeSet", "ChangeSetName", "my-diff")
		e.wantParam(t, "CreateChangeSet", "ImportExistingResources", "true")
		if got := ops(e.f.Calls()); strings.Join(got[1:3], " ") != "DeleteChangeSet CreateChangeSet" {
			t.Errorf("calls = %v, want the change set of the name deleted before the new one is created", got)
		}
		if got := e.calls("DeleteChangeSet")[0].Params.Get("ChangeSetName"); got != "my-diff" {
			t.Errorf("first DeleteChangeSet ChangeSetName = %q, want my-diff", got)
		}
	})
	for _, status := range []string{"REVIEW_IN_PROGRESS", "DELETE_IN_PROGRESS"} {
		run(t, "a "+status+" stack's change set is a CREATE", func(t *testing.T, e *env) {
			e.givenStackExists(func(s *awsfake.StackSetup) { s.Status = status })
			_, _ = e.diffChangeSet(t, t.Context(), DiffChangeSetOptions{})
			e.wantParam(t, "CreateChangeSet", "ChangeSetType", "CREATE")
		})
	}
}

func TestDiffChangeSetResult(t *testing.T) {
	run(t, "the description has the changes, and the change set and the new stack are deleted", func(t *testing.T, e *env) {
		cs, err := e.diffChangeSet(t, t.Context(), DiffChangeSetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(cs.Changes) != 1 || aws.ToString(cs.Changes[0].ResourceChange.LogicalResourceId) != "MyResource" {
			t.Errorf("changes = %+v, want MyResource's addition", cs.Changes)
		}
		e.wantNothingLeft(t)
		// Described with property values, as the overlay needs them.
		if got := e.calls("DescribeChangeSet")[0].Params.Get("IncludePropertyValues"); got != "true" {
			t.Errorf("IncludePropertyValues = %q, want true", got)
		}
	})
	run(t, "an existing stack keeps its state, without the change set", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		if _, err := e.diffChangeSet(t, t.Context(), DiffChangeSetOptions{}); err != nil {
			t.Fatal(err)
		}
		s, ok := e.m.Stack("withouterrors")
		if !ok || s.Status != "CREATE_COMPLETE" || len(s.ChangeSets) != 0 {
			t.Errorf("stack = %s with %d change sets (found %t), want it CREATE_COMPLETE with none", s.Status, len(s.ChangeSets), ok)
		}
		e.wantCalls(t, "DeleteStack", 0)
	})
	run(t, "a failed change set warns, fails with its diagnosis, and is cleaned up", func(t *testing.T, e *env) {
		e.m.OverrideNextEarlyValidationErrors(earlyValidationError)
		_, err := e.diffChangeSet(t, t.Context(), DiffChangeSetOptions{})
		if !errors.Is(err, cdkerr.ErrDeployment) {
			t.Errorf("error = %v, want the diagnosis' deployment error", err)
		}
		if !e.hasMessage(iohost.LevelWarn, "Change set arn:") || !e.hasMessage(iohost.LevelWarn, " failed: ") {
			t.Error("want upstream's warning naming the change set by its ARN")
		}
		e.wantNothingLeft(t)
	})
	// J.6-D7: a REVIEW_IN_PROGRESS stack holding someone else's change set, such as one cdk deploy --method=prepare-change-set left, is kept with it, where upstream deletes the stack.
	run(t, "a REVIEW_IN_PROGRESS stack holding another change set is kept, with it (J.6-D7)", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.Status = "REVIEW_IN_PROGRESS" })
		e.givenChangeSetExists(awsfake.ChangeSetSetup{Name: "cdk-deploy-change-set", Type: "CREATE"})
		if _, err := e.diffChangeSet(t, t.Context(), DiffChangeSetOptions{}); err != nil {
			t.Fatal(err)
		}
		s, ok := e.m.Stack("withouterrors")
		if !ok || s.Status != "REVIEW_IN_PROGRESS" || len(s.ChangeSets) != 1 || s.ChangeSets[0].Name != "cdk-deploy-change-set" {
			t.Errorf("stack = %+v, want it REVIEW_IN_PROGRESS with the prepared change set only", s)
		}
		e.wantCalls(t, "DeleteStack", 0)
	})
	run(t, "an empty REVIEW_IN_PROGRESS stack is deleted, and the deletion waited for", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.Status = "REVIEW_IN_PROGRESS" })
		if _, err := e.diffChangeSet(t, t.Context(), DiffChangeSetOptions{}); err != nil {
			t.Fatal(err)
		}
		e.wantNothingLeft(t)
	})
}

func TestDiffChangeSetCancellation(t *testing.T) {
	run(t, "a cancelled wait deletes the change set and the new stack", func(t *testing.T, e *env) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := e.diffChangeSet(t, ctx, DiffChangeSetOptions{})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("error = %v, want the context's", err)
		}
		e.wantNothingLeft(t)
		wantNoCallsAfter(t, e.f)
	})
	run(t, "a context done before the request creates nothing", func(t *testing.T, e *env) {
		ctx, cancel := context.WithCancel(t.Context())
		v := e.validationOptions(t, fakeStack(t), StackInputs{})
		cancel()
		if _, err := DiffChangeSet(ctx, DiffChangeSetOptions{Target: v.Target, StackInputs: v.StackInputs}); !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want the context's", err)
		}
		e.wantCalls(t, "CreateChangeSet", 0)
	})
}
