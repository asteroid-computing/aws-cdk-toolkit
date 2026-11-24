// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package deploy

import (
	"regexp"
	"slices"
	"strconv"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// The tests of upstream's deploy-stack.test.ts from aws-cdk-cli#2045: a change set's description with property values is checked against the deployed template and the artifact's, and completed when it would hide a difference between them.

// changesElement is the Changes element of a DescribeChangeSet response.
var changesElement = regexp.MustCompile(`(?s)<Changes>.*</Changes>`)

// leftOutWithPropertyValues makes DescribeChangeSet with IncludePropertyValues describe no changes, without a warning, as CloudFormation can for a string holding JSON that only gains a key (aws-cdk-cli#2036), and answers every other call as the model does.
func (e *env) leftOutWithPropertyValues() {
	e.f.Handle("DescribeChangeSet", func(c awsfake.Call) awsfake.Response {
		r := e.m.Serve(c)
		if c.Params.Get("IncludePropertyValues") == "true" {
			r.Body = changesElement.ReplaceAllString(r.Body, "")
		}
		return r
	})
}

// jsonWithStackName is the value Stack.toJsonString({ stack: Aws.STACK_NAME, ... }) renders, whose last fragment, after the stack's name, is lastFragment.
func jsonWithStackName(lastFragment string) string {
	return `{"Fn::Join": ["", ["{\"stack\":\"", {"Ref": "AWS::StackName"}, ` + strconv.Quote(lastFragment) + `]]}`
}

// parameterTemplate is a template of one SSM parameter whose value is value, written as JSON.
func parameterTemplate(value string) string {
	return `{"Resources": {"Param": {"Type": "AWS::SSM::Parameter", "Properties": {"Type": "String", "Value": ` + value + `}}}}`
}

// parameterValueChange is the change CloudFormation describes, without property values, for Param's changed value.
var parameterValueChange = types.Change{Type: types.ChangeTypeResource, ResourceChange: &types.ResourceChange{
	Action:            types.ChangeActionModify,
	LogicalResourceId: aws.String("Param"),
	ResourceType:      aws.String("AWS::SSM::Parameter"),
	Replacement:       types.ReplacementFalse,
	Details:           []types.ResourceChangeDetail{{Target: &types.ResourceTargetDefinition{Attribute: types.ResourceAttributeProperties, Name: aws.String("Value"), RequiresRecreation: types.RequiresRecreationNever}, Evaluation: types.EvaluationTypeStatic, ChangeSource: types.ChangeSourceDirectModification}},
}}

// plainDescriptions returns how many times a change set was described without property values.
func (e *env) plainDescriptions() int {
	n := 0
	for _, c := range e.f.CallsTo("DescribeChangeSet") {
		if c.Params.Get("IncludePropertyValues") == "false" {
			n++
		}
	}
	return n
}

func TestChangeSetTemplates(t *testing.T) {
	run(t, "describes the change set again without property values when it would hide a template difference", func(t *testing.T, e *env) {
		// A JSON string built with Stack.toJsonString() gains a key.
		e.givenStackExists(nil)
		e.givenTemplateIs(parameterTemplate(jsonWithStackName(`","a":"1"}`)))
		e.m.OverrideNextChangeSetChanges([]types.Change{parameterValueChange})
		e.leftOutWithPropertyValues()

		// Deploy prepares the change set before showing the approval diff.
		cs, err := e.prepare(t, options{stack: writeStack(t, "withouterrors", parameterTemplate(jsonWithStackName(`","a":"1","b":"2"}`)), ""), noExecute: true})
		if err != nil {
			t.Fatal(err)
		}

		// The change set is described again, and the description, which the approval diff uses, has the change.
		if plain := e.plainDescriptions(); plain != 1 {
			t.Errorf("%d descriptions without property values, want 1", plain)
		}
		if got := cs.Description().Changes; len(got) != 1 || aws.ToString(got[0].ResourceChange.LogicalResourceId) != "Param" || cs.HasNoChanges() {
			t.Errorf("changes = %+v, want Param's", got)
		}
	})
	run(t, "execute-change-set returns replacement-requires-rollback when the description silently leaves the replacement out", func(t *testing.T, e *env) {
		// Renaming the queue, with a name resolved at deploy time, replaces it; the change set's description with property values leaves that out without a warning.
		queueTemplate := func(suffix string) string {
			return `{"Resources": {"Queue4A7E3555": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": {"Fn::Join": ["", [{"Ref": "AWS::StackName"}, "` + suffix + `"]]}}}}}`
		}
		queueReplacement := replacementChange()
		queueReplacement.ResourceChange.Details[0].Target.Name = aws.String("QueueName")
		e.givenStackExists(nil)
		e.givenTemplateIs(queueTemplate("-a"))
		e.givenChangeSetExists(awsfake.ChangeSetSetup{Name: "my-change-set", Status: "CREATE_COMPLETE", Changes: []types.Change{queueReplacement}})
		e.leftOutWithPropertyValues()

		res, err := e.deploy(t, options{stack: writeStack(t, "withouterrors", queueTemplate("-b"), ""), execute: "my-change-set", rollback: RollbackDisabled})
		if _, ok := res.(*ReplacementRequiresRollback); !ok || err != nil {
			t.Errorf("deploy() = %#v, %v; want *ReplacementRequiresRollback", res, err)
		}
		e.wantCalls(t, "ExecuteChangeSet", 0)
	})
	run(t, "a REVIEW_IN_PROGRESS stack's deployed template is empty, without GetTemplate (J.7-D6)", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.Status = "REVIEW_IN_PROGRESS" })
		e.givenChangeSetExists(awsfake.ChangeSetSetup{Name: "my-change-set", Status: "CREATE_COMPLETE", Changes: []types.Change{{Type: types.ChangeTypeResource, ResourceChange: &types.ResourceChange{Action: types.ChangeActionAdd, LogicalResourceId: aws.String("MyResource"), ResourceType: aws.String("Test::Resource::Type")}}}})
		e.mustDeploy(t, options{execute: "my-change-set"})
		e.wantCalls(t, "GetTemplate", 0)
	})
	// The deployed template is read once, before the change set is created: by the skip check, whose read the check against the templates reuses, or, when the skip check refuses before reading it, for the check alone, as upstream's caveat in aws-cdk-cli#2045 says.
	for _, tc := range []struct {
		name string
		o    options
	}{
		{"an ordinary deployment", options{}},
		{"a forced deployment", options{force: true}},
		{"a deployment that isn't executed", options{noExecute: true}},
	} {
		run(t, tc.name+" reads the deployed template once, before creating the change set", func(t *testing.T, e *env) {
			e.givenStackExists(nil)
			if _, err := e.prepare(t, tc.o); err != nil {
				t.Fatal(err)
			}
			e.wantOneReadBeforeCreate(t)
		})
	}
}

// wantOneReadBeforeCreate fails the test unless the deployed template was read once, before the change set was created.
func (e *env) wantOneReadBeforeCreate(t *testing.T) {
	t.Helper()
	var ops []string
	for _, c := range e.f.Calls() {
		if c.Op == "GetTemplate" || c.Op == "CreateChangeSet" {
			ops = append(ops, c.Op)
		}
	}
	if !slices.Equal(ops, []string{"GetTemplate", "CreateChangeSet"}) {
		t.Errorf("calls %v, want the deployed template read once, before the change set is created", ops)
	}
}

func TestValidationChangeSetTemplates(t *testing.T) {
	run(t, "an existing stack's change set is checked against its deployed template, read before the change set is created", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		e.givenTemplateIs(parameterTemplate(jsonWithStackName(`","a":"1"}`)))
		e.m.OverrideNextChangeSetChanges([]types.Change{parameterValueChange})
		e.leftOutWithPropertyValues()
		generated := parameterTemplate(jsonWithStackName(`","a":"1","b":"2"}`))
		opts := e.validationOptions(t, writeStack(t, "withouterrors", generated, ""), StackInputs{Template: cfnstack.TemplateBody{Body: generated}})
		v, err := cfntemplate.ParseJSON([]byte(generated))
		if err != nil {
			t.Fatal(err)
		}
		opts.Generated = v.(*cfntemplate.Object)
		r, err := ValidationChangeSet(t.Context(), opts)
		if err != nil {
			t.Fatal(err)
		}
		e.wantOneReadBeforeCreate(t)
		if plain := e.plainDescriptions(); plain != 1 || len(r.ChangeSet.Changes) != 1 {
			t.Errorf("%d descriptions without property values, changes %+v; want one, and Param's change", plain, r.ChangeSet.Changes)
		}
	})
	for _, tc := range []struct {
		name  string
		setup func(e *env)
	}{
		{"a new stack", func(*env) {}},
		{"a REVIEW_IN_PROGRESS shell", func(e *env) { e.givenStackExists(func(s *awsfake.StackSetup) { s.Status = "REVIEW_IN_PROGRESS" }) }},
	} {
		run(t, tc.name+"'s deployed template is empty, without GetTemplate", func(t *testing.T, e *env) {
			tc.setup(e)
			if _, err := e.validate(t, t.Context(), StackInputs{}); err != nil {
				t.Fatal(err)
			}
			e.wantCalls(t, "GetTemplate", 0)
		})
	}
}
