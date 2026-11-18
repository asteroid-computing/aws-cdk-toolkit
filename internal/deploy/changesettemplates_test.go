// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package deploy

import (
	"regexp"
	"strconv"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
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

func TestChangeSetTemplates(t *testing.T) {
	run(t, "describes the change set again without property values when it would hide a template difference", func(t *testing.T, e *env) {
		// A JSON string built with Stack.toJsonString() gains a key.
		json := func(lastFragment string) string {
			return `{"Fn::Join": ["", ["{\"stack\":\"", {"Ref": "AWS::StackName"}, ` + strconv.Quote(lastFragment) + `]]}`
		}
		parameterTemplate := func(value string) string {
			return `{"Resources": {"Param": {"Type": "AWS::SSM::Parameter", "Properties": {"Type": "String", "Value": ` + value + `}}}}`
		}
		parameterValueChange := types.Change{Type: types.ChangeTypeResource, ResourceChange: &types.ResourceChange{
			Action:            types.ChangeActionModify,
			LogicalResourceId: aws.String("Param"),
			ResourceType:      aws.String("AWS::SSM::Parameter"),
			Replacement:       types.ReplacementFalse,
			Details:           []types.ResourceChangeDetail{{Target: &types.ResourceTargetDefinition{Attribute: types.ResourceAttributeProperties, Name: aws.String("Value"), RequiresRecreation: types.RequiresRecreationNever}, Evaluation: types.EvaluationTypeStatic, ChangeSource: types.ChangeSourceDirectModification}},
		}}
		e.givenStackExists(nil)
		e.givenTemplateIs(parameterTemplate(json(`","a":"1"}`)))
		e.m.OverrideNextChangeSetChanges([]types.Change{parameterValueChange})
		e.leftOutWithPropertyValues()

		// Deploy prepares the change set before showing the approval diff.
		cs, err := e.prepare(t, options{stack: writeStack(t, "withouterrors", parameterTemplate(json(`","a":"1","b":"2"}`)), ""), noExecute: true})
		if err != nil {
			t.Fatal(err)
		}

		// The change set is described again, and the description, which the approval diff uses, has the change.
		var plain int
		for _, c := range e.f.CallsTo("DescribeChangeSet") {
			if c.Params.Get("IncludePropertyValues") == "false" {
				plain++
			}
		}
		if plain != 1 {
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
}
