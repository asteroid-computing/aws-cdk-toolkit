// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"slices"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The tests of a stack diff's destructive changes: upstream's api/diff/destructive-changes.test.ts, findDestructiveChanges's 7; diff.test.ts's displayedDiffs and constructPaths tests, on the formatter's output; and actions/diff.test.ts's "reports destructive changes per stack".
// formatDestructiveChange and describeDestructiveImpact are the CLI's output, which toolkit-lib doesn't export, so their tests aren't ported.

// destructiveOld and destructiveNew are upstream's templates for the first test.
const (
	destructiveOld = `{"Resources": {
		"Updated": {"Type": "AWS::SQS::Queue", "Properties": {"VisibilityTimeout": 30}},
		"Replaced": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "old-name"}},
		"Removed": {"Type": "AWS::SNS::Topic"},
		"Retained": {"Type": "AWS::DynamoDB::Table", "DeletionPolicy": "Retain", "Properties": {}},
		"TypeChanged": {"Type": "AWS::SQS::Queue"}
	}}`
	destructiveNew = `{"Resources": {
		"Updated": {"Type": "AWS::SQS::Queue", "Properties": {"VisibilityTimeout": 60}},
		"Replaced": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "new-name"}},
		"TypeChanged": {"Type": "AWS::SNS::Topic"},
		"Added": {"Type": "AWS::SNS::Topic"}
	}}`
)

// wantDestructive fails the test unless got is want.
func wantDestructive(t *testing.T, got []iohost.DestructiveChange, want ...iohost.DestructiveChange) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("destructive changes = %+v, want %+v", got, want)
	}
}

// fullDiff diffs two templates written as JSON.
func fullDiff(t *testing.T, old, new string) *cfndiff.TemplateDiff {
	t.Helper()
	return cfndiff.FullDiff(tpl(t, old), tpl(t, new), cfndiff.Options{})
}

func TestFindDestructiveChangesUpstream(t *testing.T) {
	t.Run("collects replacements, deletions and orphans, but not updates or additions", func(t *testing.T) {
		// Upstream's test doesn't check the order; this one checks forEachDifference's, removals first, then updates.
		wantDestructive(t, findDestructiveChanges("MyStack", fullDiff(t, destructiveOld, destructiveNew), nil),
			iohost.DestructiveChange{StackName: "MyStack", LogicalID: "Removed", ResourceType: "AWS::SNS::Topic", Impact: cfndiff.WillDestroy},
			iohost.DestructiveChange{StackName: "MyStack", LogicalID: "Retained", ResourceType: "AWS::DynamoDB::Table", Impact: cfndiff.WillOrphan},
			iohost.DestructiveChange{StackName: "MyStack", LogicalID: "Replaced", ResourceType: "AWS::S3::Bucket", Impact: cfndiff.WillReplace},
			iohost.DestructiveChange{StackName: "MyStack", LogicalID: "TypeChanged", ResourceType: "AWS::SQS::Queue", Impact: cfndiff.WillReplace},
		)
	})
	t.Run("reports the construct path from the resource metadata", func(t *testing.T) {
		d := fullDiff(t,
			`{"Resources": {"Removed": {"Type": "AWS::SNS::Topic", "Metadata": {"aws:cdk:path": "MyStack/Old/Resource"}}}}`,
			`{"Resources": {"Replaced": {"Type": "AWS::SNS::Topic", "Metadata": {"aws:cdk:path": "MyStack/New/Resource"}}}}`,
		)
		wantDestructive(t, findDestructiveChanges("MyStack", d, nil),
			iohost.DestructiveChange{StackName: "MyStack", LogicalID: "Removed", ResourceType: "AWS::SNS::Topic", ConstructPath: "MyStack/Old/Resource", Impact: cfndiff.WillDestroy},
		)
	})
	t.Run("prefers the given construct paths over the resource metadata", func(t *testing.T) {
		d := fullDiff(t, `{"Resources": {"Removed": {"Type": "AWS::SNS::Topic", "Metadata": {"aws:cdk:path": "MyStack/Old/Resource"}}}}`, `{}`)
		got := findDestructiveChanges("MyStack", d, map[string]string{"Removed": "MyStack/FromAssembly/Resource"})
		if len(got) != 1 || got[0].ConstructPath != "MyStack/FromAssembly/Resource" {
			t.Errorf("destructive changes = %+v, want the given path", got)
		}
	})
	t.Run("reports the stack each change belongs to", func(t *testing.T) {
		// Upstream's two stacks by name become a root and its nested stacks, which the formatter names as their headers do.
		removed := `{"Resources": {"Removed": {"Type": "AWS::SNS::Topic"}}}`
		f := &diffFormatter{root: node(t, "Clean", destructiveNew, destructiveNew,
			nestedNode(t, "DirtyID", "", removed, `{}`),
			nestedNode(t, "DeployedID", "Deployed", removed, `{}`),
		)}
		wantDestructive(t, stackDiff(t, f, diffFormatOptions{}).destructiveChanges,
			iohost.DestructiveChange{StackName: "DirtyID", LogicalID: "Removed", ResourceType: "AWS::SNS::Topic", Impact: cfndiff.WillDestroy},
			iohost.DestructiveChange{StackName: "Deployed", LogicalID: "Removed", ResourceType: "AWS::SNS::Topic", Impact: cfndiff.WillDestroy},
		)
	})
	t.Run("ignores CDK metadata, which is not a physical resource", func(t *testing.T) {
		// A diff that isn't strict has already left it out, so the finder is called on the full diff.
		d := fullDiff(t, `{"Resources": {"CDKMetadata": {"Type": "AWS::CDK::Metadata", "Properties": {"Analytics": "v2"}}}}`, `{}`)
		wantDestructive(t, findDestructiveChanges("MyStack", d, nil))
	})
	t.Run("reports where a moved resource was moved to", func(t *testing.T) {
		d := fullDiff(t, `{"Resources": {"Removed": {"Type": "AWS::SNS::Topic"}}}`, `{}`)
		move := &cfndiff.Move{Direction: "to", StackName: "OtherStack", LogicalID: "Moved"}
		resource(t, d, "Removed").Move = move
		wantDestructive(t, findDestructiveChanges("MyStack", d, nil),
			iohost.DestructiveChange{StackName: "MyStack", LogicalID: "Removed", ResourceType: "AWS::SNS::Topic", Impact: cfndiff.WillDestroy, Move: move},
		)
	})
	t.Run("returns nothing when there are no diffs", func(t *testing.T) {
		wantDestructive(t, findDestructiveChanges("MyStack", fullDiff(t, `{}`, `{}`), nil))
	})
}

func TestFormatterDestructiveChangesUpstream(t *testing.T) {
	t.Run("displayedDiffs leaves out mangled non-ASCII changes, but diffs keeps them", func(t *testing.T) {
		f := &diffFormatter{root: node(t, "test-stack",
			`{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "????"}}}}`,
			`{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "文字化け"}}}}`,
		)}
		out := stackDiff(t, f, diffFormatOptions{})
		if n := f.root.diff.Resources.DifferenceCount(); n != 1 {
			t.Errorf("diff has %d resource differences, want 1", n)
		}
		if n := out.diffs.Diff.Resources.DifferenceCount(); n != 0 {
			t.Errorf("diff shown has %d resource differences, want 0", n)
		}
		// The bucket's replacement is a mangled change, so it isn't destructive unless the diff is strict.
		wantDestructive(t, out.destructiveChanges)
		strict := &diffFormatter{root: node(t, "test-stack",
			`{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "????"}}}}`,
			`{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "文字化け"}}}}`,
		)}
		wantDestructive(t, stackDiff(t, strict, diffFormatOptions{strict: true}).destructiveChanges,
			iohost.DestructiveChange{StackName: "test-stack", LogicalID: "Bucket", ResourceType: "AWS::S3::Bucket", Impact: cfndiff.WillReplace},
		)
	})
	t.Run("displayedDiffs keeps moves when mangled non-ASCII changes are left out", func(t *testing.T) {
		f := &diffFormatter{
			root:     node(t, "test-stack", `{"Description": "????", "Resources": {"Topic": {"Type": "AWS::SNS::Topic"}}}`, `{"Description": "文字化け", "Resources": {}}`),
			mappings: map[string]string{"test-stack.Topic": "other-stack.MovedTopic"},
		}
		out := stackDiff(t, f, diffFormatOptions{})
		if !strings.Contains(out.text, "Omitted") {
			t.Errorf("text:\n%s\nwant the omission", out.text)
		}
		if r := resource(t, out.diffs.Diff, "Topic"); r.Move == nil || *r.Move != (cfndiff.Move{Direction: "to", StackName: "other-stack", LogicalID: "MovedTopic"}) {
			t.Errorf("move of the diff shown = %+v, want to other-stack.MovedTopic", r.Move)
		}
	})
	t.Run("constructPaths has the paths of deployed and new resources", func(t *testing.T) {
		// Upstream's map isn't exposed; the paths the destructive changes carry are read from it, the new template's over the deployed one's, and the cloud assembly's over both.
		f := &diffFormatter{root: node(t, "test-stack",
			`{"Resources": {
				"Removed": {"Type": "AWS::SNS::Topic", "Metadata": {"aws:cdk:path": "test-stack/Removed/Resource"}},
				"Retyped": {"Type": "AWS::SQS::Queue", "Metadata": {"aws:cdk:path": "test-stack/Old/Resource"}},
				"Mapped": {"Type": "AWS::SNS::Topic", "Metadata": {"aws:cdk:path": "test-stack/Mapped/Resource"}}
			}}`,
			`{"Resources": {"Retyped": {"Type": "AWS::SNS::Topic", "Metadata": {"aws:cdk:path": "test-stack/New/Resource"}}}}`,
		)}
		f.root.paths = map[string]string{"Mapped": "test-stack/FromAssembly/Resource"}
		wantDestructive(t, stackDiff(t, f, diffFormatOptions{}).destructiveChanges,
			iohost.DestructiveChange{StackName: "test-stack", LogicalID: "Removed", ResourceType: "AWS::SNS::Topic", ConstructPath: "test-stack/Removed/Resource", Impact: cfndiff.WillDestroy},
			iohost.DestructiveChange{StackName: "test-stack", LogicalID: "Mapped", ResourceType: "AWS::SNS::Topic", ConstructPath: "test-stack/FromAssembly/Resource", Impact: cfndiff.WillDestroy},
			iohost.DestructiveChange{StackName: "test-stack", LogicalID: "Retyped", ResourceType: "AWS::SQS::Queue", ConstructPath: "test-stack/New/Resource", Impact: cfndiff.WillReplace},
		)
	})
}

func TestDiffDestructiveChangesUpstream(t *testing.T) {
	t.Run("reports destructive changes per stack", func(t *testing.T) {
		e := newDiffEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: `{"Resources": {"OldTopic": {"Type": "AWS::SNS::Topic", "Metadata": {"aws:cdk:path": "Stack1/OldTopic/Resource"}}}}`})
		res := e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Stacks: all(), Method: &TemplateOnlyDiff{}})
		want := []iohost.DestructiveChange{{StackName: "Stack1", LogicalID: "OldTopic", ResourceType: "AWS::SNS::Topic", ConstructPath: "Stack1/OldTopic/Resource", Impact: cfndiff.WillDestroy}}
		d := e.stackDiffs(t)
		if len(d) != 1 {
			t.Fatalf("%d CDK_TOOLKIT_I4002 messages, want 1", len(d))
		}
		wantDestructive(t, d[0].DestructiveChanges, want...)
		wantDestructive(t, res.Stacks[0].DestructiveChanges, want...)
	})
}
