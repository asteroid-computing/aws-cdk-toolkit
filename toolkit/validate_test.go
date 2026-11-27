// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/diagnose"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The tests of upstream's actions/validate.test.ts, its 11 offline cases with Offline set and its 5 online cases against L.1's CloudFormation model rather than a mock of createValidationChangeSet, then tests of M.10's decisions.

// validate validates src in a synctest bubble.
func (e *deployEnv) validate(t *testing.T, src func(t *testing.T) Source, opts ValidateOptions) (*iohost.ValidateResult, error) {
	t.Helper()
	var res *iohost.ValidateResult
	var err error
	synctest.Test(t, func(t *testing.T) {
		res, err = e.tk.Validate(t.Context(), src(t), opts)
	})
	return res, err
}

// offline validates the named fixture with Offline set, with a toolkit that has no AWS access.
func offline(t *testing.T, name string, opts ValidateOptions) (*iohost.ValidateResult, error) {
	t.Helper()
	tk, _ := testToolkit(t)
	opts.Offline = true
	return tk.Validate(t.Context(), fixtureSource(t, name, ""), opts)
}

// edited returns a source of the named fixture, edited in a copy by edit, which is given the copy's directory.
func edited(name string, edit func(t *testing.T, dir string)) func(t *testing.T) Source {
	return func(t *testing.T) Source {
		dir := t.TempDir()
		if err := os.CopyFS(dir, os.DirFS(fixtures.CloudAssembly(t, name))); err != nil {
			t.Fatal(err)
		}
		edit(t, dir)
		return FromAssemblyBuilder(func(_ context.Context, p BuilderProps) (string, error) {
			return p.Outdir, os.CopyFS(p.Outdir, os.DirFS(dir))
		}, AssemblyBuilderOptions{DisableDefaultEnvironment: true})
	}
}

// mustEditJSON edits the JSON file at path, failing the test when it can't.
func mustEditJSON(t *testing.T, path string, edit func(map[string]any)) {
	t.Helper()
	if err := editJSON(path, edit); err != nil {
		t.Fatal(err)
	}
}

// withDeployRole returns a source of stack-with-validation-report whose stack has the deploy role of its environment, which the model's credentials can assume, so that it can be validated online.
func withDeployRole(t *testing.T) Source {
	return edited("stack-with-validation-report", func(t *testing.T, dir string) {
		mustEditJSON(t, filepath.Join(dir, "manifest.json"), func(m map[string]any) {
			props := m["artifacts"].(map[string]any)["Stack1"].(map[string]any)["properties"].(map[string]any)
			props["assumeRoleArn"] = "arn:${AWS::Partition}:iam::123456789012:role/cdk-hnb659fds-deploy-role-123456789012-us-east-1"
		})
	})(t)
}

// badResource is an early-validation failure of a resource type that doesn't exist.
var badResource = awsfake.EarlyValidationError{LogicalID: "BadResource", ResourceType: "AWS::Fake::DoesNotExist", StatusReason: "Resource type AWS::Fake::DoesNotExist does not exist", Path: "/Resources/BadResource/Type", Name: "RESOURCE_TYPE_VALIDATION"}

// wantGone fails the test unless the model holds no stack of the name, and so no change set either.
func (e *deployEnv) wantGone(t *testing.T, name string) {
	t.Helper()
	if s, ok := e.m.Stack(name); ok {
		t.Errorf("stack %s = %s with %d change sets, want it deleted", name, s.Status, len(s.ChangeSets))
	}
}

// warnings returns the texts of the CDK_TOOLKIT_W9602 messages.
func (e *deployEnv) warnings() []string {
	var out []string
	for _, m := range e.rec.WithCode(iohost.ToolkitW9602.ID) {
		out = append(out, m.Text)
	}
	return out
}

func TestValidateUpstream(t *testing.T) {
	t.Run("returns failure when report contains failing plugin", func(t *testing.T) {
		res, err := offline(t, "stack-with-validation-report", ValidateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if res.Conclusion != cloudassembly.ConclusionFailure || len(res.PluginReports) != 2 {
			t.Fatalf("result = %+v, want a failure with 2 reports", res)
		}
		r := res.PluginReports[0]
		if r.PluginName != "TestPlugin" || r.Conclusion != cloudassembly.ConclusionFailure || len(r.Violations) != 1 || r.Violations[0].RuleName != "no-public-buckets" || r.Violations[0].ViolatingConstructs[0].ConstructPath != "Stack1/MyBucket/Resource" {
			t.Errorf("first report = %+v, want TestPlugin's failure of no-public-buckets in Stack1/MyBucket/Resource", r)
		}
	})
	t.Run("returns success when all plugins pass", func(t *testing.T) {
		res, err := offline(t, "stack-with-passing-validation", ValidateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if res.Conclusion != cloudassembly.ConclusionSuccess || len(res.PluginReports) != 1 || res.PluginReports[0].Conclusion != cloudassembly.ConclusionSuccess || len(res.PluginReports[0].Violations) != 0 {
			t.Errorf("result = %+v, want one passing report", res)
		}
	})
	t.Run("can invoke without options", func(t *testing.T) {
		// Upstream's case passes online false; the zero options validate online here (M.10-D1), so they are tried on the model.
		e := newDeployEnv(t)
		res, err := e.validate(t, fixture("stack-with-bucket"), ValidateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if res.Conclusion != cloudassembly.ConclusionSuccess {
			t.Errorf("conclusion = %s, want success", res.Conclusion)
		}
	})
	t.Run("passes stack selector to synthesis", func(t *testing.T) {
		res, err := offline(t, "stack-with-validation-report", ValidateOptions{Stacks: all()})
		if err != nil {
			t.Fatal(err)
		}
		if res.Conclusion != cloudassembly.ConclusionFailure {
			t.Errorf("conclusion = %s, want failure", res.Conclusion)
		}
	})
	t.Run("parses violation details correctly", func(t *testing.T) {
		res, err := offline(t, "stack-with-validation-report", ValidateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		v := res.PluginReports[0].Violations[0]
		if v.Severity != cloudassembly.ViolationError || v.SuggestedFix != "Set PublicAccessBlockConfiguration on the bucket" || len(v.ViolatingConstructs) != 1 {
			t.Fatalf("violation = %+v, want upstream's details", v)
		}
		r := v.ViolatingConstructs[0].CloudFormationResource
		if r == nil || r.LogicalID != "MyBucketF68F3FF0" || r.TemplatePath != "Stack1.template.json" || !slices.Equal(r.PropertyPaths, []string{"/Resources/MyBucketF68F3FF0"}) {
			t.Errorf("resource = %+v, want MyBucketF68F3FF0 in Stack1.template.json", r)
		}
	})
	t.Run("includes plugin version in report", func(t *testing.T) {
		res, err := offline(t, "stack-with-validation-report", ValidateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if res.PluginReports[0].PluginVersion != "1.0.0" || res.PluginReports[1].PluginVersion != "" {
			t.Errorf("versions = %q, %q, want 1.0.0 and none", res.PluginReports[0].PluginVersion, res.PluginReports[1].PluginVersion)
		}
	})
	t.Run("throws on malformed report", func(t *testing.T) {
		if _, err := offline(t, "stack-with-malformed-validation-report", ValidateOptions{}); err == nil {
			t.Error("Validate succeeded, want an error")
		}
	})
	t.Run("parses stack traces correctly", func(t *testing.T) {
		res, err := offline(t, "stack-with-validation-report", ValidateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		traces := res.PluginReports[0].Violations[0].ViolatingConstructs[0].StackTraces
		if len(traces) == 0 || !strings.Contains(traces[0], "new Bucket (lib/my-stack.ts:12:5)") || !strings.Contains(traces[0], "new MyStack (lib/my-stack.ts:30:5)") {
			t.Errorf("stack traces = %q, want upstream's frames", traces)
		}
	})
	t.Run("IO message payload contains full ValidateResult", func(t *testing.T) {
		tk, rec := testToolkit(t)
		if _, err := tk.Validate(t.Context(), fixtureSource(t, "stack-with-validation-report", ""), ValidateOptions{Offline: true}); err != nil {
			t.Fatal(err)
		}
		msg := oneMessage(t, rec, iohost.ToolkitE9600.ID)
		data, ok := iohost.ToolkitE9600.Data(msg)
		if !ok || data.Conclusion != cloudassembly.ConclusionFailure || !slices.ContainsFunc(data.PluginReports, func(r cloudassembly.PluginReport) bool {
			return r.PluginName == "TestPlugin" && r.Conclusion == cloudassembly.ConclusionFailure
		}) {
			t.Errorf("CDK_TOOLKIT_E9600 data = %+v, want the failing result", msg.Data)
		}
		if msg.Action != iohost.ActionValidate || msg.Level != iohost.LevelError || !strings.Contains(msg.Text, "no-public-buckets") {
			t.Errorf("CDK_TOOLKIT_E9600 = %+v, want the validate action's error with the report's text", msg)
		}
		if n := len(rec.WithCode(iohost.ToolkitI9600.ID)); n != 0 {
			t.Errorf("%d CDK_TOOLKIT_I9600 messages, want none", n)
		}
	})
	t.Run("fails on violations for stacks nested under a grouping construct", func(t *testing.T) {
		res, err := offline(t, "stack-with-nested-validation-report", ValidateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, r := range res.PluginReports {
			for _, v := range r.Violations {
				for _, c := range v.ViolatingConstructs {
					found = found || (v.RuleName == "no-public-buckets" && c.ConstructPath == "myGroup/MyStack/MyBucket/Resource")
				}
			}
		}
		if res.Conclusion != cloudassembly.ConclusionFailure || !found {
			t.Errorf("result = %+v, want a failure of no-public-buckets in myGroup/MyStack/MyBucket/Resource", res)
		}
	})
	t.Run("handles report with missing title field", func(t *testing.T) {
		res, err := offline(t, "stack-with-no-title-validation", ValidateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if res.Conclusion != cloudassembly.ConclusionFailure || res.Title != "" || len(res.PluginReports) != 1 || res.PluginReports[0].Violations[0].RuleName != "no-public-buckets" {
			t.Errorf("result = %+v, want one failing report and no title", res)
		}
	})
}

func TestValidateOnlineUpstream(t *testing.T) {
	t.Run("reports CloudFormation validation errors as a plugin report", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.OverrideNextEarlyValidationErrors(badResource)
		res, err := e.validate(t, fixture("stack-with-bucket"), ValidateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if res.Conclusion != cloudassembly.ConclusionFailure || len(res.PluginReports) != 1 {
			t.Fatalf("result = %+v, want a failure with one report", res)
		}
		r := res.PluginReports[0]
		if r.PluginName != "CloudFormation" || r.Conclusion != cloudassembly.ConclusionFailure || len(r.Violations) != 1 {
			t.Fatalf("report = %+v, want CloudFormation's failure with one violation", r)
		}
		// Upstream's mock gives the code InvalidResourceType; CloudFormation's events give the validation's name and type, which the diagnoser joins.
		v := r.Violations[0]
		if v.RuleName != "RESOURCE_TYPE_VALIDATION_VALIDATION_ERROR" || v.Description != "Resource type AWS::Fake::DoesNotExist does not exist" || v.ViolatingConstructs[0].CloudFormationResource.LogicalID != "BadResource" {
			t.Errorf("violation = %+v, want BadResource's", v)
		}
		e.wantGone(t, "Stack1")
	})
	t.Run("passes when CloudFormation finds no problems", func(t *testing.T) {
		e := newDeployEnv(t)
		res, err := e.validate(t, fixture("stack-with-bucket"), ValidateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if res.Conclusion != cloudassembly.ConclusionSuccess || res.PluginReports == nil || len(res.PluginReports) != 0 {
			t.Errorf("result = %+v, want success with no reports", res)
		}
		msg := oneMessage(t, e.rec, iohost.ToolkitI9600.ID)
		if data, ok := iohost.ToolkitI9600.Data(msg); !ok || msg.Text != "Validation did not find any problems." || msg.Action != iohost.ActionValidate || data.Conclusion != cloudassembly.ConclusionSuccess {
			t.Errorf("CDK_TOOLKIT_I9600 = %+v, want upstream's message with the result", msg)
		}
		e.wantGone(t, "Stack1")
	})
	t.Run("merges offline and online results", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.OverrideNextEarlyValidationErrors(awsfake.EarlyValidationError{LogicalID: "MyBucket", StatusReason: "Property validation failure", Path: "/Resources/MyBucket/Properties"})
		res, err := e.validate(t, withDeployRole, ValidateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, r := range res.PluginReports {
			names = append(names, r.PluginName)
		}
		if res.Conclusion != cloudassembly.ConclusionFailure || !slices.Equal(names, []string{"TestPlugin", "Construct Annotations", "CloudFormation"}) {
			t.Errorf("result = %s with reports %q, want a failure with the two offline reports, then CloudFormation's", res.Conclusion, names)
		}
		// The text has a block for each violating construct, separated by blank lines, the fatal one first.
		text := oneMessage(t, e.rec, iohost.ToolkitE9600.ID).Text
		fatal, blank, plugin := strings.Index(text, "FATAL Property validation failure (CloudFormation)"), strings.Index(text, "\n\n"), strings.Index(text, "ERROR S3 Buckets must not be publicly accessible (TestPlugin)")
		if fatal < 0 || blank < fatal || plugin < blank {
			t.Errorf("CDK_TOOLKIT_E9600 text = %q, want CloudFormation's block, then a blank line and TestPlugin's", text)
		}
	})
	t.Run("runs online validation by default when no options provided", func(t *testing.T) {
		e := newDeployEnv(t)
		if _, err := e.validate(t, fixture("stack-with-bucket"), ValidateOptions{}); err != nil {
			t.Fatal(err)
		}
		if n := len(e.f.CallsTo("CreateChangeSet")); n != 1 {
			t.Errorf("%d CreateChangeSet calls, want 1", n)
		}
	})
	t.Run("emits warning when online validation throws instead of reporting violation", func(t *testing.T) {
		e := newDeployEnv(t)
		e.f.OnError("CreateChangeSet", http.StatusBadRequest, `<ErrorResponse><Error><Type>Sender</Type><Code>AccessDenied</Code><Message>Access denied</Message></Error><RequestId>1</RequestId></ErrorResponse>`)
		res, err := e.validate(t, fixture("stack-with-bucket"), ValidateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if res.Conclusion != cloudassembly.ConclusionSuccess || len(res.PluginReports) != 0 {
			t.Errorf("result = %+v, want success with no reports", res)
		}
		msgs := e.rec.WithCode(iohost.ToolkitW9602.ID)
		if len(msgs) != 1 || msgs[0].Level != iohost.LevelWarn || !strings.HasPrefix(msgs[0].Text, "Online validation could not be completed for stack 'Stack1': ") || !strings.Contains(msgs[0].Text, "Access denied") || msgs[0].Data != nil {
			t.Errorf("CDK_TOOLKIT_W9602 messages = %+v, want one warning with the refusal and no payload", msgs)
		}
	})
}

func TestValidateOffline(t *testing.T) {
	t.Run("reaches no AWS", func(t *testing.T) {
		e := newDeployEnv(t)
		if _, err := e.validate(t, fixture("stack-with-bucket"), ValidateOptions{Offline: true}); err != nil {
			t.Fatal(err)
		}
		if calls := e.f.Calls(); len(calls) != 0 {
			t.Errorf("calls = %v, want none", calls)
		}
	})
	t.Run("a plugin that failed without violations is filtered to a success, with CDK_TOOLKIT_I9600", func(t *testing.T) {
		// Upstream's filter makes any report left without violations a success, so CDK_TOOLKIT_I9600 never carries a failure in practice.
		tk, rec := testToolkit(t)
		src := edited("stack-with-passing-validation", func(t *testing.T, dir string) {
			mustEditJSON(t, filepath.Join(dir, "validation-report.json"), func(m map[string]any) {
				r := m["pluginReports"].([]any)[0].(map[string]any)
				r["conclusion"] = "failure"
				r["metadata"] = map[string]any{"error": "the plugin crashed"}
			})
		})(t)
		res, err := tk.Validate(t.Context(), src, ValidateOptions{Offline: true})
		if err != nil {
			t.Fatal(err)
		}
		if res.Conclusion != cloudassembly.ConclusionSuccess {
			t.Errorf("conclusion = %s, want success", res.Conclusion)
		}
		oneMessage(t, rec, iohost.ToolkitI9600.ID)
	})
	t.Run("a host's error fails the action", func(t *testing.T) {
		e := newDeployEnv(t)
		e.refusing(t, func(m iohost.Message) bool { return m.Code == iohost.ToolkitE9600.ID })
		if _, err := e.validate(t, fixture("stack-with-validation-report"), ValidateOptions{Offline: true}); err == nil || !strings.Contains(err.Error(), "host refused") {
			t.Errorf("error = %v, want the host's", err)
		}
	})
	t.Run("an unknown stack fails the action", func(t *testing.T) {
		if _, err := offline(t, "stack-with-bucket", ValidateOptions{Stacks: cloudassembly.Selector{Strategy: cloudassembly.StrategyPatternMustMatch, Patterns: []string{"Nope"}}}); err == nil {
			t.Error("Validate succeeded, want an error")
		}
	})
}

func TestValidateOnline(t *testing.T) {
	t.Run("the request: the template published, its URL, the execution role and the stack's tags", func(t *testing.T) {
		e := newDeployEnv(t)
		src := edited("stack-with-bucket", func(t *testing.T, dir string) {
			mustEditJSON(t, filepath.Join(dir, "manifest.json"), func(m map[string]any) {
				props := m["artifacts"].(map[string]any)["Stack1"].(map[string]any)["properties"].(map[string]any)
				props["tags"] = map[string]any{"b": "2", "a": "1"}
			})
		})
		if _, err := e.validate(t, src, ValidateOptions{}); err != nil {
			t.Fatal(err)
		}
		calls := e.f.CallsTo("CreateChangeSet")
		if len(calls) != 1 {
			t.Fatalf("%d CreateChangeSet calls, want 1", len(calls))
		}
		awsfake.WantParams(t, calls[0], map[string]string{
			"StackName":           "Stack1",
			"ChangeSetType":       "CREATE",
			"RoleARN":             "arn:aws:iam::123456789012:role/cdk-hnb659fds-cfn-exec-role-123456789012-us-east-1",
			"IncludeNestedStacks": "true",
			"Tags.member.1.Key":   "a",
			"Tags.member.1.Value": "1",
			"Tags.member.2.Key":   "b",
		})
		if u := calls[0].Params.Get("TemplateURL"); !strings.Contains(u, "cdk-hnb659fds-assets-123456789012-us-east-1") || !strings.Contains(u, "0b94555154840be84b75bd70846794c140a97ec39d47373114e0dab537e1cb82.json") {
			t.Errorf("TemplateURL = %q, want the published template's", u)
		}
		// The BootstrapVersion parameter has a default, so it isn't sent.
		if _, ok := calls[0].Params["Parameters.member.1.ParameterKey"]; ok {
			t.Errorf("parameters sent: %v", calls[0].Params)
		}
		// D5: published before the change set, through the deploy role, with no spans.
		put := e.opIndex("PutObject", func(c awsfake.Call) bool {
			return strings.HasSuffix(c.Params.Get("Key"), "0b94555154840be84b75bd70846794c140a97ec39d47373114e0dab537e1cb82.json")
		})
		create := e.opIndex("CreateChangeSet", anyCall)
		if put < 0 || put > create {
			t.Errorf("PutObject at %d, CreateChangeSet at %d, want the template published first", put, create)
		}
		if b, p := spans(e); b != 0 || p != 0 {
			t.Errorf("%d build and %d publish spans, want none", b, p)
		}
		if n := len(e.f.CallsTo("GetParameter")); n == 0 {
			t.Error("want the asset manifest's bootstrap version checked")
		}
		// Built, then published, as upstream's buildSingleAsset and publishSingleAsset are.
		var starts []string
		for _, m := range e.rec.WithCode(iohost.AssetsI5270.ID) {
			starts = append(starts, m.Text)
		}
		if len(starts) != 2 || !strings.HasPrefix(starts[0], "Stack1: start: Building ") || !strings.HasPrefix(starts[1], "Stack1: start: Publishing ") {
			t.Errorf("asset start messages %q, want a build's, then a publish's", starts)
		}
	})
	t.Run("a template too large to pass directly is uploaded before its change set", func(t *testing.T) {
		e := newDeployEnv(t)
		toolkitStack(e, "23")
		if _, err := e.validate(t, large, ValidateOptions{}); err != nil {
			t.Fatal(err)
		}
		wantLargeTemplateUploaded(t, e, "CreateChangeSet")
	})
	t.Run("only templates are published: not a stack's Lambda code", func(t *testing.T) {
		e := newDeployEnv(t)
		if _, err := e.validate(t, fixture("stack-with-asset"), ValidateOptions{}); err != nil {
			t.Fatal(err)
		}
		if got, want := e.uploaded(), []string{stack1Template + ".json"}; !slices.Equal(got, want) {
			t.Errorf("uploaded %q, want only the template, %q", got, want)
		}
		if w := e.warnings(); len(w) != 0 {
			t.Errorf("warnings = %q, want none", w)
		}
	})
	t.Run("only templates are published: not a container image", func(t *testing.T) {
		e := newDeployEnv(t)
		if _, err := e.validate(t, fixture("stack-with-file-and-image-assets"), ValidateOptions{}); err != nil {
			t.Fatal(err)
		}
		if w := e.warnings(); len(w) != 0 || len(e.f.CallsTo("CreateChangeSet")) != 1 {
			t.Errorf("warnings = %q, want none, and the change set created", w)
		}
	})
	t.Run("a nested stack's template is published too, before the change set", func(t *testing.T) {
		e := newDeployEnv(t)
		if _, err := e.validate(t, fixture("nested-stack"), ValidateOptions{}); err != nil {
			t.Fatal(err)
		}
		want := []string{"84881fa3c56e505d58f036e6da9f57de51fa9de913ca7e21af7b485fad281b95.json", "a9cd13a791f4aef397eef949b7375a06233528c6dc5559e0955ea3d260de5d6e.json"}
		if got := e.uploaded(); !slices.Equal(got, want) {
			t.Errorf("uploaded %q, want both templates, %q", got, want)
		}
		last := -1
		for i, c := range e.f.Calls() {
			if c.Op == "PutObject" {
				last = i
			}
		}
		if create := e.opIndex("CreateChangeSet", anyCall); last < 0 || last > create {
			t.Errorf("last PutObject at %d, CreateChangeSet at %d, want both templates published first", last, create)
		}
	})
	t.Run("an existing stack is left as it was", func(t *testing.T) {
		e := newDeployEnv(t)
		e.given("Stack1")
		before, _ := e.m.Stack("Stack1")
		e.m.OverrideNextEarlyValidationErrors(badResource)
		res, err := e.validate(t, fixture("stack-with-bucket"), ValidateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if w := e.warnings(); len(w) != 0 || len(res.PluginReports) != 1 {
			t.Errorf("warnings = %q, reports %+v, want CloudFormation's report", w, res.PluginReports)
		}
		if calls := e.f.CallsTo("CreateChangeSet"); len(calls) != 1 || calls[0].Params.Get("ChangeSetType") != "UPDATE" {
			t.Errorf("CreateChangeSet calls = %v, want one UPDATE", calls)
		}
		after, ok := e.m.Stack("Stack1")
		if !ok || after.Status != before.Status || after.ID != before.ID || len(after.ChangeSets) != 0 {
			t.Errorf("stack = %s %s with %d change sets, want it as it was, %s %s, with none", after.ID, after.Status, len(after.ChangeSets), before.ID, before.Status)
		}
		if n := len(e.f.CallsTo("DeleteStack")); n != 0 {
			t.Errorf("%d DeleteStack calls, want none", n)
		}
	})
	t.Run("a bootstrap stack too old for the asset manifest gets CDK_TOOLKIT_W9602 before anything is published", func(t *testing.T) {
		e := newDeployEnv(t)
		e.f.On("GetParameter", `{"Parameter":{"Name":"/cdk-bootstrap/hnb659fds/version","Value":"5"}}`)
		res, err := e.validate(t, fixture("stack-with-bucket"), ValidateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if w := e.warnings(); len(w) != 1 || !strings.Contains(w[0], "bootstrap") || res.Conclusion != cloudassembly.ConclusionSuccess {
			t.Errorf("warnings = %q, conclusion %s, want one about the bootstrap version, and success", w, res.Conclusion)
		}
		for _, op := range []string{"PutObject", "CreateChangeSet"} {
			if n := len(e.f.CallsTo(op)); n != 0 {
				t.Errorf("%d %s calls, want none", n, op)
			}
		}
	})
	t.Run("stacks are validated one at a time, in selection order, and a failure moves on to the next", func(t *testing.T) {
		e := newDeployEnv(t)
		dir := writeAssembly(t, handStack{id: "A", resources: handles("H")}, handStack{id: "B", resources: handles("H")})
		refused := false
		e.f.Handle("CreateChangeSet", func(c awsfake.Call) awsfake.Response {
			if !refused {
				refused = true
				return awsfake.Response{Status: http.StatusBadRequest, Body: `<ErrorResponse><Error><Type>Sender</Type><Code>AccessDenied</Code><Message>not allowed</Message></Error><RequestId>1</RequestId></ErrorResponse>`}
			}
			return e.m.Serve(c)
		})
		e.m.OverrideNextEarlyValidationErrors(badResource)
		res, err := e.validate(t, inDir(dir), ValidateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var stacks []string
		for _, c := range e.f.CallsTo("CreateChangeSet") {
			stacks = append(stacks, c.Params.Get("StackName"))
		}
		if !slices.Equal(stacks, []string{"A", "B"}) {
			t.Errorf("CreateChangeSet for %q, want A then B", stacks)
		}
		if w := e.warnings(); len(w) != 1 || !strings.Contains(w[0], "stack 'A'") {
			t.Errorf("warnings = %q, want A's", w)
		}
		if len(res.PluginReports) != 1 || res.PluginReports[0].Violations[0].ViolatingConstructs[0].ConstructPath != "B/BadResource" {
			t.Errorf("reports = %+v, want B's violation", res.PluginReports)
		}
		e.wantGone(t, "A")
		e.wantGone(t, "B")
	})
	t.Run("a host's error sending CDK_TOOLKIT_W9602 fails the action", func(t *testing.T) {
		e := newDeployEnv(t)
		e.refusing(t, func(m iohost.Message) bool { return m.Code == iohost.ToolkitW9602.ID })
		e.f.OnError("CreateChangeSet", http.StatusBadRequest, `<ErrorResponse><Error><Type>Sender</Type><Code>AccessDenied</Code><Message>not allowed</Message></Error><RequestId>1</RequestId></ErrorResponse>`)
		if _, err := e.validate(t, fixture("stack-with-bucket"), ValidateOptions{}); err == nil || !strings.Contains(err.Error(), "host refused "+iohost.ToolkitW9602.ID) {
			t.Errorf("error = %v, want the host's", err)
		}
	})
	t.Run("a construct the metadata names gives the violation its path", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.OverrideNextEarlyValidationErrors(awsfake.EarlyValidationError{LogicalID: "MyBucketF68F3FF0", ResourceType: "AWS::S3::Bucket", StatusReason: "Bucket name taken", Path: "/Resources/MyBucketF68F3FF0/Properties/BucketName"})
		res, err := e.validate(t, fixture("stack-with-bucket"), ValidateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		c := res.PluginReports[0].Violations[0].ViolatingConstructs[0]
		if c.ConstructPath != "Stack1/MyBucket/Resource" || c.CloudFormationResource.TemplatePath != "Stack1.template.json" {
			t.Errorf("construct = %+v, want Stack1/MyBucket/Resource in Stack1.template.json", c)
		}
		msg := oneMessage(t, e.rec, iohost.ToolkitE9600.ID)
		if !strings.Contains(msg.Text, "FATAL Bucket name taken (CloudFormation)") || !strings.Contains(msg.Text, "Stack1/MyBucket/Resource (MyBucketF68F3FF0)") {
			t.Errorf("CDK_TOOLKIT_E9600 text = %q, want the violation", msg.Text)
		}
	})
}

// TestValidateParameters pins M.10-D4's fix: the change set gets the parameters a deployment would send, every deployed value kept, where upstream's gets the template's defaults alone, so that an existing stack is validated with its defaults, and one with a parameter without a default fails with MissingParameters, as a new stack still does.
func TestValidateParameters(t *testing.T) {
	template := func(t *testing.T, body string) *cfntemplate.Object {
		t.Helper()
		o, err := cfntemplate.ParseJSON([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		return o.(*cfntemplate.Object)
	}
	s := &cloudassembly.Stack{StackName: "Stack1"}
	newStack := cfnstack.DoesNotExist(nil, "Stack1")
	t.Run("a new stack's defaults are not sent", func(t *testing.T) {
		params, err := validationParameters(s, template(t, `{"Parameters": {"P": {"Type": "String", "Default": "d"}}}`), newStack)
		if err != nil || len(params) != 0 {
			t.Errorf("validationParameters() = %v, %v, want none", params, err)
		}
	})
	t.Run("a new stack's parameter without a default is missing, as upstream's is", func(t *testing.T) {
		_, err := validationParameters(s, template(t, `{"Parameters": {"P": {"Type": "String", "Default": "d"}, "Required": {"Type": "String"}}}`), newStack)
		var ce *cdkerr.Error
		if !errors.As(err, &ce) || ce.Code != "MissingParameters" || !strings.Contains(ce.Msg, "Required") {
			t.Errorf("error = %v, want MissingParameters naming Required", err)
		}
	})
	required := edited("stack-with-bucket", func(t *testing.T, dir string) {
		mustEditJSON(t, filepath.Join(dir, "Stack1.template.json"), func(m map[string]any) {
			m["Parameters"].(map[string]any)["Required"] = map[string]any{"Type": "String"}
		})
	})
	t.Run("a stack with a parameter without a default gets CDK_TOOLKIT_W9602 after its template is published", func(t *testing.T) {
		e := newDeployEnv(t)
		res, err := e.validate(t, required, ValidateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if w := e.warnings(); len(w) != 1 || w[0] != "Online validation could not be completed for stack 'Stack1': The following CloudFormation Parameters are missing a value: Required" || res.Conclusion != cloudassembly.ConclusionSuccess {
			t.Errorf("warnings = %q, conclusion %s, want MissingParameters, and success", w, res.Conclusion)
		}
		if n := len(e.f.CallsTo("PutObject")); n != 1 {
			t.Errorf("%d PutObject calls, want the template published", n)
		}
		if n := len(e.f.CallsTo("CreateChangeSet")); n != 0 {
			t.Errorf("%d CreateChangeSet calls, want none", n)
		}
	})
	t.Run("an existing stack is validated with its deployed value, where upstream's gets MissingParameters", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: `{"Parameters": {"Required": {"Type": "String"}}, "Resources": {"R": {"Type": "Test::Resource::Type"}}}`, Parameters: []types.Parameter{{ParameterKey: aws.String("Required"), ParameterValue: aws.String("deployed")}}})
		res, err := e.validate(t, required, ValidateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if w := e.warnings(); len(w) != 0 || res.Conclusion != cloudassembly.ConclusionSuccess {
			t.Errorf("warnings = %q, conclusion %s, want none, and success", w, res.Conclusion)
		}
		c := e.f.CallsTo("CreateChangeSet")
		if len(c) != 1 {
			t.Fatalf("%d CreateChangeSet calls, want 1", len(c))
		}
		awsfake.WantParams(t, c[0], map[string]string{"Parameters.member.1.ParameterKey": "Required", "Parameters.member.1.UsePreviousValue": "true"})
		if st, ok := e.m.Stack("Stack1"); !ok || len(st.ChangeSets) != 0 {
			t.Errorf("stack Stack1 = %+v, want it kept, with no change set", st)
		}
	})
}

func TestValidateCancellation(t *testing.T) {
	// M.10-D6: cancellation stops the action, after the change set in progress is deleted.
	t.Run("a cancelled wait for the change set", func(t *testing.T) {
		e := newDeployEnv(t)
		dir := writeAssembly(t, handStack{id: "A", resources: handles("H")}, handStack{id: "B", resources: handles("H")})
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			res, err := e.tk.Validate(ctx, inDir(dir)(t), ValidateOptions{})
			if !errors.Is(err, context.DeadlineExceeded) || res != nil {
				t.Errorf("Validate() = %+v, %v, want no result and the context's error", res, err)
			}
			wantNoCallsAfterValidate(t, e.f)
		})
		e.wantGone(t, "A")
		if n := len(e.f.CallsTo("CreateChangeSet")); n != 1 {
			t.Errorf("%d CreateChangeSet calls, want B's never started", n)
		}
		if w := e.warnings(); len(w) != 0 {
			t.Errorf("warnings = %q, want none", w)
		}
	})
	t.Run("a diagnosis cut short", func(t *testing.T) {
		e := newDeployEnv(t)
		dir := writeAssembly(t, handStack{id: "A", resources: handles("H")})
		e.m.OverrideNextEarlyValidationErrors(badResource)
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			e.f.Handle("DescribeEvents", func(c awsfake.Call) awsfake.Response {
				cancel()
				return e.m.Serve(c)
			})
			res, err := e.tk.Validate(ctx, inDir(dir)(t), ValidateOptions{})
			if !errors.Is(err, context.Canceled) || res != nil {
				t.Errorf("Validate() = %+v, %v, want no result and the context's error", res, err)
			}
		})
		e.wantGone(t, "A")
	})
}

// wantNoCallsAfterValidate fails the test if any call reaches the fake after Validate returned, in a synctest bubble.
func wantNoCallsAfterValidate(t *testing.T, f *awsfake.Server) {
	t.Helper()
	n := len(f.Calls())
	time.Sleep(time.Hour)
	if got := len(f.Calls()); got != n {
		t.Errorf("%d calls after Validate returned", got-n)
	}
}

// TestValidateHostErrors pins M.10-D7's fix: a host's error during a stack's validation fails the action with the host's error, where upstream's catch sends it to the same host as CDK_TOOLKIT_W9602 and goes on, concluding in success.
func TestValidateHostErrors(t *testing.T) {
	e := newDeployEnv(t)
	e.refusing(t, func(m iohost.Message) bool { return strings.Contains(m.Text, "Waiting for changeset") })
	res, err := e.validate(t, fixture("stack-with-bucket"), ValidateOptions{})
	if _, marked := errors.AsType[hostFailure](err); err == nil || !strings.HasPrefix(err.Error(), "host refused") || marked || res != nil {
		t.Errorf("Validate() = %+v, %v; want no result and the host's error itself", res, err)
	}
	if w := e.warnings(); len(w) != 0 {
		t.Errorf("warnings = %q, want none", w)
	}
	e.wantGone(t, "Stack1")
}

// A request's error is marked as a message's is, though online validation asks nothing yet.
func TestMarkingHost(t *testing.T) {
	refused := errors.New("refused")
	h := markingHost{refusingRequests{refused}}
	if _, err := h.Request(t.Context(), iohost.Request{}); !errors.Is(err, refused) {
		t.Errorf("Request() = %v, want the host's error", err)
	} else if hf, ok := errors.AsType[hostFailure](err); !ok || hf.err != refused {
		t.Errorf("Request() = %#v, want it marked", err)
	}
}

// refusingRequests is a Host that takes every message and refuses every request with err.
type refusingRequests struct{ err error }

func (refusingRequests) Notify(context.Context, iohost.Message) error { return nil }
func (h refusingRequests) Request(context.Context, iohost.Request) (any, error) {
	return nil, h.err
}

// TestValidateTemplatePath pins M.10-D8's fix: a violation's template path is the stack's template file, where upstream's is "<stack name>.template.json", here Stage-StackInStage.template.json, which names no file.
func TestValidateTemplatePath(t *testing.T) {
	t.Run("a stack in a stage", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.OverrideNextEarlyValidationErrors(badResource)
		res, err := e.validate(t, fixture("stack-with-stage"), ValidateOptions{Stacks: patterns("Stage/StackInStage")})
		if err != nil {
			t.Fatal(err)
		}
		r := res.PluginReports[len(res.PluginReports)-1]
		c := r.Violations[0].ViolatingConstructs[0]
		if r.PluginName != "CloudFormation" || c.CloudFormationResource.TemplatePath != "StageStackInStage42D6D8D8.template.json" || c.ConstructPath != "Stage/StackInStage/BadResource" {
			t.Errorf("report %s, construct %+v, want StageStackInStage42D6D8D8.template.json", r.PluginName, c)
		}
	})
}

func TestOnlineViolations(t *testing.T) {
	a, err := cloudassembly.Load(writeAssembly(t, handStack{id: "S", name: "S-name", resources: handles("H")}), cloudassembly.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s := a.Stacks()[0]
	problem := func(p cdkerr.ResourceProblem) diagnose.Diagnosis {
		return diagnose.Diagnosis{Kind: diagnose.Problem, Problem: &cdkerr.Diagnosis{Problems: []cdkerr.ResourceProblem{p}}}
	}
	for _, tc := range []struct {
		name    string
		problem cdkerr.ResourceProblem
		want    cloudassembly.PolicyViolation
	}{
		{
			"a resource with no trace",
			cdkerr.ResourceProblem{LogicalID: "R", Message: "bad (at /Resources/R/Properties/X)", ErrorCode: "CODE"},
			cloudassembly.PolicyViolation{RuleName: "CODE", Description: "bad", Severity: "fatal", ViolatingConstructs: []cloudassembly.ViolatingConstruct{{ConstructPath: "S/R", CloudFormationResource: &cloudassembly.CloudFormationResource{TemplatePath: "S.template.json", LogicalID: "R"}}}},
		},
		{
			"the stack's own problem, without a code",
			cdkerr.ResourceProblem{Message: "the stack is bad"},
			cloudassembly.PolicyViolation{RuleName: "CloudFormationValidation", Description: "the stack is bad", Severity: "fatal", ViolatingConstructs: []cloudassembly.ViolatingConstruct{{ConstructPath: "S"}}},
		},
		{
			"a location outside the resources is kept",
			cdkerr.ResourceProblem{Message: "bad  (at /Parameters/P)", ErrorCode: "C"},
			cloudassembly.PolicyViolation{RuleName: "C", Description: "bad  (at /Parameters/P)", Severity: "fatal", ViolatingConstructs: []cloudassembly.ViolatingConstruct{{ConstructPath: "S"}}},
		},
		{
			"a traced resource, with its stack trace joined",
			cdkerr.ResourceProblem{LogicalID: "R", Message: "bad\t(at  /Resources/R) ", ErrorCode: "C", SourceTrace: &cdkerr.SourceTrace{ConstructPath: "S/Thing/Resource", CreationStackTrace: []string{"at a", "at b"}}},
			cloudassembly.PolicyViolation{RuleName: "C", Description: "bad", Severity: "fatal", ViolatingConstructs: []cloudassembly.ViolatingConstruct{{ConstructPath: "S/Thing/Resource", CloudFormationResource: &cloudassembly.CloudFormationResource{TemplatePath: "S.template.json", LogicalID: "R"}, StackTraces: []string{"at a\nat b"}}}},
		},
		{
			"a trace without a stack trace",
			cdkerr.ResourceProblem{LogicalID: "R", Message: "bad", ErrorCode: "C", SourceTrace: &cdkerr.SourceTrace{ConstructPath: "S/Thing/Resource"}},
			cloudassembly.PolicyViolation{RuleName: "C", Description: "bad", Severity: "fatal", ViolatingConstructs: []cloudassembly.ViolatingConstruct{{ConstructPath: "S/Thing/Resource", CloudFormationResource: &cloudassembly.CloudFormationResource{TemplatePath: "S.template.json", LogicalID: "R"}}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := onlineViolations(s, problem(tc.problem))
			if len(got) != 1 || !violationEqual(got[0], tc.want) {
				t.Errorf("onlineViolations() = %+v, want %+v", got, tc.want)
			}
		})
	}
	t.Run("no problem", func(t *testing.T) {
		for _, d := range []diagnose.Diagnosis{{Kind: diagnose.NoProblem}, {Kind: diagnose.ErrorDiagnosing, Message: "x"}} {
			if got := onlineViolations(s, d); got != nil {
				t.Errorf("onlineViolations(%+v) = %+v, want none", d, got)
			}
		}
	})
	t.Run("M.10-D8: the template path is the stack's template file, not upstream's S-name.template.json", func(t *testing.T) {
		if got := violationTemplatePath(s); got != "S.template.json" {
			t.Errorf("violationTemplatePath() = %q, want S.template.json", got)
		}
	})
}

// violationEqual compares two violations, field by field.
func violationEqual(a, b cloudassembly.PolicyViolation) bool {
	if a.RuleName != b.RuleName || a.Description != b.Description || a.Severity != b.Severity || len(a.ViolatingConstructs) != len(b.ViolatingConstructs) {
		return false
	}
	for i, c := range a.ViolatingConstructs {
		d := b.ViolatingConstructs[i]
		if c.ConstructPath != d.ConstructPath || !slices.Equal(c.StackTraces, d.StackTraces) || (c.CloudFormationResource == nil) != (d.CloudFormationResource == nil) {
			return false
		}
		if c.CloudFormationResource != nil && (c.CloudFormationResource.TemplatePath != d.CloudFormationResource.TemplatePath || c.CloudFormationResource.LogicalID != d.CloudFormationResource.LogicalID) {
			return false
		}
	}
	return true
}

// givenToolkitStack sets up the environment's bootstrap stack, at version, with a staging bucket.
func (e *deployEnv) givenToolkitStack(version string) {
	e.m.CreateStackSync(awsfake.StackSetup{Name: "CDKToolkit", Outputs: []types.Output{
		{OutputKey: aws.String("BucketName"), OutputValue: aws.String("cdk-hnb659fds-assets-123456789012-us-east-1")},
		{OutputKey: aws.String("BucketDomainName"), OutputValue: aws.String("staging.example")},
		{OutputKey: aws.String("BootstrapVersion"), OutputValue: aws.String(version)},
	}})
}

// The ways a stack's preparation can fail, each a CDK_TOOLKIT_W9602 naming the stack and the cause, and the publishing rules upstream's uploadStackTemplateAssets inherits from publishSingleAsset.
func TestValidateOnlineFailures(t *testing.T) {
	denied := `<ErrorResponse><Error><Type>Sender</Type><Code>AccessDenied</Code><Message>not allowed</Message></Error><RequestId>1</RequestId></ErrorResponse>`
	t.Run("the warning names the stack by its hierarchical ID", func(t *testing.T) {
		e := newDeployEnv(t)
		e.f.OnError("CreateChangeSet", http.StatusBadRequest, denied)
		if _, err := e.validate(t, fixture("stack-with-stage"), ValidateOptions{Stacks: patterns("Stage/StackInStage")}); err != nil {
			t.Fatal(err)
		}
		if w := e.warnings(); len(w) != 1 || !strings.HasPrefix(w[0], "Online validation could not be completed for stack 'Stage/StackInStage': ") {
			t.Errorf("warnings = %q, want one naming Stage/StackInStage", w)
		}
	})
	t.Run("credentials for another account", func(t *testing.T) {
		// The stack has no deploy role, and the model's credentials are for another account.
		e := newDeployEnv(t)
		if _, err := e.validate(t, fixture("stack-with-validation-report"), ValidateOptions{}); err != nil {
			t.Fatal(err)
		}
		if w := e.warnings(); len(w) != 1 || !strings.Contains(w[0], "123456789012") {
			t.Errorf("warnings = %q, want one about the stack's account", w)
		}
		for _, op := range []string{"DescribeStacks", "CreateChangeSet"} {
			if n := len(e.f.CallsTo(op)); n != 0 {
				t.Errorf("%d %s calls, want none", n, op)
			}
		}
	})
	t.Run("a template too large to pass directly in an environment that isn't bootstrapped", func(t *testing.T) {
		e := newDeployEnv(t)
		dir := writeAssembly(t, handStack{id: "Large", resources: map[string]any{"Handle": map[string]any{"Type": "AWS::CloudFormation::WaitConditionHandle", "Metadata": map[string]any{"Padding": strings.Repeat("x", 60*1024)}}}})
		if _, err := e.validate(t, inDir(dir), ValidateOptions{}); err != nil {
			t.Fatal(err)
		}
		if w := e.warnings(); len(w) != 1 || !strings.Contains(w[0], "bootstrap") {
			t.Errorf("warnings = %q, want one saying to bootstrap", w)
		}
		if n := len(e.f.CallsTo("CreateChangeSet")); n != 0 {
			t.Errorf("%d CreateChangeSet calls, want none", n)
		}
	})
	t.Run("a failed publish", func(t *testing.T) {
		e := newDeployEnv(t)
		e.f.OnError("PutObject", http.StatusForbidden, awsfake.S3Error("AccessDenied", "denied"))
		if _, err := e.validate(t, fixture("stack-with-bucket"), ValidateOptions{}); err != nil {
			t.Fatal(err)
		}
		if w := e.warnings(); len(w) != 1 || !strings.Contains(w[0], "Failed to publish asset") {
			t.Errorf("warnings = %q, want the failed publish", w)
		}
		if n := len(e.f.CallsTo("CreateChangeSet")); n != 0 {
			t.Errorf("%d CreateChangeSet calls, want none", n)
		}
	})
	t.Run("a template published already isn't uploaded again", func(t *testing.T) {
		e := newDeployEnv(t)
		e.published()
		if _, err := e.validate(t, fixture("stack-with-bucket"), ValidateOptions{}); err != nil {
			t.Fatal(err)
		}
		if got := e.uploaded(); len(got) != 0 {
			t.Errorf("uploaded %q, want nothing", got)
		}
	})
	t.Run("the cross-account rule of the stack's environment", func(t *testing.T) {
		e := newDeployEnv(t)
		e.givenToolkitStack("20")
		if _, err := e.validate(t, fixture("stack-with-bucket"), ValidateOptions{}); err != nil {
			t.Fatal(err)
		}
		owners := 0
		for _, c := range e.f.CallsTo("GetBucketLocation") {
			if c.Header.Get("X-Amz-Expected-Bucket-Owner") != "" {
				owners++
			}
		}
		if owners == 0 {
			t.Error("want the bucket's owner checked, as an old bootstrap stack forbids another account's bucket")
		}
	})
	t.Run("every asset manifest's templates", func(t *testing.T) {
		e := newDeployEnv(t)
		src := edited("stack-with-bucket", func(t *testing.T, dir string) {
			extra := `{"version": "53.0.0", "files": {"extra": {"source": {"path": "Stack1.template.json", "packaging": "file"}, "destinations": {"d": {"bucketName": "cdk-hnb659fds-assets-123456789012-us-east-1", "objectKey": "extra.json", "region": "us-east-1", "assumeRoleArn": "arn:${AWS::Partition}:iam::123456789012:role/cdk-hnb659fds-file-publishing-role-123456789012-us-east-1"}}}}}`
			if err := os.WriteFile(filepath.Join(dir, "Extra.assets.json"), []byte(extra), 0o644); err != nil {
				t.Fatal(err)
			}
			mustEditJSON(t, filepath.Join(dir, "manifest.json"), func(m map[string]any) {
				artifacts := m["artifacts"].(map[string]any)
				artifacts["Extra.assets"] = map[string]any{"type": "cdk:asset-manifest", "properties": map[string]any{"file": "Extra.assets.json"}}
				s := artifacts["Stack1"].(map[string]any)
				s["dependencies"] = append(s["dependencies"].([]any), "Extra.assets")
			})
		})
		if _, err := e.validate(t, src, ValidateOptions{}); err != nil {
			t.Fatal(err)
		}
		if got, want := e.uploaded(), []string{"0b94555154840be84b75bd70846794c140a97ec39d47373114e0dab537e1cb82.json", "extra.json"}; !slices.Equal(got, want) {
			t.Errorf("uploaded %q, want %q", got, want)
		}
	})
	t.Run("the diagnoser knows the bootstrap stack's version", func(t *testing.T) {
		e := newDeployEnv(t)
		e.givenToolkitStack("25")
		e.f.OnError("DescribeEvents", http.StatusBadRequest, denied)
		e.f.On("ListHookResults", awsfake.QueryResponse("ListHookResults", &cloudformation.ListHookResultsOutput{}))
		e.m.OverrideNextEarlyValidationErrors(badResource)
		if _, err := e.validate(t, inDir(writeAssembly(t, handStack{id: "A", resources: handles("H")})), ValidateOptions{}); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, m := range e.rec.Messages() {
			found = found || (m.Level == iohost.LevelWarn && strings.Contains(m.Text, "current version: 25."))
		}
		if !found {
			t.Error("want the warning that DescribeEvents was denied to give the bootstrap stack's version")
		}
	})
	t.Run("the AWS access can't be built", func(t *testing.T) {
		dir := t.TempDir()
		for _, k := range []string{"AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE"} {
			t.Setenv(k, filepath.Join(dir, "none"))
		}
		tk, err := New(Options{Host: &toolkittest.Recorder{}, AWS: AWSOptions{Profile: "walle-no-such-profile"}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tk.Validate(t.Context(), fixtureSource(t, "stack-with-bucket", ""), ValidateOptions{}); err == nil {
			t.Error("Validate succeeded online, want the access's error")
		}
		if _, err := tk.Validate(t.Context(), fixtureSource(t, "stack-with-bucket", ""), ValidateOptions{Offline: true}); err != nil {
			t.Errorf("Validate offline failed: %v", err)
		}
	})
}

// TestErrorMessage pins W9602's message form, JavaScript's error.message: a toolkit error's message without its cause's, an AWS error's message without the SDK's wrapping, and otherwise the error's text.
func TestErrorMessage(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: "the message", Err: errors.New("the cause")}, "the message"},
		{&smithy.GenericAPIError{Code: "ValidationError", Message: "Template format error"}, "Template format error"},
		{errors.New("plain"), "plain"},
	} {
		if got := errorMessage(tc.err); got != tc.want {
			t.Errorf("errorMessage(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
