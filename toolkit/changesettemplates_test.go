// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The tests of upstream's actions/diff.test.ts and actions/deploy.test.ts from aws-cdk-cli#2042 and #2045: a change set's description with property values that would hide a difference between the deployed template and the new one is completed by a description without them.
// Upstream's builder fixture stack-with-json-parameter and its spies on readCurrentTemplateWithNestedStacks become assemblies written by hand and stacks set up in the model.

// changesElement is the Changes element of a DescribeChangeSet response.
var changesElement = regexp.MustCompile(`(?s)<Changes>.*</Changes>`)

// leftOutWithPropertyValues makes DescribeChangeSet with IncludePropertyValues of the change sets that match describe no changes, without a warning, as CloudFormation can for a string holding JSON that only gains a key (aws-cdk-cli#2036), and answers every other call as the model does.
func (e *deployEnv) leftOutWithPropertyValues(match func(changeSet string) bool) {
	e.f.Handle("DescribeChangeSet", func(c awsfake.Call) awsfake.Response {
		r := e.m.Serve(c)
		if c.Params.Get("IncludePropertyValues") == "true" && match(c.Params.Get("ChangeSetName")) {
			r.Body = changesElement.ReplaceAllString(r.Body, "")
		}
		return r
	})
}

func anyChangeSet(string) bool { return true }

// jsonWithStackName is the value Stack.toJsonString({ stack: Aws.STACK_NAME, ...values }) renders, the values given as JSON members: upstream's jsonWithStackName.
func jsonWithStackName(members string) map[string]any {
	return map[string]any{"Fn::Join": []any{"", []any{`{"stack":"`, map[string]any{"Ref": "AWS::StackName"}, `",` + members + `}`}}}
}

// jsonParameter is a resource of one SSM parameter whose value is jsonWithStackName(members).
func jsonParameter(members string) map[string]any {
	return map[string]any{"Type": "AWS::SSM::Parameter", "Properties": map[string]any{"Type": "String", "Value": jsonWithStackName(members)}}
}

// parameterValueChange is the change CloudFormation describes, without property values, for a changed SSM parameter value: upstream's parameterValueChange.
func parameterValueChange(logicalID string) types.Change {
	return types.Change{Type: types.ChangeTypeResource, ResourceChange: &types.ResourceChange{
		Action:            types.ChangeActionModify,
		LogicalResourceId: aws.String(logicalID),
		ResourceType:      aws.String("AWS::SSM::Parameter"),
		Replacement:       types.ReplacementFalse,
		Scope:             []types.ResourceAttribute{types.ResourceAttributeProperties},
		Details:           []types.ResourceChangeDetail{{Target: &types.ResourceTargetDefinition{Attribute: types.ResourceAttributeProperties, Name: aws.String("Value"), RequiresRecreation: types.RequiresRecreationNever}, Evaluation: types.EvaluationTypeStatic, ChangeSource: types.ChangeSourceDirectModification}},
	}}
}

// jsonParameterStack writes an assembly whose stack Stack1 has the parameter Param of jsonParameter(members), and returns its directory.
func jsonParameterStack(t *testing.T, members string) string {
	return writeAssembly(t, handStack{id: "Stack1", resources: map[string]any{"Param": jsonParameter(members)}})
}

// deployedWith sets up the stack Stack1 deployed with the parameter Param of jsonParameter(members), or with value as Param's value when it is set.
func (e *deployEnv) deployedWith(t *testing.T, members string, value any) {
	t.Helper()
	param := jsonParameter(members)
	if value != nil {
		param["Properties"].(map[string]any)["Value"] = value
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "deployed.json")
	writeJSON(t, path, map[string]any{"Resources": map[string]any{"Param": param}})
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: string(b)})
}

// wantValueUpdate fails the test unless d shows Param's Value updated.
func wantValueUpdate(t *testing.T, d *cfndiff.TemplateDiff) {
	t.Helper()
	r := resource(t, d, "Param")
	if p, ok := r.Properties.Get("Value"); !ok || !p.IsDifferent() || p.Impact != cfndiff.WillUpdate {
		t.Errorf("Param = %+v, want its Value updated", r)
	}
}

func TestDiffChangeSetTemplatesUpstream(t *testing.T) {
	t.Run("ChangeSet diff shows an added key in JSON built with an intrinsic that CloudFormation silently drops (issue #2036)", func(t *testing.T) {
		e := newDiffEnv(t)
		// The deployed parameter holds the same JSON without key "b".
		e.deployedWith(t, `"a":"1"`, nil)
		e.m.OverrideNextChangeSetChanges([]types.Change{parameterValueChange("Param")})
		// CloudFormation leaves the change out of the IncludePropertyValues description, without a warning, while the plain description still reports it.
		e.leftOutWithPropertyValues(anyChangeSet)
		dir := jsonParameterStack(t, `"a":"1","b":"2"`)
		res := e.mustDiff(t, inDir(dir), DiffOptions{Stacks: all(), Method: &ChangeSetDiff{NoFallback: true}})
		wantValueUpdate(t, res.Stacks[0].Diff)
		if msg := oneMessage(t, e.rec, iohost.ToolkitI4001.ID); !strings.Contains(msg.Text, "✨ Number of stacks with differences: 1") {
			t.Errorf("CDK_TOOLKIT_I4001 = %q", msg.Text)
		}
	})
	t.Run("ChangeSet diff still hides a rewrite that resolves to the same value, Fn::Sub to Fn::Join", func(t *testing.T) {
		e := newDiffEnv(t)
		// The deployed parameter builds the same JSON with Fn::Sub instead of Fn::Join, and CloudFormation reports no change, with or without property values.
		e.deployedWith(t, "", map[string]any{"Fn::Sub": `{"stack":"${AWS::StackName}","a":"1","b":"2"}`})
		e.m.OverrideNextChangeSetChanges([]types.Change{})
		e.m.OverrideNextChangeSetStatus("CREATE_COMPLETE", "", "AVAILABLE")
		dir := jsonParameterStack(t, `"a":"1","b":"2"`)
		res := e.mustDiff(t, inDir(dir), DiffOptions{Stacks: all(), Method: &ChangeSetDiff{NoFallback: true}})
		// The plain description was consulted, and the textual difference stays hidden.
		var plain int
		for _, c := range e.f.CallsTo("DescribeChangeSet") {
			if c.Params.Get("IncludePropertyValues") == "false" {
				plain++
			}
		}
		if plain != 1 {
			t.Errorf("%d descriptions without property values, want 1", plain)
		}
		if n := res.Stacks[0].Diff.DifferenceCount(); n != 0 {
			t.Errorf("%d differences, want none", n)
		}
		if msg := oneMessage(t, e.rec, iohost.ToolkitI4001.ID); !strings.Contains(msg.Text, "✨ Number of stacks with differences: 0") {
			t.Errorf("CDK_TOOLKIT_I4001 = %q", msg.Text)
		}
	})
	t.Run("ChangeSet diff shows an added key in JSON in a nested stack that CloudFormation silently drops (issue #2036)", func(t *testing.T) {
		const nestedARN = "arn:aws:cloudformation:us-east-1:123456789012:stack/Stack1-NestedStack-ABC/abc"
		e := newDiffEnv(t)
		// A nested stack whose parameter gains key "b".
		dir := writeAssembly(t, handStack{id: "Stack1", resources: map[string]any{"NestedStack": map[string]any{"Type": "AWS::CloudFormation::Stack", "Properties": map[string]any{"TemplateURL": "url"}, "Metadata": map[string]any{"aws:asset:path": "NestedStack.nested.template.json"}}}})
		writeJSON(t, filepath.Join(dir, "NestedStack.nested.template.json"), map[string]any{"Resources": map[string]any{"Param": jsonParameter(`"a":"1","b":"2"`)}})
		writeJSON(t, filepath.Join(dir, "deployed.nested.json"), map[string]any{"Resources": map[string]any{"Param": jsonParameter(`"a":"1"`)}})
		root, err := os.ReadFile(filepath.Join(dir, "Stack1.template.json"))
		if err != nil {
			t.Fatal(err)
		}
		nested, err := os.ReadFile(filepath.Join(dir, "deployed.nested.json"))
		if err != nil {
			t.Fatal(err)
		}
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: string(root), PhysicalIDs: map[string]string{"NestedStack": nestedARN}})
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1-NestedStack-ABC", ID: nestedARN, TemplateBody: string(nested)})
		// The root change set reports the nested stack update, and the nested change set leaves the parameter change out of its IncludePropertyValues description.
		nestedCS := e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "Stack1-NestedStack-ABC", Name: "nested", Changes: []types.Change{parameterValueChange("Param")}, IncludeNestedStacks: true})
		e.m.OverrideNextChangeSetChanges([]types.Change{{Type: types.ChangeTypeResource, ResourceChange: &types.ResourceChange{Action: types.ChangeActionModify, LogicalResourceId: aws.String("NestedStack"), PhysicalResourceId: aws.String(nestedARN), ResourceType: aws.String("AWS::CloudFormation::Stack"), ChangeSetId: aws.String(nestedCS)}}})
		e.leftOutWithPropertyValues(func(changeSet string) bool { return changeSet == nestedCS })
		res := e.mustDiff(t, inDir(dir), DiffOptions{Stacks: all(), Method: &ChangeSetDiff{NoFallback: true}})
		// The nested diff shows the change.
		if n := res.Stacks[0].Nested; len(n) != 1 || n[0].PhysicalName != "Stack1-NestedStack-ABC" {
			t.Fatalf("nested diffs = %+v, want Stack1-NestedStack-ABC's", n)
		}
		wantValueUpdate(t, res.Stacks[0].Nested[0].Diff)
	})
}

func TestDeployChangeSetTemplatesUpstream(t *testing.T) {
	t.Run("execute-change-set describes the change set with the deployed template, so the approval diff can be completed (#2036)", func(t *testing.T) {
		e := newDeployEnv(t)
		e.deployedWith(t, `"a":"1"`, nil)
		dir := jsonParameterStack(t, `"a":"1","b":"2"`)
		body, err := os.ReadFile(filepath.Join(dir, "Stack1.template.json"))
		if err != nil {
			t.Fatal(err)
		}
		e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "Stack1", Name: "my-change-set", TemplateBody: string(body), Changes: []types.Change{parameterValueChange("Param")}})
		e.leftOutWithPropertyValues(anyChangeSet)
		if _, err := e.deploy(t, inDir(dir), DeployOptions{Method: &ExecuteChangeSetDeployment{Name: "my-change-set"}}); err != nil {
			t.Fatal(err)
		}
		// The approval's change set has the change the description with property values left out.
		reqs := e.rec.WithCode(iohost.ToolkitI5060.ID)
		if len(reqs) != 1 {
			t.Fatalf("%d CDK_TOOLKIT_I5060 requests, want 1", len(reqs))
		}
		p, ok := reqs[0].Data.(iohost.DeployConfirmationRequest)
		if !ok || p.ChangeSet == nil || len(p.ChangeSet.Changes) != 1 || aws.ToString(p.ChangeSet.Changes[0].ResourceChange.LogicalResourceId) != "Param" {
			t.Errorf("CDK_TOOLKIT_I5060 data %#v, want the change set with Param's change", reqs[0].Data)
		}
	})
}

// An existing change set on a paused stack is executed after the stack is rolled back, by a pass that looks the stack up again and reads its deployed template again, since the rollback changed both.
func TestDeployExecuteChangeSetAfterRollback(t *testing.T) {
	e := newDeployEnv(t)
	e.paused("Stack1", "UPDATE_FAILED")
	e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "Stack1", Name: "my-change-set", TemplateBody: `{"Resources": {"New": {"Type": "Test::Resource::Type"}}}`, Changes: []types.Change{{Type: types.ChangeTypeResource, ResourceChange: &types.ResourceChange{Action: types.ChangeActionAdd, LogicalResourceId: aws.String("New"), ResourceType: aws.String("Test::Resource::Type")}}}})
	if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{Method: &ExecuteChangeSetDeployment{Name: "my-change-set"}}); err != nil {
		t.Fatal(err)
	}
	rollback, execute := e.opIndex("RollbackStack", anyCall), e.opIndex("ExecuteChangeSet", anyCall)
	if rollback < 0 || execute < rollback {
		t.Fatalf("RollbackStack at call %d, ExecuteChangeSet at %d; want a rollback, then the execution", rollback, execute)
	}
	var lookups, reads int
	for _, c := range e.f.Calls()[rollback:execute] {
		switch {
		case c.Op == "DescribeStacks" && c.Params.Get("StackName") == "Stack1":
			lookups++
		case c.Op == "GetTemplate":
			reads++
		}
	}
	// The rollback's own wait reads the stack too, so lookups alone don't show the pass's; but a pass acting on the stack as it was before the rollback would find it still paused, and fail the loop, so the deployment's success does.
	if lookups == 0 || reads != 1 {
		t.Errorf("%d lookups of Stack1 and %d reads of its template between the rollback and the execution, want some and 1", lookups, reads)
	}
	if n := len(e.f.CallsTo("ExecuteChangeSet")); n != 1 {
		t.Errorf("%d ExecuteChangeSet calls, want 1", n)
	}
}

// J.7-D6: the change set prepared for a new stack, on its REVIEW_IN_PROGRESS shell, is checked, for the approval and the execution, against an empty deployed template, without GetTemplate.
func TestDeployExecuteChangeSetOnShell(t *testing.T) {
	e := newDeployEnv(t)
	dir := jsonParameterStack(t, `"a":"1"`)
	body, err := os.ReadFile(filepath.Join(dir, "Stack1.template.json"))
	if err != nil {
		t.Fatal(err)
	}
	e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", Status: "REVIEW_IN_PROGRESS"})
	e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "Stack1", Name: "my-change-set", Type: "CREATE", TemplateBody: string(body), Changes: []types.Change{{Type: types.ChangeTypeResource, ResourceChange: &types.ResourceChange{Action: types.ChangeActionAdd, LogicalResourceId: aws.String("Param"), ResourceType: aws.String("AWS::SSM::Parameter")}}}})
	if _, err := e.deploy(t, inDir(dir), DeployOptions{Method: &ExecuteChangeSetDeployment{Name: "my-change-set"}}); err != nil {
		t.Fatal(err)
	}
	if n := len(e.f.CallsTo("GetTemplate")); n != 0 {
		t.Errorf("%d GetTemplate calls, want none", n)
	}
	if n := len(e.f.CallsTo("ExecuteChangeSet")); n != 1 {
		t.Errorf("%d ExecuteChangeSet calls, want 1", n)
	}
}
