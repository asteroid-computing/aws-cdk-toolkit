// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package toolkit

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// Tests of J.6's decisions at the action, against L.1's model (J.6-D12); the formatter's are in diffformat_test.go, and the change set's cleanup (J.6-D7) in internal/deploy.

// sentParameters returns the parameters of the first CreateChangeSet call, by key: the value sent, or "(previous)" for UsePreviousValue.
func (e *deployEnv) sentParameters(t *testing.T) map[string]string {
	t.Helper()
	calls := e.f.CallsTo("CreateChangeSet")
	if len(calls) == 0 {
		t.Fatal("no CreateChangeSet call")
	}
	out := map[string]string{}
	for i := 1; ; i++ {
		prefix := "Parameters.member." + strconv.Itoa(i) + "."
		key := calls[0].Params.Get(prefix + "ParameterKey")
		if key == "" {
			return out
		}
		if calls[0].Params.Get(prefix+"UsePreviousValue") == "true" {
			out[key] = "(previous)"
		} else {
			out[key] = calls[0].Params.Get(prefix + "ParameterValue")
		}
	}
}

// J.6-D8: the change set gets the parameters a deployment would send.
func TestDiffChangeSetParameters(t *testing.T) {
	const template = `{"Parameters": {"P": {"Type": "String", "Default": "default"}, "Q": {"Type": "String"}}, "Resources": {"Handle": {"Type": "AWS::CloudFormation::WaitConditionHandle"}}}`
	src := func(t *testing.T) Source {
		dir := writeAssembly(t, handStack{id: "Params", resources: handles("Handle")})
		if err := os.WriteFile(filepath.Join(dir, "Params.template.json"), []byte(template), 0o644); err != nil {
			t.Fatal(err)
		}
		return inDir(dir)(t)
	}
	deployed := func(e *deployEnv) {
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Params", TemplateBody: template, Parameters: []types.Parameter{
			{ParameterKey: aws.String("P"), ParameterValue: aws.String("deployed")},
			{ParameterKey: aws.String("Q"), ParameterValue: aws.String("given")},
		}})
	}
	t.Run("deployed values are kept, a value without a default included", func(t *testing.T) {
		e := newDiffEnv(t)
		deployed(e)
		e.mustDiff(t, src, DiffOptions{Method: &ChangeSetDiff{NoFallback: true}})
		if got, want := e.sentParameters(t), map[string]string{"P": "(previous)", "Q": "(previous)"}; !maps.Equal(got, want) {
			t.Errorf("parameters = %v, want %v", got, want)
		}
	})
	t.Run("values given override them, for every stack or for one", func(t *testing.T) {
		e := newDiffEnv(t)
		deployed(e)
		e.mustDiff(t, src, DiffOptions{Method: &ChangeSetDiff{NoFallback: true, Parameters: StackParameters{Values: map[string]string{"P": "all", "Params:Q": "mine"}}}})
		if got, want := e.sentParameters(t), map[string]string{"P": "all", "Q": "mine"}; !maps.Equal(got, want) {
			t.Errorf("parameters = %v, want %v", got, want)
		}
	})
	t.Run("ReplaceExisting gives the template's defaults, as upstream's diff does", func(t *testing.T) {
		e := newDiffEnv(t)
		deployed(e)
		e.mustDiff(t, src, DiffOptions{Method: &ChangeSetDiff{NoFallback: true, Parameters: StackParameters{Values: map[string]string{"Q": "x"}, ReplaceExisting: true}}})
		if got, want := e.sentParameters(t), map[string]string{"Q": "x"}; !maps.Equal(got, want) {
			t.Errorf("parameters = %v, want %v", got, want)
		}
	})
	t.Run("a parameter without a value or a default falls back, as its deployment would fail", func(t *testing.T) {
		e := newDiffEnv(t)
		e.mustDiff(t, src, DiffOptions{Method: &ChangeSetDiff{}})
		if !e.hasText(fallbackInfo) || len(e.f.CallsTo("CreateChangeSet")) != 0 {
			t.Error("want the fallback, before any change set")
		}
	})
}

// The change-set method publishes the stack's template first: its template asset, or a template too large to pass directly that has none, which upstream never uploads.
func TestDiffChangeSetPublishesTemplates(t *testing.T) {
	t.Run("a template too large to pass directly is uploaded before its change set", func(t *testing.T) {
		e := newDiffEnv(t)
		toolkitStack(e, "23")
		e.mustDiff(t, large, DiffOptions{Method: &ChangeSetDiff{NoFallback: true}})
		wantLargeTemplateUploaded(t, e, "CreateChangeSet")
		if e.hasText(fallbackInfo) {
			t.Error("the diff fell back to the templates, want the change set's")
		}
	})
	t.Run("a stack's template asset is published before its change set", func(t *testing.T) {
		e := newDiffEnv(t)
		e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Method: &ChangeSetDiff{NoFallback: true}})
		put, created := e.opIndex("PutObject", anyCall), e.opIndex("CreateChangeSet", func(c awsfake.Call) bool { return c.Params.Get("TemplateURL") != "" })
		if put < 0 || created < 0 || put > created {
			t.Errorf("uploaded at call %d, change set from the template's URL at %d; want the upload first", put, created)
		}
	})
	t.Run("a failed publish falls back to the templates", func(t *testing.T) {
		e := newDiffEnv(t)
		e.f.OnError("PutObject", http.StatusForbidden, awsfake.S3Error("AccessDenied", "denied"))
		res := e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{})
		if !e.hasText(fallbackInfo) || len(e.f.CallsTo("CreateChangeSet")) != 0 {
			t.Error("want the fallback, before any change set")
		}
		resource(t, res.Stacks[0].Diff, "MyBucketF68F3FF0")
	})
	t.Run("a failed publish fails the diff with NoFallback", func(t *testing.T) {
		e := newDiffEnv(t)
		e.f.OnError("PutObject", http.StatusForbidden, awsfake.S3Error("AccessDenied", "denied"))
		_, err := e.diff(t, fixture("stack-with-bucket"), DiffOptions{Method: &ChangeSetDiff{NoFallback: true}})
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Code != "ChangeSetCreationFailed" {
			t.Errorf("error = %v, want ChangeSetCreationFailed", err)
		}
		// The span still ends (K.3-D10).
		if n := len(e.rec.WithCode(iohost.ToolkitI4001.ID)); n != 1 {
			t.Errorf("%d CDK_TOOLKIT_I4001 messages, want the span's end", n)
		}
	})
}

// J.6-D10: FormattedDiff.Security is the security diff, where upstream's is the stack diff.
func TestDiffSecurityField(t *testing.T) {
	e := newDiffEnv(t)
	e.mustDiff(t, fixture("stack-with-role"), DiffOptions{Method: &TemplateOnlyDiff{}})
	d := e.stackDiffs(t)[0].FormattedDiff
	if !strings.HasPrefix(d.Security, "Stack Stack1 ") || !strings.Contains(d.Security, "IAM Statement Changes") || strings.Contains(d.Security, "Resources") {
		t.Errorf("Security = %q, want the security diff alone", d.Security)
	}
	if !strings.Contains(d.Diff, "Resources") {
		t.Errorf("Diff = %q, want the stack diff", d.Diff)
	}
}

// Templates are read through the lookup role, best effort: when it can't be assumed, a warning, and the deploy role.
func TestDiffLookupRoleBestEffort(t *testing.T) {
	e := newDeployEnv(t)
	res := e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Method: &TemplateOnlyDiff{}})
	if !slices.ContainsFunc(e.rec.Messages(), func(m iohost.Message) bool {
		return m.Level == iohost.LevelWarn && strings.Contains(m.Text, "lookup-role")
	}) {
		t.Errorf("warnings = %q, want one about the lookup role", textMessages(e.rec, iohost.LevelWarn))
	}
	resource(t, res.Stacks[0].Diff, "MyBucketF68F3FF0")
}

// The change sets CloudFormation creates for nested stacks are described and used for their diffs, at every depth.
func TestDiffNestedChangeSets(t *testing.T) {
	const (
		nestedARN = "arn:aws:cloudformation:eu-west-3:11111:stack/Root-Nested-1/1"
		deeperARN = "arn:aws:cloudformation:eu-west-3:11111:stack/Root-Nested-1-Deeper-2/2"
	)
	stack := func(id string) map[string]any {
		return map[string]any{"Type": "AWS::CloudFormation::Stack", "Properties": map[string]any{"TemplateURL": "url"}, "Metadata": map[string]any{"aws:asset:path": id + ".nested.template.json"}}
	}
	var dir string
	src := func(t *testing.T) Source { return inDir(dir)(t) }
	setup := func(t *testing.T, e *deployEnv) {
		dir = writeAssembly(t, handStack{id: "Root", resources: map[string]any{"Nested": stack("Nested")}})
		writeJSON(t, filepath.Join(dir, "Nested.nested.template.json"), map[string]any{"Resources": map[string]any{"Deeper": stack("Deeper")}})
		writeJSON(t, filepath.Join(dir, "Deeper.nested.template.json"), map[string]any{"Resources": map[string]any{"Res": map[string]any{"Type": "AWS::SNS::Topic", "Metadata": map[string]any{"aws:cdk:path": "new/path"}}}})
		root, err := os.ReadFile(filepath.Join(dir, "Root.template.json"))
		if err != nil {
			t.Fatal(err)
		}
		nested, err := os.ReadFile(filepath.Join(dir, "Nested.nested.template.json"))
		if err != nil {
			t.Fatal(err)
		}
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Root", TemplateBody: string(root), PhysicalIDs: map[string]string{"Nested": nestedARN}})
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Root-Nested-1", ID: nestedARN, TemplateBody: string(nested), PhysicalIDs: map[string]string{"Deeper": deeperARN}})
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Root-Nested-1-Deeper-2", ID: deeperARN, TemplateBody: `{"Resources": {"Res": {"Type": "AWS::SNS::Topic", "Metadata": {"aws:cdk:path": "old/path"}}}}`})
	}
	t.Run("with change sets", func(t *testing.T) {
		e := newDiffEnv(t)
		setup(t, e)
		// The nested stacks' change sets are the hierarchy CloudFormation creates under the root's, which IncludeNestedStacks asks for, so deleting the root's deletes them too, and they must be described first.
		// The deeper stack's change set has no changes, which hides the metadata-only difference its templates show.
		deeperCS := e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "Root-Nested-1-Deeper-2", Name: "deeper", Changes: []types.Change{}})
		nestedCS := e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "Root-Nested-1", Name: "nested", Changes: []types.Change{{Type: types.ChangeTypeResource, ResourceChange: &types.ResourceChange{Action: types.ChangeActionModify, LogicalResourceId: aws.String("Deeper"), PhysicalResourceId: aws.String(deeperARN), ResourceType: aws.String("AWS::CloudFormation::Stack"), ChangeSetId: aws.String(deeperCS)}}}, IncludeNestedStacks: true})
		e.m.OverrideNextChangeSetChanges([]types.Change{{Type: types.ChangeTypeResource, ResourceChange: &types.ResourceChange{Action: types.ChangeActionModify, LogicalResourceId: aws.String("Nested"), PhysicalResourceId: aws.String(nestedARN), ResourceType: aws.String("AWS::CloudFormation::Stack"), ChangeSetId: aws.String(nestedCS)}}})
		res := e.mustDiff(t, src, DiffOptions{Method: &ChangeSetDiff{NoFallback: true}})
		var described []string
		for _, c := range e.f.CallsTo("DescribeChangeSet") {
			described = append(described, c.Params.Get("ChangeSetName"))
		}
		if !slices.Contains(described, nestedCS) || !slices.Contains(described, deeperCS) {
			t.Errorf("described %q, want both nested change sets", described)
		}
		if n := res.Stacks[0].Nested[0].Nested[0].Diff.DifferenceCount(); n != 0 {
			t.Errorf("the deeper stack's diff has %d differences, want none", n)
		}
		// Deleting the root's change set took the hierarchy with it.
		for _, st := range e.m.Stacks() {
			if len(st.ChangeSets) != 0 {
				t.Errorf("stack %s has %d change sets left, want none", st.Name, len(st.ChangeSets))
			}
		}
	})
	t.Run("without, the templates' difference shows", func(t *testing.T) {
		e := newDiffEnv(t)
		setup(t, e)
		res := e.mustDiff(t, src, DiffOptions{Method: &TemplateOnlyDiff{}})
		if d := res.Stacks[0].Nested[0].Nested[0]; d.PhysicalName != "Root-Nested-1-Deeper-2" || d.Diff.DifferenceCount() == 0 {
			t.Errorf("the deeper stack %s's diff has %d differences, want some", d.PhysicalName, d.Diff.DifferenceCount())
		}
	})
}

// A change set CloudFormation is still computing when the context is done can't be deleted, so it is left, with a warning naming it and the stack it created, and the diff fails with the context's error, as the toolkit's Cancellation section says.
func TestDiffCancelledWhileComputing(t *testing.T) {
	e := newDiffEnv(t)
	e.m.OverrideNextChangeSetStatus("CREATE_IN_PROGRESS", "", "UNAVAILABLE")
	var err error
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		_, err = e.tk.Diff(ctx, fixtureSource(t, "stack-with-bucket", ""), DiffOptions{})
	})
	if !errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "InvalidChangeSetStatus") {
		t.Errorf("error = %v, want the context's alone", err)
	}
	if w := textMessages(e.rec, iohost.LevelWarn); len(w) != 1 || !strings.Contains(w[0], "Could not delete change set arn:") || !strings.Contains(w[0], "cdk-diff-change-set-") || !strings.Contains(w[0], "left on stack Stack1, which it created in REVIEW_IN_PROGRESS") {
		t.Errorf("warnings = %q, want one naming the change set and the stack left", w)
	}
	if e.hasText(fallbackInfo) || e.hasText(" failed: ") {
		t.Error("want neither the fallback nor the change set's failure")
	}
	if s, ok := e.m.Stack("Stack1"); !ok || len(s.ChangeSets) != 1 {
		t.Errorf("stack Stack1 = %+v, want it left with the change set", s)
	}
}

// A change set that can't be deleted on the way out of a successful diff is a warning, and the diff goes on, rather than an error the fallback hides.
func TestDiffCleanupFailureWarns(t *testing.T) {
	e := newDiffEnv(t)
	e.f.OnError("DeleteChangeSet", http.StatusBadRequest, accessDeniedResponse)
	res := e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Method: &ChangeSetDiff{NoFallback: true}})
	if w := textMessages(e.rec, iohost.LevelWarn); len(w) != 1 || !strings.Contains(w[0], "Could not delete change set ") || !strings.Contains(w[0], "not allowed") {
		t.Errorf("warnings = %q, want the failed deletion", w)
	}
	resource(t, res.Stacks[0].Diff, "MyBucketF68F3FF0")
}
