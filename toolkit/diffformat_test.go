// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"encoding/json/jsontext"
	"regexp"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/cloudformation"

	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// The tests of upstream's api/diff/diff.test.ts, 26 of its 29, on the formatter's tree of nodes rather than a mocked stack artifact; the other three are in diffdestructive_test.go; then cloudformation-diff's util-test.ts, and tests of where the formatter departs from upstream's.
// The text has no colour (J.6-D11), so upstream's stripAnsi isn't needed, and its test that the environment is grey checks that it is plain.

// tpl parses a template written as JSON.
func tpl(t *testing.T, s string) *cfntemplate.Object {
	t.Helper()
	v, err := cfntemplate.ParseJSON([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	o, ok := v.(*cfntemplate.Object)
	if !ok {
		t.Fatalf("template %s isn't an object", s)
	}
	return o
}

// node returns a root node named name, which is also its stack name, diffing old against new.
func node(t *testing.T, name, old, new string, nested ...*diffNode) *diffNode {
	return &diffNode{name: name, stackName: name, old: tpl(t, old), new: tpl(t, new), nested: nested}
}

// nestedNode returns a nested stack's node with the logical ID and physical name, as newNestedNodes makes it.
func nestedNode(t *testing.T, logicalID, physicalName, old, new string, nested ...*diffNode) *diffNode {
	n := node(t, physicalName, old, new, nested...)
	if physicalName == "" {
		n.name, n.stackName = logicalID, logicalID
	}
	n.logicalID, n.physicalName = logicalID, physicalName
	return n
}

// stackDiff formats f's stack diff, failing the test on an error.
func stackDiff(t *testing.T, f *diffFormatter, opts diffFormatOptions) stackDiffOutput {
	t.Helper()
	out, err := f.formatStackDiff(opts)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// securityDiff formats f's security diff, failing the test on an error.
func securityDiff(t *testing.T, f *diffFormatter) securityDiffOutput {
	t.Helper()
	out, err := f.formatSecurityDiff(false)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// expectLineAfter fails the test unless the line after the first that contains marker contains expected: upstream's helper.
func expectLineAfter(t *testing.T, output, marker, expected string) {
	t.Helper()
	lines := strings.Split(output, "\n")
	for i, l := range lines {
		if strings.Contains(l, marker) {
			if i+1 >= len(lines) || !strings.Contains(lines[i+1], expected) {
				t.Errorf("line after %q isn't %q in:\n%s", marker, expected, output)
			}
			return
		}
	}
	t.Errorf("no line %q in:\n%s", marker, output)
}

const (
	funcTemplate       = `{"Resources": {"Func": {"Type": "AWS::Lambda::Function", "Properties": {"Code": {"S3Bucket": "XXXXXXXXXXX", "S3Key": "some-key"}, "Handler": "index.handler", "Runtime": "nodejs14.x"}}}}`
	nestedRootTemplate = `{"Resources": {"Nested": {"Type": "AWS::CloudFormation::Stack", "Properties": {"TemplateURL": "https://url"}}}}`
	roleTemplate       = `{"Resources": {"Role": {"Type": "AWS::IAM::Role", "Properties": {"AssumeRolePolicyDocument": {"Version": "2012-10-17", "Statement": [{"Effect": "Allow", "Principal": {"Service": "lambda.amazonaws.com"}, "Action": "sts:AssumeRole"}]}, "ManagedPolicyArns": ["arn:aws:iam::aws:policy/service-role/AWSLambdaBasicExecutionRole"]}}}}`
	testEnvironment    = "aws://123456789012/us-east-1"
	noSecurityChanges  = "There were no security-related changes"
	mangledDeployed    = `{"Description": "????", "Resources": {"Bucket": {"Type": "AWS::S3::Bucket"}}}`
	mangledSynthesized = `{"Description": "文字化け", "Resources": {"Bucket": {"Type": "AWS::S3::Bucket"}}}`
	nestedIAMTemplate  = `{"Resources": {"NestedRole": {"Type": "AWS::IAM::Role", "Properties": {"AssumeRolePolicyDocument": {"Version": "2012-10-17", "Statement": [{"Effect": "Allow", "Principal": {"Service": "ec2.amazonaws.com"}, "Action": "sts:AssumeRole"}]}}}}}`
	lambdaRoleTemplate = `{"Resources": {"Role": {"Type": "AWS::IAM::Role", "Properties": {"AssumeRolePolicyDocument": {"Version": "2012-10-17", "Statement": [{"Effect": "Allow", "Principal": {"Service": "lambda.amazonaws.com"}, "Action": "sts:AssumeRole"}]}}}}}`
)

func TestFormatStackDiffUpstream(t *testing.T) {
	t.Run("shows metadata hint when only CDK metadata changes are present", func(t *testing.T) {
		f := &diffFormatter{root: node(t, "test-stack",
			`{"Resources": {"CDKMetadata": {"Type": "AWS::CDK::Metadata", "Properties": {"Analytics": "v2:deflate64:oldvalue"}}}}`,
			`{"Resources": {"CDKMetadata": {"Type": "AWS::CDK::Metadata", "Properties": {"Analytics": "v2:deflate64:newvalue"}}}}`)}
		out := stackDiff(t, f, diffFormatOptions{})
		if out.numStacksWithChanges != 0 || !strings.Contains(out.text, "There were no differences") || !strings.Contains(out.text, "CDK metadata changes were hidden, run cdk diff --strict to show") {
			t.Errorf("%d stacks with changes, text:\n%s\nwant none, with the hint", out.numStacksWithChanges, out.text)
		}
	})
	t.Run("does not show metadata hint when templates are identical", func(t *testing.T) {
		out := stackDiff(t, &diffFormatter{root: node(t, "test-stack", funcTemplate, funcTemplate)}, diffFormatOptions{})
		if out.numStacksWithChanges != 0 || !strings.Contains(out.text, "There were no differences") || strings.Contains(out.text, "CDK metadata") {
			t.Errorf("%d stacks with changes, text:\n%s\nwant none, without the hint", out.numStacksWithChanges, out.text)
		}
	})
	t.Run("returns no differences when templates are identical", func(t *testing.T) {
		out := stackDiff(t, &diffFormatter{root: node(t, "test-stack", funcTemplate, funcTemplate)}, diffFormatOptions{})
		if want := "Stack test-stack\nThere were no differences"; out.numStacksWithChanges != 0 || strings.TrimSpace(out.text) != want {
			t.Errorf("text = %q, want %q", out.text, want)
		}
	})
	t.Run("formats differences when changes exist", func(t *testing.T) {
		out := stackDiff(t, &diffFormatter{root: node(t, "test-stack", `{}`, funcTemplate)}, diffFormatOptions{})
		if want := "Stack test-stack\nResources\n[+] AWS::Lambda::Function Func"; out.numStacksWithChanges != 1 || strings.TrimSpace(out.text) != want {
			t.Errorf("text = %q, want %q", out.text, want)
		}
	})
	t.Run("formats differences with isImport", func(t *testing.T) {
		out := stackDiff(t, &diffFormatter{root: node(t, "test-stack", `{}`, funcTemplate), isImport: true}, diffFormatOptions{})
		if want := "Stack test-stack\nParameters and rules created during migration do not affect resource configuration.\nResources\n[←] AWS::Lambda::Function Func import"; out.numStacksWithChanges != 1 || strings.TrimSpace(out.text) != want {
			t.Errorf("text = %q, want %q", out.text, want)
		}
	})
	t.Run("formats differences showing resource moves", func(t *testing.T) {
		out := stackDiff(t, &diffFormatter{root: node(t, "test-stack", `{}`, funcTemplate), mappings: map[string]string{"test-stack.OldName": "test-stack.Func"}}, diffFormatOptions{})
		if want := "Stack test-stack\nResources\n[+] AWS::Lambda::Function Func (OR move from test-stack.OldName via refactoring)"; strings.TrimSpace(out.text) != want {
			t.Errorf("text = %q, want %q", out.text, want)
		}
	})
	t.Run("nested stacks without changes are not counted", func(t *testing.T) {
		f := &diffFormatter{root: node(t, "test-stack", `{}`, funcTemplate, nestedNode(t, "NestedStack1", "nested-stack-1", `{}`, `{}`, nestedNode(t, "NestedStack2", "nested-stack-2", `{}`, `{}`)))}
		out := stackDiff(t, f, diffFormatOptions{})
		if out.numStacksWithChanges != 1 {
			t.Errorf("%d stacks with changes, want 1", out.numStacksWithChanges)
		}
		for _, s := range []string{"Stack test-stack", "Stack nested-stack-1", "Stack nested-stack-2"} {
			if !strings.Contains(out.text, s) {
				t.Errorf("text has no %q:\n%s", s, out.text)
			}
		}
	})
	t.Run("nested stacks with changes are counted", func(t *testing.T) {
		deeply := nestedNode(t, "DeeplyNested", "nested-stack-2", `{"Resources": {"Queue": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": "old-q"}}}}`, `{"Resources": {"Queue": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": "new-q"}}}}`)
		nested := nestedNode(t, "Nested", "nested-stack-1", `{"Resources": {"Topic": {"Type": "AWS::SNS::Topic", "Properties": {"DisplayName": "old"}}}}`, `{"Resources": {"Topic": {"Type": "AWS::SNS::Topic", "Properties": {"DisplayName": "new"}}}}`, deeply)
		out := stackDiff(t, &diffFormatter{root: node(t, "root-stack", nestedRootTemplate, nestedRootTemplate, nested)}, diffFormatOptions{})
		if out.numStacksWithChanges != 2 {
			t.Errorf("%d stacks with changes, want 2", out.numStacksWithChanges)
		}
		for _, s := range []string{"Stack nested-stack-1", "AWS::SNS::Topic", "Stack nested-stack-2", "AWS::SQS::Queue"} {
			if !strings.Contains(out.text, s) {
				t.Errorf("text has no %q:\n%s", s, out.text)
			}
		}
	})
	metadataOnly := func(t *testing.T, changeSet *cloudformation.DescribeChangeSetOutput) stackDiffOutput {
		nested := nestedNode(t, "Nested", "nested-stack-1", `{"Resources": {"Res": {"Type": "AWS::SNS::Topic", "Metadata": {"aws:cdk:path": "old/path"}}}}`, `{"Resources": {"Res": {"Type": "AWS::SNS::Topic", "Metadata": {"aws:cdk:path": "new/path"}}}}`)
		nested.changeSet = changeSet
		return stackDiff(t, &diffFormatter{root: node(t, "root-stack", nestedRootTemplate, nestedRootTemplate, nested)}, diffFormatOptions{})
	}
	t.Run("passes per-nested-stack changeset to fullDiff", func(t *testing.T) {
		// A change set with no changes hides the metadata-only difference the templates show.
		out := metadataOnly(t, &cloudformation.DescribeChangeSetOutput{})
		if n := out.diffs.Nested[0].Diff.DifferenceCount(); n != 0 {
			t.Errorf("nested stack's diff has %d differences, want none", n)
		}
	})
	t.Run("nested stack without changeset reports template-based differences", func(t *testing.T) {
		out := metadataOnly(t, nil)
		if d := out.diffs.Nested[0]; d.PhysicalName != "nested-stack-1" || d.Diff.DifferenceCount() == 0 {
			t.Errorf("nested stack %s's diff has %d differences, want some", d.PhysicalName, d.Diff.DifferenceCount())
		}
	})
}

func TestFormatSecurityDiffUpstream(t *testing.T) {
	t.Run("returns information on security changes for the IoHost to interpret", func(t *testing.T) {
		if out := securityDiff(t, &diffFormatter{root: node(t, "test-stack", roleTemplate, roleTemplate)}); out.permissionChange != cfndiff.PermissionChangeNone {
			t.Errorf("permission change = %s, want none", out.permissionChange)
		}
	})
	t.Run("returns formatted diff for broadening security changes", func(t *testing.T) {
		out := securityDiff(t, &diffFormatter{root: node(t, "test-stack", `{}`, roleTemplate)})
		want := "Stack test-stack\n" +
			"IAM Statement Changes\n" +
			"┌───┬─────────────┬────────┬────────────────┬──────────────────────────────┬───────────┬────────────┐\n" +
			"│   │ Resource    │ Effect │ Action         │ Principal                    │ Condition │ Defined in │\n" +
			"├───┼─────────────┼────────┼────────────────┼──────────────────────────────┼───────────┼────────────┤\n" +
			"│ + │ ${Role.Arn} │ Allow  │ sts:AssumeRole │ Service:lambda.amazonaws.com │           │ Role       │\n" +
			"└───┴─────────────┴────────┴────────────────┴──────────────────────────────┴───────────┴────────────┘\n" +
			"IAM Policy Changes\n" +
			"┌───┬──────────┬──────────────────────────────────────────────────────────────────┬────────────┐\n" +
			"│   │ Resource │ Managed Policy ARN                                               │ Defined in │\n" +
			"├───┼──────────┼──────────────────────────────────────────────────────────────────┼────────────┤\n" +
			"│ + │ ${Role}  │ arn:aws:iam::aws:policy/service-role/AWSLambdaBasicExecutionRole │ Role       │\n" +
			"└───┴──────────┴──────────────────────────────────────────────────────────────────┴────────────┘\n" +
			"(NOTE: There may be security-related changes not in this list. See https://github.com/aws/aws-cdk/issues/1299)"
		if out.permissionChange != cfndiff.PermissionChangeBroadening || strings.TrimSpace(out.text) != want {
			t.Errorf("permission change %s, text:\n%s\nwant broadening, text:\n%s", out.permissionChange, out.text, want)
		}
	})
	t.Run("detects broadening security changes in nested stacks and counts correctly", func(t *testing.T) {
		root := `{"Resources": {"Nested1": {"Type": "AWS::CloudFormation::Stack", "Properties": {"TemplateURL": "https://url"}}, "Nested2": {"Type": "AWS::CloudFormation::Stack", "Properties": {"TemplateURL": "https://url"}}}}`
		out := securityDiff(t, &diffFormatter{root: node(t, "root-stack", root, root,
			nestedNode(t, "Nested1", "nested-security-1", `{}`, nestedIAMTemplate),
			nestedNode(t, "Nested2", "nested-security-2", `{}`, nestedIAMTemplate))})
		if out.permissionChange != cfndiff.PermissionChangeBroadening || out.numStacksWithChanges != 2 {
			t.Errorf("permission change %s in %d stacks, want broadening in 2", out.permissionChange, out.numStacksWithChanges)
		}
		for _, s := range []string{"sts:AssumeRole", "ec2.amazonaws.com", "Stack nested-security-1", "Stack nested-security-2"} {
			if !strings.Contains(out.text, s) {
				t.Errorf("text has no %q:\n%s", s, out.text)
			}
		}
		// The root stack has no security changes, so the message follows its header.
		expectLineAfter(t, out.text, "Stack root-stack", noSecurityChanges)
	})
	t.Run("stacks without security changes show no-changes message", func(t *testing.T) {
		out := securityDiff(t, &diffFormatter{root: node(t, "root-stack", nestedRootTemplate, nestedRootTemplate,
			nestedNode(t, "Nested", "no-security-stack", `{}`, `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket"}}}`))})
		if out.permissionChange != cfndiff.PermissionChangeNone || out.numStacksWithChanges != 0 {
			t.Errorf("permission change %s in %d stacks, want none", out.permissionChange, out.numStacksWithChanges)
		}
		expectLineAfter(t, out.text, "Stack no-security-stack", noSecurityChanges)
	})
}

func TestMangledCharacterFilteringUpstream(t *testing.T) {
	t.Run("filters mangled non-ASCII diffs for root stacks", func(t *testing.T) {
		out := stackDiff(t, &diffFormatter{root: node(t, "test-stack", mangledDeployed, mangledSynthesized)}, diffFormatOptions{})
		if out.numStacksWithChanges != 0 || !strings.Contains(out.text, "Omitted") || !strings.Contains(out.text, "There were no differences") {
			t.Errorf("%d stacks with changes, text:\n%s\nwant none, and the omission", out.numStacksWithChanges, out.text)
		}
	})
	t.Run("does not filter mangled diffs when strict is true", func(t *testing.T) {
		out := stackDiff(t, &diffFormatter{root: node(t, "test-stack", mangledDeployed, mangledSynthesized)}, diffFormatOptions{strict: true})
		if out.numStacksWithChanges != 1 || strings.Contains(out.text, "Omitted") || !strings.Contains(out.text, "Description") {
			t.Errorf("%d stacks with changes, text:\n%s\nwant one, with the description", out.numStacksWithChanges, out.text)
		}
	})
	t.Run("does not filter when diffs are real, not mangled", func(t *testing.T) {
		out := stackDiff(t, &diffFormatter{root: node(t, "test-stack", `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket"}}}`, `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket"}, "Queue": {"Type": "AWS::SQS::Queue"}}}`)}, diffFormatOptions{})
		if out.numStacksWithChanges != 1 || strings.Contains(out.text, "Omitted") || !strings.Contains(out.text, "AWS::SQS::Queue") {
			t.Errorf("%d stacks with changes, text:\n%s\nwant one, with the queue", out.numStacksWithChanges, out.text)
		}
	})
	t.Run("filters mangled characters using the nested stack deployed template", func(t *testing.T) {
		out := stackDiff(t, &diffFormatter{root: node(t, "root-stack", nestedRootTemplate, nestedRootTemplate, nestedNode(t, "Nested", "nested-stack", mangledDeployed, mangledSynthesized))}, diffFormatOptions{})
		if strings.Contains(out.text, "AWS::CloudFormation::Stack") || !strings.Contains(out.text, "nested-stack") || !strings.Contains(out.text, "Omitted") {
			t.Errorf("text:\n%s\nwant the nested stack's omission only", out.text)
		}
	})
}

func TestDuplicateLogicalIDsInNestedStacksUpstream(t *testing.T) {
	t.Run("shows correct path for parent resource when nested stack has same logical id", func(t *testing.T) {
		const shared = "TestBucket560B80BC"
		root := tpl(t, `{"Resources": {"`+shared+`": {"Type": "AWS::S3::Bucket", "Metadata": {"aws:cdk:path": "TestStack/TestBucket/Resource"}}, "NestedStackResource": {"Type": "AWS::CloudFormation::Stack", "Properties": {"TemplateURL": "https://url"}, "Metadata": {"aws:cdk:path": "TestStack/TestNestedStack/Resource"}}}}`)
		// The cloud assembly's metadata has the nested stack's entries too.
		s := &cloudassembly.Stack{StackName: "TestStack"}
		for _, p := range []string{"/TestStack/TestBucket/Resource", "/TestStack/TestNestedStack/TestBucket/Resource"} {
			s.Metadata.Set(p, []cloudassembly.MetadataEntry{{Type: cloudassembly.MetadataTypeLogicalID, Data: jsontext.Value(`"` + shared + `"`)}})
		}
		out := stackDiff(t, &diffFormatter{root: &diffNode{name: "TestStack", old: &cfntemplate.Object{}, new: root, paths: logicalIDPaths(s, root)}}, diffFormatOptions{})
		if !strings.Contains(out.text, "AWS::S3::Bucket TestStack/TestBucket "+shared) || strings.Contains(out.text, "TestNestedStack/TestBucket") {
			t.Errorf("text:\n%s\nwant the parent resource's path", out.text)
		}
	})
}

func TestEnvironmentAnnotationUpstream(t *testing.T) {
	t.Run("annotates the stack header with the target environment", func(t *testing.T) {
		out := stackDiff(t, &diffFormatter{root: node(t, "test-stack", `{}`, funcTemplate), environment: testEnvironment}, diffFormatOptions{})
		if want := "Stack test-stack (aws://123456789012/us-east-1)\nResources\n[+] AWS::Lambda::Function Func"; strings.TrimSpace(out.text) != want {
			t.Errorf("text = %q, want %q", out.text, want)
		}
	})
	t.Run("output is byte-identical to the legacy output when no environment is given", func(t *testing.T) {
		out := stackDiff(t, &diffFormatter{root: node(t, "test-stack", `{}`, funcTemplate)}, diffFormatOptions{})
		if want := "Stack test-stack\nResources\n[+] AWS::Lambda::Function Func"; strings.Contains(out.text, "aws://") || strings.TrimSpace(out.text) != want {
			t.Errorf("text = %q, want %q", out.text, want)
		}
	})
	t.Run("only the root stack header is annotated, not nested stacks", func(t *testing.T) {
		f := &diffFormatter{root: node(t, "test-stack", `{}`, funcTemplate, nestedNode(t, "NestedStack1", "nested-stack-1", `{}`, `{}`, nestedNode(t, "NestedStack2", "nested-stack-2", `{}`, `{}`))), environment: testEnvironment}
		out := stackDiff(t, f, diffFormatOptions{})
		for _, s := range []string{"Stack test-stack (aws://123456789012/us-east-1)", "Stack nested-stack-1\n", "Stack nested-stack-2\n"} {
			if !strings.Contains(out.text, s) {
				t.Errorf("text has no %q:\n%s", s, out.text)
			}
		}
		if n := strings.Count(out.text, "(aws://"); n != 1 {
			t.Errorf("%d annotations, want 1", n)
		}
	})
	t.Run("the environment annotation is dimmed", func(t *testing.T) {
		// Upstream's annotation is grey; the toolkit's text has no colour (J.6-D11), so it is the plain text, without escapes.
		out := stackDiff(t, &diffFormatter{root: node(t, "test-stack", `{}`, funcTemplate), environment: testEnvironment}, diffFormatOptions{})
		if !strings.Contains(out.text, " (aws://123456789012/us-east-1)") || regexp.MustCompile("\x1b\\[").MatchString(out.text) {
			t.Errorf("text = %q, want the plain annotation", out.text)
		}
	})
	t.Run("the annotation is suppressed along with the header in quiet mode", func(t *testing.T) {
		out := stackDiff(t, &diffFormatter{root: node(t, "test-stack", funcTemplate, funcTemplate), environment: testEnvironment}, diffFormatOptions{quiet: true})
		if strings.Contains(out.text, "aws://") || strings.Contains(out.text, "Stack") {
			t.Errorf("text = %q, want neither the header nor the annotation", out.text)
		}
	})
}

func TestSecurityDiffEnvironmentAnnotationUpstream(t *testing.T) {
	t.Run("annotates the security diff stack header", func(t *testing.T) {
		out := securityDiff(t, &diffFormatter{root: node(t, "test-stack", `{}`, lambdaRoleTemplate), environment: testEnvironment})
		if !strings.Contains(out.text, "Stack test-stack (aws://123456789012/us-east-1)") {
			t.Errorf("text:\n%s\nwant the annotated header", out.text)
		}
	})
	t.Run("only the root security diff header is annotated, not nested stacks", func(t *testing.T) {
		root := `{"Resources": {"Nested1": {"Type": "AWS::CloudFormation::Stack", "Properties": {"TemplateURL": "https://url"}}}}`
		out := securityDiff(t, &diffFormatter{root: node(t, "root-stack", root, root, nestedNode(t, "Nested1", "nested-stack-1", `{}`, lambdaRoleTemplate)), environment: testEnvironment})
		if !strings.Contains(out.text, "Stack root-stack (aws://123456789012/us-east-1)") || !strings.Contains(out.text, "Stack nested-stack-1\n") || strings.Count(out.text, "(aws://") != 1 {
			t.Errorf("text:\n%s\nwant only the root's header annotated", out.text)
		}
	})
}

// cloudformation-diff's util-test.ts, beside mangleLikeCloudFormation's only caller (EJ-7).
func TestMangledStrings(t *testing.T) {
	for in, want := range map[string]string{
		"foo":        "foo",
		"文字化け":       "????",
		"🤦🏻‍♂️":      "?????",
		"\U0010ffff": "?",
		"\u007f":     "\u007f",
		"\u0080":     "?",
	} {
		if got := mangleString(in); got != want {
			t.Errorf("mangleString(%q) = %q, want %q", in, got, want)
		}
	}
}

// J.6-D3: two nested stacks with one logical ID under different parents, neither deployed, each show their own diff, where upstream's cache by name shows the first one's twice.
func TestFormatterDiffsEachNode(t *testing.T) {
	root := `{"Resources": {"A": {"Type": "AWS::CloudFormation::Stack"}, "B": {"Type": "AWS::CloudFormation::Stack"}}}`
	parent := `{"Resources": {"Child": {"Type": "AWS::CloudFormation::Stack"}}}`
	f := &diffFormatter{root: node(t, "Root", root, root,
		nestedNode(t, "A", "", `{}`, parent, nestedNode(t, "Child", "", `{}`, `{"Resources": {"Topic": {"Type": "AWS::SNS::Topic"}}}`)),
		nestedNode(t, "B", "", `{}`, parent, nestedNode(t, "Child", "", `{}`, `{"Resources": {"Queue": {"Type": "AWS::SQS::Queue"}}}`)))}
	out := stackDiff(t, f, diffFormatOptions{})
	if !strings.Contains(out.text, "[+] AWS::SNS::Topic Topic") || !strings.Contains(out.text, "[+] AWS::SQS::Queue Queue") {
		t.Errorf("text:\n%s\nwant the topic and the queue", out.text)
	}
	a, b := out.diffs.Nested[0].Nested[0].Diff, out.diffs.Nested[1].Nested[0].Diff
	if _, ok := a.Resources.Get("Topic"); !ok {
		t.Error("A's Child diff has no Topic")
	}
	if _, ok := b.Resources.Get("Queue"); !ok {
		t.Error("B's Child diff has no Queue")
	}
	if out.numStacksWithChanges != 4 {
		t.Errorf("%d stacks with changes, want 4", out.numStacksWithChanges)
	}
}

// J.6-D4: only the CheckBootstrapVersion rule is hidden; a rule beside it is shown, where upstream hides the whole of Rules.
func TestFormatterHidesOnlyTheBootstrapRule(t *testing.T) {
	const bootstrapRule = `"CheckBootstrapVersion": {"Assertions": [{"Assert": {"Fn::Not": [{"Fn::Contains": [["1", "2", "3", "4", "5"], {"Ref": "BootstrapVersion"}]}]}, "AssertDescription": "CDK bootstrap stack version 6 required."}]}`
	const otherBootstrapRule = `"CheckBootstrapVersion": {"Assertions": [{"Assert": {"Fn::Not": [{"Fn::Contains": [["1", "2", "3", "4", "5", "6"], {"Ref": "BootstrapVersion"}]}]}, "AssertDescription": "CDK bootstrap stack version 7 required."}]}`
	const myRule = `"MyRule": {"Assertions": [{"Assert": {"Fn::Equals": [{"Ref": "AWS::Region"}, "us-east-1"]}}]}`
	t.Run("a rule added beside it is shown", func(t *testing.T) {
		out := stackDiff(t, &diffFormatter{root: node(t, "S", `{"Rules": {`+bootstrapRule+`}}`, `{"Rules": {`+bootstrapRule+`, `+myRule+`}}`)}, diffFormatOptions{})
		if out.numStacksWithChanges != 1 || !strings.Contains(out.text, "MyRule") || strings.Contains(out.text, "CheckBootstrapVersion") {
			t.Errorf("%d stacks with changes, text:\n%s\nwant MyRule without CheckBootstrapVersion", out.numStacksWithChanges, out.text)
		}
		r, ok := out.diffs.Diff.Unknown.Get("Rules")
		if !ok || member(r.Old, "CheckBootstrapVersion") != nil || member(r.New, "CheckBootstrapVersion") != nil || member(r.New, "MyRule") == nil {
			t.Errorf("shown Rules difference = %+v, want MyRule's addition without CheckBootstrapVersion", r)
		}
	})
	t.Run("a new template's first rule beside it is shown", func(t *testing.T) {
		out := stackDiff(t, &diffFormatter{root: node(t, "S", `{}`, `{"Rules": {`+bootstrapRule+`, `+myRule+`}}`)}, diffFormatOptions{})
		if out.numStacksWithChanges != 1 || !strings.Contains(out.text, "MyRule") || strings.Contains(out.text, "CheckBootstrapVersion") {
			t.Errorf("text:\n%s\nwant MyRule without CheckBootstrapVersion", out.text)
		}
	})
	t.Run("a change to it alone is hidden, with the hint", func(t *testing.T) {
		out := stackDiff(t, &diffFormatter{root: node(t, "S", `{"Rules": {`+bootstrapRule+`, `+myRule+`}}`, `{"Rules": {`+otherBootstrapRule+`, `+myRule+`}}`)}, diffFormatOptions{})
		if out.numStacksWithChanges != 0 || !strings.Contains(out.text, "There were no differences (CDK metadata changes were hidden") {
			t.Errorf("text:\n%s\nwant no differences, with the hint", out.text)
		}
	})
	t.Run("adding it alone is hidden", func(t *testing.T) {
		out := stackDiff(t, &diffFormatter{root: node(t, "S", `{}`, `{"Rules": {`+bootstrapRule+`}}`)}, diffFormatOptions{})
		if out.numStacksWithChanges != 0 {
			t.Errorf("text:\n%s\nwant no differences", out.text)
		}
	})
	t.Run("strict shows it", func(t *testing.T) {
		out := stackDiff(t, &diffFormatter{root: node(t, "S", `{"Rules": {`+bootstrapRule+`}}`, `{"Rules": {`+otherBootstrapRule+`}}`)}, diffFormatOptions{strict: true})
		if out.numStacksWithChanges != 1 || !strings.Contains(out.text, "CheckBootstrapVersion") {
			t.Errorf("text:\n%s\nwant the rule's change", out.text)
		}
	})
}

// J.6-D5: the mangled re-diff keeps the import marking, and the diff returned is the one shown, where upstream's re-diff drops the import and its result keeps the unfiltered, unmangled diff.
func TestFormatterMangledImport(t *testing.T) {
	f := &diffFormatter{
		root:     node(t, "S", `{"Description": "????", "Resources": {}}`, `{"Description": "文字化け", "Resources": {"Func": {"Type": "AWS::SNS::Topic"}, "CDKMetadata": {"Type": "AWS::CDK::Metadata"}}}`),
		isImport: true,
	}
	out := stackDiff(t, f, diffFormatOptions{})
	if !strings.Contains(out.text, "[←] AWS::SNS::Topic Func import") || !strings.Contains(out.text, "Omitted 1 changes") {
		t.Errorf("text:\n%s\nwant the import, and one change omitted", out.text)
	}
	d := out.diffs.Diff
	if d.Description != nil {
		t.Errorf("returned diff's Description = %+v, want none, as shown", d.Description)
	}
	if _, ok := d.Resources.Get("CDKMetadata"); ok {
		t.Error("returned diff has CDKMetadata, which wasn't shown")
	}
	if r, ok := d.Resources.Get("Func"); !ok || !r.Import {
		t.Errorf("returned diff's Func = %+v, want an import", r)
	}
	// The node's own diff, from which the security output comes, is the unfiltered one.
	if f.root.diff.Description == nil {
		t.Error("the node's diff lost its Description")
	}
}
