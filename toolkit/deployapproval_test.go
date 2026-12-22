// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The tests of upstream's actions/deploy.test.ts for the approval's diff, 80 to 225, against the AWS fake's CloudFormation model rather than mocks of Deployments, then the approval's nested stacks, its reads and its methods.
// Upstream's spies on readCurrentTemplateWithNestedStacks become stacks set up in the model.

// approval returns the deployment's only CDK_TOOLKIT_I5060 request and its payload, failing the test unless there is exactly one.
func (e *deployEnv) approval(t *testing.T) (iohost.Message, iohost.DeployConfirmationRequest) {
	t.Helper()
	reqs := e.rec.WithCode(iohost.ToolkitI5060.ID)
	if len(reqs) != 1 {
		t.Fatalf("%d CDK_TOOLKIT_I5060 requests, want 1", len(reqs))
	}
	p, ok := iohost.ToolkitI5060.Data(reqs[0])
	if !ok {
		t.Fatalf("CDK_TOOLKIT_I5060 data = %#v", reqs[0].Data)
	}
	return reqs[0], p
}

// mustDeploy deploys src, failing the test on an error.
func (e *deployEnv) mustDeploy(t *testing.T, src func(t *testing.T) Source, opts DeployOptions) {
	t.Helper()
	if _, err := e.deploy(t, src, opts); err != nil {
		t.Fatal(err)
	}
}

// declined makes the deployment's approval declined, so that a test reads the request without deploying.
func (e *deployEnv) declined() {
	e.rec.Responses = map[string]any{iohost.ToolkitI5060.ID: false}
}

func TestDeployApprovalUpstream(t *testing.T) {
	t.Run("request response contains security diff", func(t *testing.T) {
		e := newDeployEnv(t)
		e.mustDeploy(t, stripped("stack-with-role"), DeployOptions{})
		req, p := e.approval(t)
		const table = `Stack Stack1
IAM Statement Changes
┌───┬─────────────┬────────┬────────────────┬───────────┬───────────┬─────────────┐
│   │ Resource    │ Effect │ Action         │ Principal │ Condition │ Defined in  │
├───┼─────────────┼────────┼────────────────┼───────────┼───────────┼─────────────┤
│ + │ ${Role.Arn} │ Allow  │ sts:AssumeRole │ AWS:arn   │           │ Stack1/Role │
└───┴─────────────┴────────┴────────────────┴───────────┴───────────┴─────────────┘
`
		if !strings.Contains(req.Text, table) || !strings.Contains(req.Text, "Do you wish to deploy these changes?") || req.Action != iohost.ActionDeploy || req.Level != iohost.LevelInfo {
			t.Errorf("CDK_TOOLKIT_I5060 = %+v, want the security diff", req)
		}
		if p.Motivation != "Stack includes security-sensitive updates" || p.PermissionChangeType != cfndiff.PermissionChangeBroadening {
			t.Errorf("motivation %q and permission change %q, want the security-sensitive updates, broadening", p.Motivation, p.PermissionChangeType)
		}
		role := resource(t, p.TemplateDiffs.Diff, "Role1ABCC5F0")
		if r, _ := role.New.(*cfntemplate.Object); r == nil || role.NewType != "AWS::IAM::Role" || member(r, "Properties") == nil {
			t.Errorf("the role's difference = %+v, want its addition with its properties", role)
		}
	})
	t.Run("request response contains stack diff when there are no security changes", func(t *testing.T) {
		e := newDeployEnv(t)
		e.mustDeploy(t, stripped("stack-with-bucket"), DeployOptions{})
		req, p := e.approval(t)
		if !strings.Contains(req.Text, "AWS::S3::Bucket") || !strings.Contains(req.Text, "Do you wish to deploy these changes?") {
			t.Errorf("CDK_TOOLKIT_I5060 text:\n%s\nwant the stack diff", req.Text)
		}
		if p.Motivation != "Stack includes updates" || p.PermissionChangeType != cfndiff.PermissionChangeNone {
			t.Errorf("motivation %q and permission change %q, want the updates, none", p.Motivation, p.PermissionChangeType)
		}
	})
	t.Run("request message puts the diff in front of the motivation", func(t *testing.T) {
		e := newDeployEnv(t)
		e.mustDeploy(t, stripped("stack-with-bucket"), DeployOptions{})
		req, p := e.approval(t)
		i := strings.LastIndex(req.Text, p.Motivation)
		if i < 0 || !strings.Contains(req.Text[:i], "AWS::S3::Bucket") || req.Text[i:] != p.Motivation+". Do you wish to deploy these changes?" {
			t.Errorf("CDK_TOOLKIT_I5060 text:\n%s\nwant the diff, then the motivation and the question", req.Text)
		}
	})
	t.Run("request response contains destructive changes", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: `{"Resources": {"OldTopic": {"Type": "AWS::SNS::Topic", "Metadata": {"aws:cdk:path": "Stack1/OldTopic/Resource"}}}}`})
		e.mustDeploy(t, stripped("stack-with-bucket"), DeployOptions{})
		_, p := e.approval(t)
		wantDestructive(t, p.DestructiveChanges, iohost.DestructiveChange{StackName: "Stack1", LogicalID: "OldTopic", ResourceType: "AWS::SNS::Topic", ConstructPath: "Stack1/OldTopic/Resource", Impact: cfndiff.WillDestroy})
	})
	t.Run("request response contains destructive changes in nested stacks", func(t *testing.T) {
		e := newDeployEnv(t)
		e.deployNestedStack(t, `{"Resources": {"NestedTopic": {"Type": "AWS::SNS::Topic"}}}`)
		e.declined()
		_, _ = e.deploy(t, nestedChanged(false), DeployOptions{})
		_, p := e.approval(t)
		if !slices.ContainsFunc(p.DestructiveChanges, func(c iohost.DestructiveChange) bool {
			return c.StackName == "Parent-NestedNestedStack-ABC123" && c.LogicalID == "NestedTopic" && c.Impact == cfndiff.WillDestroy
		}) {
			t.Errorf("destructive changes %+v, want the nested stack's topic destroyed", p.DestructiveChanges)
		}
	})
	t.Run("request response has no destructive changes for a new stack", func(t *testing.T) {
		e := newDeployEnv(t)
		e.mustDeploy(t, stripped("stack-with-bucket"), DeployOptions{})
		if _, p := e.approval(t); len(p.DestructiveChanges) != 0 {
			t.Errorf("destructive changes %+v, want none", p.DestructiveChanges)
		}
	})
}

// nestedChanged returns a source of the nested-stack fixture whose parent holds one more resource, so that it isn't skipped, as a changed nested template's new URL would make it, and whose nested stack also holds a role when role is set.
func nestedChanged(role bool) func(t *testing.T) Source {
	return edited("nested-stack", func(t *testing.T, dir string) {
		mustEditJSON(t, filepath.Join(dir, "Parent.template.json"), func(m map[string]any) {
			m["Resources"].(map[string]any)["Marker"] = map[string]any{"Type": "AWS::CloudFormation::WaitConditionHandle"}
		})
		if !role {
			return
		}
		mustEditJSON(t, filepath.Join(dir, "ParentNested1E9B6DEA.nested.template.json"), func(m map[string]any) {
			m["Resources"].(map[string]any)["NestedRole"] = map[string]any{"Type": "AWS::IAM::Role", "Properties": map[string]any{"AssumeRolePolicyDocument": map[string]any{"Version": "2012-10-17", "Statement": []any{map[string]any{"Effect": "Allow", "Principal": map[string]any{"Service": "ec2.amazonaws.com"}, "Action": "sts:AssumeRole"}}}}}
		})
	})
}

// nestedSynthesized returns the nested-stack fixture's nested template, as synthesized.
func nestedSynthesized(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(fixtureFile(t, "nested-stack", "ParentNested1E9B6DEA.nested.template.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDeployApproval(t *testing.T) {
	t.Run("a role added inside a nested stack broadens permissions and is in the question", func(t *testing.T) {
		e := newDeployEnv(t)
		e.deployNestedStack(t, nestedSynthesized(t))
		e.declined()
		_, _ = e.deploy(t, nestedChanged(true), DeployOptions{})
		req, p := e.approval(t)
		if p.PermissionChangeType != cfndiff.PermissionChangeBroadening || p.Motivation != "Stack includes security-sensitive updates" {
			t.Errorf("permission change %q and motivation %q, want broadening, the security-sensitive updates", p.PermissionChangeType, p.Motivation)
		}
		if !strings.Contains(req.Text, "Stack Parent-NestedNestedStack-ABC123") || !strings.Contains(req.Text, "${NestedRole.Arn}") {
			t.Errorf("CDK_TOOLKIT_I5060 text:\n%s\nwant the nested stack's role", req.Text)
		}
		if len(p.TemplateDiffs.Nested) != 1 {
			t.Fatalf("diffs %+v, want the nested stack's", p.TemplateDiffs)
		}
		resource(t, p.TemplateDiffs.Nested[0].Diff, "NestedRole")
	})
	t.Run("the deployed templates are read once, with the skip check's read of the root", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: `{"Resources": {"OldTopic": {"Type": "AWS::SNS::Topic"}}}`})
		e.mustDeploy(t, stripped("stack-with-bucket"), DeployOptions{})
		e.approval(t)
		if n := len(e.f.CallsTo("GetTemplate")); n != 1 {
			t.Errorf("%d GetTemplate calls, want 1", n)
		}
	})
	t.Run("a skipped stack reads no nested template", func(t *testing.T) {
		e := newDeployEnv(t)
		e.deployNestedStack(t, nestedSynthesized(t))
		e.from = len(e.f.Calls())
		e.mustDeploy(t, fixture("nested-stack"), DeployOptions{})
		if got := e.calls("CreateChangeSet", "ListStackResources"); len(got) != 0 {
			t.Errorf("calls %v, want the deployment skipped, without reading its nested stacks", got)
		}
		for _, c := range e.f.Calls()[e.from:] {
			if c.Op == "GetTemplate" && c.Params.Get("StackName") != "Parent" {
				t.Errorf("GetTemplate of %s, want only the root's, for the skip check", c.Params.Get("StackName"))
			}
		}
	})
	t.Run("a direct deployment's approval has the template diff and no change set", func(t *testing.T) {
		e := newDeployEnv(t)
		e.mustDeploy(t, stripped("stack-with-bucket"), DeployOptions{Method: &DirectDeployment{}})
		_, p := e.approval(t)
		if p.ChangeSet != nil {
			t.Errorf("change set %v, want none", p.ChangeSet)
		}
		wantAddition(t, resource(t, p.TemplateDiffs.Diff, "MyBucketF68F3FF0"), bucketAddition)
	})
	t.Run("an existing change set's approval diffs a new stack against an empty template, without GetTemplate", func(t *testing.T) {
		e := newDeployEnv(t)
		e.mustDeploy(t, stripped("stack-with-bucket"), DeployOptions{Method: &ChangeSetDeployment{Name: "prepared", NoExecute: true}})
		e.from = len(e.f.Calls())
		asked := len(e.rec.WithCode(iohost.ToolkitI5060.ID))
		e.mustDeploy(t, stripped("stack-with-bucket"), DeployOptions{Method: &ExecuteChangeSetDeployment{Name: "prepared"}})
		reqs := e.rec.WithCode(iohost.ToolkitI5060.ID)[asked:]
		if len(reqs) != 1 {
			t.Fatalf("%d CDK_TOOLKIT_I5060 requests, want 1", len(reqs))
		}
		p, _ := iohost.ToolkitI5060.Data(reqs[0])
		if p.ChangeSet == nil {
			t.Error("want the existing change set")
		}
		wantAddition(t, resource(t, p.TemplateDiffs.Diff, "MyBucketF68F3FF0"), bucketAddition)
		if got := e.calls("GetTemplate"); len(got) != 0 {
			t.Errorf("calls %v, want no GetTemplate of the REVIEW_IN_PROGRESS stack", got)
		}
	})
}
