// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"errors"
	"flag"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The tests of upstream's actions/diff.test.ts, 27 of its 31, against the AWS fake's CloudFormation model rather than mocks of Deployments and createDiffChangeSet; the other four are in diffdestructive_test.go and changesettemplates_test.go; then the corpus goldens, nested stacks, and tests of where the diff departs from upstream's.
// Upstream's spies on readCurrentTemplateWithNestedStacks become stacks set up in the model, and its global mock of the deployed template, empty, becomes no stack deployed.

var update = flag.Bool("update", false, "rewrite the golden files from the current output")

// newDiffEnv returns a deploy env whose credentials may also assume the fixtures' lookup roles, so that templates are read through them without the best-effort warning.
func newDiffEnv(t *testing.T) *deployEnv {
	t.Helper()
	e := newDeployEnv(t)
	e.f.RegisterRole("123456789012", "arn:aws:iam::123456789012:role/cdk-hnb659fds-lookup-role-123456789012-us-east-1", "11111")
	e.f.RegisterRole("11111", "arn:aws:iam::11111:role/cdk-hnb659fds-lookup-role-11111-eu-west-3")
	return e
}

// diff diffs src in a synctest bubble.
func (e *deployEnv) diff(t *testing.T, src func(t *testing.T) Source, opts DiffOptions) (*DiffResult, error) {
	t.Helper()
	var res *DiffResult
	var err error
	synctest.Test(t, func(t *testing.T) {
		res, err = e.tk.Diff(t.Context(), src(t), opts)
	})
	return res, err
}

// mustDiff diffs src, failing the test on an error.
func (e *deployEnv) mustDiff(t *testing.T, src func(t *testing.T) Source, opts DiffOptions) *DiffResult {
	t.Helper()
	res, err := e.diff(t, src, opts)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// fixtureFile returns the path of a file in a copy of the named fixture's assembly.
func fixtureFile(t *testing.T, fixture, file string) string {
	return filepath.Join(fixtures.CloudAssembly(t, fixture), file)
}

// deployedFrom sets up a stack named name deployed with the template file of a fixture.
func (e *deployEnv) deployedFrom(t *testing.T, name, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	e.m.CreateStackSync(awsfake.StackSetup{Name: name, TemplateBody: string(b)})
}

// stackDiffs returns the payloads of the CDK_TOOLKIT_I4002 messages.
func (e *deployEnv) stackDiffs(t *testing.T) []iohost.StackDiff {
	t.Helper()
	var out []iohost.StackDiff
	for _, m := range e.rec.WithCode(iohost.ToolkitI4002.ID) {
		d, ok := iohost.ToolkitI4002.Data(m)
		if !ok {
			t.Fatalf("CDK_TOOLKIT_I4002 data = %#v", m.Data)
		}
		out = append(out, d)
	}
	return out
}

// resource returns the named resource's difference in d, failing the test when there is none.
func resource(t *testing.T, d *cfndiff.TemplateDiff, id string) *cfndiff.ResourceDifference {
	t.Helper()
	r, ok := d.Resources.Get(id)
	if !ok {
		t.Fatalf("no difference of %s", id)
	}
	return r
}

// wantAddition fails the test unless r adds the resource new, written as JSON.
func wantAddition(t *testing.T, r *cfndiff.ResourceDifference, new string) {
	t.Helper()
	got, err := cfntemplate.FormatJSON(r.New, "")
	if err != nil {
		t.Fatal(err)
	}
	if !r.IsAddition() || r.IsRemoval() || r.HasOld || r.Old != nil || string(got) != new {
		t.Errorf("difference = %+v with new value %s, want the addition of %s", r, got, new)
	}
}

// hasText reports whether any message's text contains text.
func (e *deployEnv) hasText(text string) bool {
	return slices.ContainsFunc(e.rec.Messages(), func(m iohost.Message) bool { return strings.Contains(m.Text, text) })
}

// accessDeniedResponse is a query-protocol error response refusing a call.
const accessDeniedResponse = `<ErrorResponse><Error><Type>Sender</Type><Code>AccessDenied</Code><Message>not allowed</Message></Error><RequestId>1</RequestId></ErrorResponse>`

const (
	sensitiveWarning = "This deployment will make potentially sensitive changes according to your current security approval level"
	bucketAddition   = `{"Type":"AWS::S3::Bucket","UpdateReplacePolicy":"Retain","DeletionPolicy":"Retain","Metadata":{"aws:cdk:path":"Stack1/MyBucket/Resource"}}`
	fallbackInfo     = "Could not create a change set, will base the diff on template differences"
)

// wantRoleStatement fails the test unless d adds stack-with-role's statement, and removes none.
func wantRoleStatement(t *testing.T, d *cfndiff.TemplateDiff) {
	t.Helper()
	s := d.IAM.Statements
	if len(s.Additions) != 1 || len(s.Removals) != 0 {
		t.Fatalf("statements = %+v, want one addition", s)
	}
	a := s.Additions[0]
	if a.Actions.Not || !slices.Equal(a.Actions.Values, []string{"sts:AssumeRole"}) || a.Condition != nil || a.Effect != cfndiff.EffectAllow || a.Principals.Not || !slices.Equal(a.Principals.Values, []string{"AWS:arn"}) {
		t.Errorf("statement = %+v, want stack-with-role's", a)
	}
}

func TestDiffUpstream(t *testing.T) {
	t.Run("sends diff to IoHost", func(t *testing.T) {
		e := newDiffEnv(t)
		e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Stacks: all()})
		msg := oneMessage(t, e.rec, iohost.ToolkitI4001.ID)
		data, ok := iohost.ToolkitI4001.Data(msg)
		if msg.Action != iohost.ActionDiff || msg.Level != iohost.LevelResult || !strings.Contains(msg.Text, "✨ Number of stacks with differences: 1") {
			t.Errorf("CDK_TOOLKIT_I4001 = %+v", msg)
		}
		if !ok || data.NumStacksWithChanges != 1 || len(data.Stacks) != 1 || data.Stacks[0].Stack.StackName != "Stack1" {
			t.Errorf("CDK_TOOLKIT_I4001 data = %+v, want Stack1 changed", msg.Data)
		}
	})
	t.Run("returns diff", func(t *testing.T) {
		e := newDiffEnv(t)
		res := e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Stacks: all()})
		wantAddition(t, resource(t, res.Stacks[0].Diff, "MyBucketF68F3FF0"), bucketAddition)
	})
	t.Run("returns diff augmented with moves", func(t *testing.T) {
		// Upstream's spy gives the diff a deployed template without Resources, and only its GetTemplate holds the bucket; the model has one template, so the old bucket's removal is marked too.
		e := newMovesEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: `{"Resources": {"OldLogicalID": {"Type": "AWS::S3::Bucket", "UpdateReplacePolicy": "Retain", "DeletionPolicy": "Retain", "Metadata": {"aws:cdk:path": "Stack1/OldLogicalID/Resource"}}}}`})
		res := e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Stacks: all(), IncludeMoves: true})
		r := resource(t, res.Stacks[0].Diff, "MyBucketF68F3FF0")
		wantAddition(t, r, bucketAddition)
		if want := (cfndiff.Move{Direction: "from", StackName: "Stack1", LogicalID: "OldLogicalID"}); r.Move == nil || *r.Move != want {
			t.Errorf("move = %+v, want %+v", r.Move, want)
		}
		if want := (cfndiff.Move{Direction: "to", StackName: "Stack1", LogicalID: "MyBucketF68F3FF0"}); resource(t, res.Stacks[0].Diff, "OldLogicalID").Move == nil || *resource(t, res.Stacks[0].Diff, "OldLogicalID").Move != want {
			t.Errorf("removal's move = %+v, want %+v", resource(t, res.Stacks[0].Diff, "OldLogicalID").Move, want)
		}
	})
	t.Run("returns multiple template diffs", func(t *testing.T) {
		e := newDiffEnv(t)
		res := e.mustDiff(t, fixture("two-different-stacks"), DiffOptions{Stacks: all()})
		if len(res.Stacks) != 2 {
			t.Fatalf("%d stacks, want 2", len(res.Stacks))
		}
		wantAddition(t, resource(t, res.Stacks[0].Diff, "MyBucketF68F3FF0"), bucketAddition)
		wantAddition(t, resource(t, res.Stacks[1].Diff, "MyQueueE6CA6235"), `{"Type":"AWS::SQS::Queue","UpdateReplacePolicy":"Delete","DeletionPolicy":"Delete","Metadata":{"aws:cdk:path":"Stack2/MyQueue/Resource"}}`)
	})
	t.Run("security diff", func(t *testing.T) {
		e := newDiffEnv(t)
		res := e.mustDiff(t, fixture("stack-with-role"), DiffOptions{
			Stacks: cloudassembly.Selector{Strategy: cloudassembly.StrategyPatternMustMatchSingle, Patterns: []string{"Stack1"}},
			Method: &TemplateOnlyDiff{ProcessedTemplate: true},
		})
		if !slices.ContainsFunc(e.rec.Messages(), func(m iohost.Message) bool {
			return m.Action == iohost.ActionDiff && m.Level == iohost.LevelWarn && m.Code == iohost.ToolkitW4003.ID && strings.Contains(m.Text, sensitiveWarning)
		}) {
			t.Error("want the warning")
		}
		if shown := e.rec.WithCode(iohost.ToolkitI4004.ID); len(shown) != 1 || shown[0].Level != iohost.LevelInfo || !strings.Contains(shown[0].Text, "IAM Statement Changes") {
			t.Errorf("CDK_TOOLKIT_I4004 messages = %+v, want the security changes", shown)
		}
		d := e.stackDiffs(t)
		if len(d) != 1 || !strings.Contains(d[0].FormattedDiff.Security, "IAM Statement Changes") {
			t.Errorf("CDK_TOOLKIT_I4002 data = %+v, want the security diff", d)
		}
		wantRoleStatement(t, res.Stacks[0].Diff)
	})
	t.Run("no security diff", func(t *testing.T) {
		e := newDiffEnv(t)
		e.mustDiff(t, fixture("two-empty-stacks"), DiffOptions{Stacks: all()})
		for _, d := range e.stackDiffs(t) {
			if d.FormattedDiff.Security != "" {
				t.Errorf("%s's security diff = %q, want none", d.Stack.StackName, d.FormattedDiff.Security)
			}
		}
	})
	t.Run("security diff detects changes in nested stacks", func(t *testing.T) {
		e := newDiffEnv(t)
		role := func(service string) map[string]any {
			return map[string]any{"Resources": map[string]any{"Role": map[string]any{"Type": "AWS::IAM::Role", "Properties": map[string]any{"AssumeRolePolicyDocument": map[string]any{"Statement": []any{map[string]any{"Effect": "Allow", "Principal": map[string]any{"Service": service}, "Action": "sts:AssumeRole"}}}}}}}
		}
		src := nestedAssembly(t, map[string]map[string]any{
			"IamChild":   role("lambda.amazonaws.com"),
			"IamChild2":  role("ec2.amazonaws.com"),
			"NoSecChild": {"Resources": map[string]any{"Topic": map[string]any{"Type": "AWS::SNS::Topic"}}},
		})
		e.mustDiff(t, src, DiffOptions{Stacks: all(), Method: &TemplateOnlyDiff{ProcessedTemplate: true}})
		if !e.hasText(sensitiveWarning) {
			t.Error("want the warning")
		}
		d := e.stackDiffs(t)
		if len(d) != 1 || !strings.Contains(d[0].FormattedDiff.Security, "sts:AssumeRole") || d[0].NumStacksWithSecurityChanges != 2 {
			t.Errorf("CDK_TOOLKIT_I4002 data = %+v, want the nested stacks' security changes, in 2 stacks", d)
		}
	})
	t.Run("TemplateOnly diff method does not try to find changeSet", func(t *testing.T) {
		e := newDiffEnv(t)
		e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Stacks: all(), Method: &TemplateOnlyDiff{ProcessedTemplate: true}})
		if e.hasText("Could not create a change set") || len(e.f.CallsTo("CreateChangeSet")) != 0 {
			t.Error("want no change set")
		}
		if msg := oneMessage(t, e.rec, iohost.ToolkitI4001.ID); !strings.Contains(msg.Text, "✨ Number of stacks with differences: 1") {
			t.Errorf("CDK_TOOLKIT_I4001 = %q", msg.Text)
		}
	})
}

// nestedAssembly returns a source of a stack, Root, whose CDK-managed nested stacks have the templates given, by logical ID, in name order.
func nestedAssembly(t *testing.T, nested map[string]map[string]any) func(t *testing.T) Source {
	return func(t *testing.T) Source {
		resources := map[string]any{}
		for id := range nested {
			resources[id] = map[string]any{"Type": "AWS::CloudFormation::Stack", "Properties": map[string]any{"TemplateURL": "url"}, "Metadata": map[string]any{"aws:asset:path": id + ".nested.template.json"}}
		}
		dir := writeAssembly(t, handStack{id: "Root", resources: resources})
		for id, tpl := range nested {
			writeJSON(t, filepath.Join(dir, id+".nested.template.json"), tpl)
		}
		return inDir(dir)(t)
	}
}

// writeJSON writes v to path as JSON.
func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := cfntemplate.FormatJSON(toTemplate(t, v), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// toTemplate returns v, of maps, slices and strings, as a template value, its members in name order.
func toTemplate(t *testing.T, v any) any {
	switch v := v.(type) {
	case map[string]any:
		o := &cfntemplate.Object{}
		for _, k := range slices.Sorted(maps.Keys(v)) {
			o.Set(k, toTemplate(t, v[k]))
		}
		return o
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = toTemplate(t, e)
		}
		return out
	}
	return v
}

func TestDiffChangeSetUpstream(t *testing.T) {
	t.Run("ChangeSet diff method falls back to template only if changeset not found", func(t *testing.T) {
		e := newDiffEnv(t)
		e.f.OnError("CreateChangeSet", http.StatusBadRequest, accessDeniedResponse)
		e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Stacks: all(), Method: &ChangeSetDiff{}})
		if !e.hasText(fallbackInfo) {
			t.Error("want the fallback's info")
		}
		if !slices.ContainsFunc(e.rec.Messages(), func(m iohost.Message) bool {
			return m.Level == iohost.LevelDebug && strings.Contains(m.Text, "not allowed")
		}) {
			t.Error("want the reason at debug level")
		}
	})
	t.Run("ChangeSet diff method with import existing resources option enabled", func(t *testing.T) {
		e := newDiffEnv(t)
		e.m.OverrideNextChangeSetChanges([]types.Change{{Type: types.ChangeTypeResource, ResourceChange: &types.ResourceChange{Action: types.ChangeActionImport, LogicalResourceId: aws.String("MyBucketF68F3FF0"), ResourceType: aws.String("AWS::S3::Bucket")}}})
		res := e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Stacks: all(), Method: &ChangeSetDiff{ImportExistingResources: true}})
		if got := e.f.CallsTo("CreateChangeSet")[0].Params.Get("ImportExistingResources"); got != "true" {
			t.Errorf("ImportExistingResources = %q, want true", got)
		}
		if r := resource(t, res.Stacks[0].Diff, "MyBucketF68F3FF0"); !r.Import {
			t.Errorf("bucket = %+v, want an import", r)
		}
	})
	t.Run("ChangeSet diff method throws if changeSet fails and fallBackToTemplate = false", func(t *testing.T) {
		e := newDiffEnv(t)
		e.f.OnError("CreateChangeSet", http.StatusBadRequest, accessDeniedResponse)
		_, err := e.diff(t, fixture("stack-with-bucket"), DiffOptions{Stacks: all(), Method: &ChangeSetDiff{NoFallback: true}})
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Code != "ChangeSetCreationFailed" || !strings.Contains(err.Error(), "Could not create a change set, and '--method=change-set' was specified") {
			t.Errorf("error = %v, want ChangeSetCreationFailed", err)
		}
	})
	t.Run("ChangeSet diff cleans up the failed change set and empty stack when validation fails", func(t *testing.T) {
		e := newDiffEnv(t)
		e.f.On("ListHookResults", awsfake.QueryResponse("ListHookResults", &cloudformation.ListHookResultsOutput{}))
		e.m.OverrideNextChangeSetStatus("FAILED", "Resource of type 'AWS::S3::Bucket' with identifier 'mybucket' already exists.", "UNAVAILABLE")
		e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Stacks: all(), Method: &ChangeSetDiff{}})
		deletes := e.f.CallsTo("DeleteChangeSet")
		if len(deletes) == 0 || !strings.Contains(deletes[0].Params.Get("ChangeSetName"), "cdk-diff-change-set") {
			t.Errorf("DeleteChangeSet calls = %+v, want the change set deleted", deletes)
		}
		if len(e.f.CallsTo("DeleteStack")) == 0 {
			t.Error("want the empty stack deleted")
		}
		e.wantGone(t, "Stack1")
		if !slices.ContainsFunc(e.rec.Messages(), func(m iohost.Message) bool { return m.Level == iohost.LevelWarn && strings.Contains(m.Text, "failed") }) {
			t.Error("want the warning saying why the change set failed")
		}
	})
	t.Run("ChangeSet diff method creates changeset for new stacks when fallBackToTemplate = false", func(t *testing.T) {
		e := newDiffEnv(t)
		e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Stacks: all(), Method: &ChangeSetDiff{NoFallback: true}})
		creates := e.f.CallsTo("CreateChangeSet")
		if len(creates) != 1 || creates[0].Params.Get("ChangeSetType") != "CREATE" {
			t.Errorf("CreateChangeSet calls = %+v, want one CREATE", creates)
		}
	})
	t.Run("ChangeSet diff method uses the provided change set name", func(t *testing.T) {
		e := newDiffEnv(t)
		e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Stacks: all(), Method: &ChangeSetDiff{NoFallback: true, ChangeSetName: "my-custom-change-set"}})
		creates := e.f.CallsTo("CreateChangeSet")
		if len(creates) != 1 || creates[0].Params.Get("ChangeSetName") != "my-custom-change-set" {
			t.Errorf("CreateChangeSet calls = %+v, want my-custom-change-set", creates)
		}
	})
	t.Run("ChangeSet diff method defaults to a uniquely named change set", func(t *testing.T) {
		e := newDiffEnv(t)
		for range 2 {
			e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Stacks: all(), Method: &ChangeSetDiff{NoFallback: true}})
		}
		var names []string
		for _, c := range e.f.CallsTo("CreateChangeSet") {
			names = append(names, c.Params.Get("ChangeSetName"))
		}
		unique := regexp.MustCompile(`^cdk-diff-change-set-.+`)
		if len(names) != 2 || !unique.MatchString(names[0]) || !unique.MatchString(names[1]) || names[0] == names[1] {
			t.Errorf("change set names = %q, want two unique cdk-diff-change-set-<uuid>", names)
		}
	})
	t.Run("ChangeSet diff deletes stack created in REVIEW_IN_PROGRESS for new stacks", func(t *testing.T) {
		e := newDiffEnv(t)
		e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Stacks: all(), Method: &ChangeSetDiff{NoFallback: true}})
		deletes := e.f.CallsTo("DeleteStack")
		if len(deletes) != 1 || stackNameOf(deletes[0].Params.Get("StackName")) != "Stack1" || !strings.HasPrefix(deletes[0].Params.Get("StackName"), "arn:") {
			t.Errorf("DeleteStack calls = %+v, want Stack1's, by its ARN", deletes)
		}
		e.wantGone(t, "Stack1")
	})
	t.Run("ChangeSet diff waits for the REVIEW_IN_PROGRESS stack to finish deleting", func(t *testing.T) {
		e := newDiffEnv(t)
		e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Stacks: all(), Method: &ChangeSetDiff{NoFallback: true}})
		del := e.opIndex("DeleteStack", anyCall)
		reads := 0
		for _, c := range e.f.Calls()[del+1:] {
			if c.Op == "DescribeStacks" {
				reads++
			}
		}
		if del < 0 || reads == 0 {
			t.Errorf("DeleteStack at call %d, %d reads after it; want the deletion waited for", del, reads)
		}
	})
	t.Run("ChangeSet diff describes the change set with IncludePropertyValues so deploy-time-only changes are surfaced", func(t *testing.T) {
		e := newDiffEnv(t)
		e.deployedFrom(t, "Stack1", fixtureFile(t, "two-empty-stacks", "Stack1.template.json"))
		e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Stacks: all(), Method: &ChangeSetDiff{NoFallback: true}})
		if !slices.ContainsFunc(e.f.CallsTo("DescribeChangeSet"), func(c awsfake.Call) bool { return c.Params.Get("IncludePropertyValues") == "true" }) {
			t.Error("want the change set described with IncludePropertyValues")
		}
	})
	t.Run("ChangeSet diff keeps changes that CloudFormation drops from the IncludePropertyValues description (issue #1780)", func(t *testing.T) {
		e := newDiffEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: `{"Resources": {"MyBucketF68F3FF0": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "old-name"}, "UpdateReplacePolicy": "Retain", "DeletionPolicy": "Retain", "Metadata": {"aws:cdk:path": "Stack1/MyBucket/Resource"}}}}`})
		e.m.OverrideNextChangeSetChanges([]types.Change{{Type: types.ChangeTypeResource, ResourceChange: &types.ResourceChange{
			Action: types.ChangeActionModify, LogicalResourceId: aws.String("MyBucketF68F3FF0"), ResourceType: aws.String("AWS::S3::Bucket"), Replacement: types.ReplacementTrue, Scope: []types.ResourceAttribute{types.ResourceAttributeProperties},
			Details: []types.ResourceChangeDetail{{Target: &types.ResourceTargetDefinition{Attribute: types.ResourceAttributeProperties, Name: aws.String("BucketName"), RequiresRecreation: types.RequiresRecreationAlways}, Evaluation: types.EvaluationTypeStatic, ChangeSource: types.ChangeSourceDirectModification}},
		}}})
		// CloudFormation drops the change from the description with property values, and says so.
		e.f.Handle("DescribeChangeSet", func(c awsfake.Call) awsfake.Response {
			r := e.m.Serve(c)
			if c.Params.Get("IncludePropertyValues") != "true" || !strings.Contains(r.Body, "CREATE_COMPLETE") {
				return r
			}
			return awsfake.Response{Status: http.StatusOK, Body: awsfake.QueryResponse("DescribeChangeSet", &cloudformation.DescribeChangeSetOutput{
				ChangeSetId: aws.String(c.Params.Get("ChangeSetName")), StackId: aws.String(c.Params.Get("StackName")), Status: types.ChangeSetStatusCreateComplete, ExecutionStatus: types.ExecutionStatusAvailable,
				StatusReason: aws.String("[WARN] --include-property-values option can return incomplete ChangeSet data because: Logical Id: MyBucketF68F3FF0, failed property validation"),
			})}
		})
		res := e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Stacks: all(), Method: &ChangeSetDiff{NoFallback: true}})
		var withValues, without bool
		for _, c := range e.f.CallsTo("DescribeChangeSet") {
			withValues = withValues || c.Params.Get("IncludePropertyValues") == "true"
			without = without || c.Params.Get("IncludePropertyValues") == "false"
		}
		if !withValues || !without {
			t.Errorf("described with property values %t, without %t; want both", withValues, without)
		}
		r := resource(t, res.Stacks[0].Diff, "MyBucketF68F3FF0")
		if p, ok := r.Properties.Get("BucketName"); !r.IsDifferent() || !ok || !p.IsDifferent() {
			t.Errorf("bucket = %+v, want BucketName's change kept", r)
		}
		if msg := oneMessage(t, e.rec, iohost.ToolkitI4001.ID); !strings.Contains(msg.Text, "✨ Number of stacks with differences: 1") {
			t.Errorf("CDK_TOOLKIT_I4001 = %q", msg.Text)
		}
	})
	t.Run("ChangeSet diff treats DELETE_IN_PROGRESS stack as non-existent", func(t *testing.T) {
		e := newDiffEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", Status: "DELETE_IN_PROGRESS"})
		// The model refuses a CREATE change set on a stack still being deleted, so the diff falls back.
		e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Stacks: all(), Method: &ChangeSetDiff{}})
		creates := e.f.CallsTo("CreateChangeSet")
		if len(creates) != 1 || creates[0].Params.Get("ChangeSetType") != "CREATE" {
			t.Errorf("CreateChangeSet calls = %+v, want one CREATE", creates)
		}
	})
}

func TestDiffLocalFileUpstream(t *testing.T) {
	emptyStack := func(t *testing.T) string { return fixtureFile(t, "two-empty-stacks", "Stack1.template.json") }
	t.Run("fails with multiple stacks", func(t *testing.T) {
		e := newDiffEnv(t)
		_, err := e.diff(t, fixture("two-empty-stacks"), DiffOptions{Stacks: all(), Method: &LocalFileDiff{Path: fixtureFile(t, "stack-with-bucket", "Stack1.template.json")}})
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Code != "SingleStackRequired" || !strings.Contains(err.Error(), "Can only select one stack when comparing to fixed template.") {
			t.Errorf("error = %v, want SingleStackRequired", err)
		}
	})
	t.Run("fails with bad file path", func(t *testing.T) {
		e := newDiffEnv(t)
		_, err := e.diff(t, fixture("stack-with-bucket"), DiffOptions{Stacks: all(), Method: &LocalFileDiff{Path: filepath.Join(t.TempDir(), "blah.json")}})
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Code != "TemplateFileNotFound" || !strings.Contains(err.Error(), "There is no file at") {
			t.Errorf("error = %v, want TemplateFileNotFound", err)
		}
	})
	t.Run("returns regular diff", func(t *testing.T) {
		e := newDiffEnv(t)
		res := e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Stacks: all(), Method: &LocalFileDiff{Path: emptyStack(t)}})
		wantAddition(t, resource(t, res.Stacks[0].Diff, "MyBucketF68F3FF0"), bucketAddition)
		if n := len(e.f.Calls()); n != 0 {
			t.Errorf("%d AWS calls, want none", n)
		}
	})
	t.Run("returns security diff", func(t *testing.T) {
		e := newDiffEnv(t)
		res := e.mustDiff(t, fixture("stack-with-role"), DiffOptions{Stacks: all(), Method: &LocalFileDiff{Path: emptyStack(t)}})
		if !slices.ContainsFunc(e.rec.Messages(), func(m iohost.Message) bool {
			return m.Action == iohost.ActionDiff && m.Level == iohost.LevelWarn && strings.Contains(m.Text, sensitiveWarning)
		}) {
			t.Error("want the warning")
		}
		wantRoleStatement(t, res.Stacks[0].Diff)
	})
}

func TestDiffMoreUpstream(t *testing.T) {
	t.Run("action disposes of assembly produced by source", func(t *testing.T) {
		e := newDiffEnv(t)
		outdir := t.TempDir()
		synctest.Test(t, func(t *testing.T) {
			if _, err := e.tk.Diff(t.Context(), fixtureSource(t, "stack-with-bucket", outdir), DiffOptions{Stacks: all()}); err != nil {
				t.Fatal(err)
			}
		})
		wantNoLocks(t, outdir)
	})
	t.Run("the stack header shows the environment the stack will be deployed to", func(t *testing.T) {
		e := newDiffEnv(t)
		e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Stacks: all()})
		if msg := oneMessage(t, e.rec, iohost.ToolkitI4002.ID); msg.Level != iohost.LevelResult || !strings.Contains(msg.Text, "Stack Stack1 (aws://123456789012/us-east-1)") {
			t.Errorf("CDK_TOOLKIT_I4002 = %+v, want the annotated header", msg)
		}
	})
	t.Run("a local file diff is not annotated, because it never resolves an environment", func(t *testing.T) {
		e := newDiffEnv(t)
		e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Stacks: all(), Method: &LocalFileDiff{Path: fixtureFile(t, "two-empty-stacks", "Stack1.template.json")}})
		if msg := oneMessage(t, e.rec, iohost.ToolkitI4002.ID); strings.Contains(msg.Text, "aws://") {
			t.Errorf("CDK_TOOLKIT_I4002 = %q, want no environment", msg.Text)
		}
	})
}
