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

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The execute tests of upstream's api/orphan/orphan.test.ts, against L.1's model rather than a mocked deployStack, then tests of the action, which upstream has none of (M.5-D10).
// The template work's own tests are internal/orphan's.

// orphanDeployed is upstream's DEPLOYED_TEMPLATE.
const orphanDeployed = `{
  "Resources": {
    "MyTable": {"Type": "AWS::DynamoDB::Table", "Properties": {"TableName": "my-table", "BillingMode": "PAY_PER_REQUEST"}},
    "MyTableReplica": {"Type": "Custom::DynamoDBReplica", "Properties": {"TableName": {"Ref": "MyTable"}, "Region": "eu-north-1"}, "DependsOn": ["MyTable"]},
    "MyFunction": {"Type": "AWS::Lambda::Function", "Properties": {"Environment": {"Variables": {
      "TABLE_NAME": {"Ref": "MyTable"},
      "TABLE_ARN": {"Fn::GetAtt": ["MyTable", "Arn"]},
      "STREAM_ARN": {"Fn::GetAtt": ["MyTable", "StreamArn"]},
      "ENDPOINT": {"Fn::Sub": "https://${MyTable}.dynamodb.amazonaws.com/${MyTable.Arn}"},
      "CONNECTION": {"Fn::Sub": ["arn:${AWS::Partition}:dynamodb:${AWS::Region}:${AWS::AccountId}:table/${MyTable}/${MyTable.StreamArn}", {}]}
    }}}}
  },
  "Outputs": {
    "TableName": {"Value": {"Ref": "MyTable"}},
    "TableArn": {"Value": {"Fn::GetAtt": ["MyTable", "Arn"]}}
  }
}`

// orphanPhysicalIDs are the physical IDs of upstream's ListStackResources mock.
var orphanPhysicalIDs = map[string]string{"MyTable": "my-table", "MyTableReplica": "eu-north-1", "MyFunction": "my-function-xyz"}

// logicalIDMetadata returns an artifact's aws:cdk:logicalId metadata, from pairs of construct paths and logical IDs.
func logicalIDMetadata(pairs ...string) map[string]any {
	md := map[string]any{}
	for i := 0; i < len(pairs); i += 2 {
		md[pairs[i]] = []any{map[string]any{"type": "aws:cdk:logicalId", "data": pairs[i+1]}}
	}
	return md
}

// orphanAssembly writes the assembly of upstream's STACK, TestStack, whose template is the app's, which differs from the deployed one, and returns its directory.
func orphanAssembly(t *testing.T, props map[string]any) string {
	t.Helper()
	return writeAssembly(t, handStack{
		id:        "TestStack",
		resources: map[string]any{"MyTable": map[string]any{"Type": "AWS::DynamoDB::Table"}, "LocalOnly": map[string]any{"Type": "AWS::SNS::Topic"}},
		props:     props,
		metadata:  logicalIDMetadata("/TestStack/MyTable/Resource", "MyTable", "/TestStack/MyTable/Replicaeu-north-1/Default", "MyTableReplica", "/TestStack/MyFunction/Resource", "MyFunction", "/TestStack/LocalOnly/Resource", "LocalOnly"),
	})
}

// newOrphanEnv returns a deploy environment with TestStack deployed with template, and its resources the physical IDs of upstream's tests.
func newOrphanEnv(t *testing.T, template string) *deployEnv {
	t.Helper()
	e := newDeployEnv(t)
	e.m.CreateStackSync(awsfake.StackSetup{Name: "TestStack", TemplateBody: template, PhysicalIDs: orphanPhysicalIDs})
	return e
}

// orphan orphans the resources of the assembly in dir, in a synctest bubble.
func (e *deployEnv) orphan(t *testing.T, dir string, opts OrphanOptions) (*OrphanResult, error) {
	t.Helper()
	var res *OrphanResult
	var err error
	synctest.Test(t, func(t *testing.T) {
		res, err = e.tk.Orphan(t.Context(), inDir(dir)(t), opts)
	})
	return res, err
}

// orphanTable orphans MyTable, upstream's plan, from upstream's STACK.
func (e *deployEnv) orphanTable(t *testing.T) (*OrphanResult, error) {
	t.Helper()
	return e.orphan(t, orphanAssembly(t, nil), OrphanOptions{ConstructPaths: []string{"TestStack/MyTable"}})
}

// stepCall is a change set an orphan step created.
type stepCall struct {
	name     string
	template *cfntemplate.Object
	call     awsfake.Call
}

// steps returns the change sets created, in order, with the templates they were sent.
func (e *deployEnv) steps(t *testing.T) []stepCall {
	t.Helper()
	var out []stepCall
	for _, c := range e.f.CallsTo("CreateChangeSet") {
		v, err := cfntemplate.ParseYAML([]byte(c.Params.Get("TemplateBody")))
		if err != nil {
			t.Fatal(err)
		}
		tpl, _ := v.(*cfntemplate.Object)
		out = append(out, stepCall{name: c.Params.Get("ChangeSetName"), template: tpl, call: c})
	}
	return out
}

// step returns the change set of step n, failing the test when there is none.
func (e *deployEnv) step(t *testing.T, n int) stepCall {
	t.Helper()
	for _, s := range e.steps(t) {
		if strings.HasPrefix(s.name, "cdk-orphan-step"+string(rune('0'+n))+"-") {
			return s
		}
	}
	t.Fatalf("no change set of step %d among %v", n, e.steps(t))
	return stepCall{}
}

// hasStep reports whether a change set of step n was created.
func (e *deployEnv) hasStep(t *testing.T, n int) bool {
	t.Helper()
	return slices.ContainsFunc(e.steps(t), func(s stepCall) bool { return strings.HasPrefix(s.name, "cdk-orphan-step"+string(rune('0'+n))+"-") })
}

// valueAt returns the value at path in v, following object members.
func valueAt(v any, path ...string) any {
	for _, p := range path {
		o, _ := v.(*cfntemplate.Object)
		if o == nil {
			return nil
		}
		v, _ = o.Get(p)
	}
	return v
}

func templateJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := cfntemplate.FormatJSON(v, "")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// failStep makes step n fail: at its change set's creation, or at its execution, by adding a resource that fails.
func (e *deployEnv) failStep(n int, atExecution bool) {
	e.f.On("ListHookResults", awsfake.QueryResponse("ListHookResults", &cloudformation.ListHookResultsOutput{}))
	prefix := "cdk-orphan-step" + string(rune('0'+n)) + "-"
	if !atExecution {
		e.f.Handle("CreateChangeSet", func(c awsfake.Call) awsfake.Response {
			if strings.HasPrefix(c.Params.Get("ChangeSetName"), prefix) {
				e.m.OverrideNextChangeSetStatus("FAILED", "step failed", "UNAVAILABLE")
			}
			return e.m.Serve(c)
		})
		return
	}
	e.f.Handle("ExecuteChangeSet", func(c awsfake.Call) awsfake.Response {
		if arn := c.Params.Get("ChangeSetName"); strings.Contains(arn, ":changeSet/"+prefix) {
			e.m.EditChangeSet(stackNameOf(c.Params.Get("StackName")), arn, func(cs *awsfake.FakeChangeSet) {
				resources, _ := valueAt(cs.Template, "Resources").(*cfntemplate.Object)
				boom, props := &cfntemplate.Object{}, &cfntemplate.Object{}
				props.Set("Fail", true)
				boom.Set("Type", "Test::Resource::Type")
				boom.Set("Properties", props)
				resources.Set("Boom", boom)
			})
		}
		return e.m.Serve(c)
	})
}

// textMessages returns the text of the messages with no code at level.
func textMessages(rec *toolkittest.Recorder, level iohost.Level) []string {
	var out []string
	for _, m := range rec.Messages() {
		if m.Level == level && m.Code == "" {
			out = append(out, m.Text)
		}
	}
	return out
}

func TestOrphanExecuteUpstream(t *testing.T) {
	t.Run("step 1 injects temporary outputs for GetAtt resolution", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		if _, err := e.orphanTable(t); err != nil {
			t.Fatal(err)
		}
		step1 := e.step(t, 1).template
		if got := templateJSON(t, valueAt(step1, "Outputs", "CdkOrphanMyTableArn")); got != `{"Value":{"Fn::GetAtt":["MyTable","Arn"]}}` {
			t.Errorf("CdkOrphanMyTableArn = %s", got)
		}
		if got := templateJSON(t, valueAt(step1, "Outputs", "CdkOrphanMyTableStreamArn")); got != `{"Value":{"Fn::GetAtt":["MyTable","StreamArn"]}}` {
			t.Errorf("CdkOrphanMyTableStreamArn = %s", got)
		}
	})
	t.Run("step 2 sets RETAIN on matched resources", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		if _, err := e.orphanTable(t); err != nil {
			t.Fatal(err)
		}
		step2 := e.step(t, 2).template
		for _, id := range []string{"MyTable", "MyTableReplica"} {
			if valueAt(step2, "Resources", id, "DeletionPolicy") != "Retain" || valueAt(step2, "Resources", id, "UpdateReplacePolicy") != "Retain" {
				t.Errorf("%s = %s, want both policies Retain", id, templateJSON(t, valueAt(step2, "Resources", id)))
			}
		}
	})
	t.Run("step 2 replaces Ref with physical resource ID", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		if _, err := e.orphanTable(t); err != nil {
			t.Fatal(err)
		}
		step2 := e.step(t, 2).template
		if v := valueAt(step2, "Resources", "MyFunction", "Properties", "Environment", "Variables", "TABLE_NAME"); v != "my-table" {
			t.Errorf("TABLE_NAME = %v, want my-table", v)
		}
		if v := valueAt(step2, "Outputs", "TableName", "Value"); v != "my-table" {
			t.Errorf("TableName = %v, want my-table", v)
		}
	})
	t.Run("step 2 replaces GetAtt with resolved literals", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		if _, err := e.orphanTable(t); err != nil {
			t.Fatal(err)
		}
		vars := valueAt(e.step(t, 2).template, "Resources", "MyFunction", "Properties", "Environment", "Variables")
		// The model resolves an attribute to "<physical ID>.<attribute>".
		if valueAt(vars, "TABLE_ARN") != "my-table.Arn" || valueAt(vars, "STREAM_ARN") != "my-table.StreamArn" {
			t.Errorf("variables = %s, want the resolved attributes", templateJSON(t, vars))
		}
	})
	t.Run("step 2 replaces implicit Ref and GetAtt in Fn::Sub string form", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		if _, err := e.orphanTable(t); err != nil {
			t.Fatal(err)
		}
		if got := templateJSON(t, valueAt(e.step(t, 2).template, "Resources", "MyFunction", "Properties", "Environment", "Variables", "ENDPOINT")); got != `{"Fn::Sub":"https://my-table.dynamodb.amazonaws.com/my-table.Arn"}` {
			t.Errorf("ENDPOINT = %s", got)
		}
	})
	t.Run("step 2 replaces implicit Ref and GetAtt in Fn::Sub array form", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		if _, err := e.orphanTable(t); err != nil {
			t.Fatal(err)
		}
		connection := valueAt(e.step(t, 2).template, "Resources", "MyFunction", "Properties", "Environment", "Variables", "CONNECTION", "Fn::Sub")
		if l, _ := connection.([]any); len(l) == 0 || l[0] != "arn:${AWS::Partition}:dynamodb:${AWS::Region}:${AWS::AccountId}:table/my-table/my-table.StreamArn" {
			t.Errorf("CONNECTION = %s", templateJSON(t, connection))
		}
	})
	t.Run("step 1 discovers GetAtt refs inside Fn::Sub for resolution", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		if _, err := e.orphanTable(t); err != nil {
			t.Fatal(err)
		}
		outputs, _ := valueAt(e.step(t, 1).template, "Outputs").(*cfntemplate.Object)
		if !slices.Equal(outputs.Keys(), []string{"TableName", "TableArn", "CdkOrphanMyTableArn", "CdkOrphanMyTableStreamArn"}) {
			t.Errorf("outputs = %q", outputs.Keys())
		}
	})
	t.Run("step 1 discovers GetAtt refs that only appear in Fn::Sub (not in explicit Fn::GetAtt)", func(t *testing.T) {
		e := newOrphanEnv(t, `{"Resources":{"MyTable":{"Type":"AWS::DynamoDB::Table","Properties":{"TableName":"my-table"}},"MyFunction":{"Type":"AWS::Lambda::Function","Properties":{"Environment":{"Variables":{"ENDPOINT":{"Fn::Sub":"https://${MyTable.Arn}/stream"}}}}}}}`)
		if _, err := e.orphanTable(t); err != nil {
			t.Fatal(err)
		}
		if got := templateJSON(t, valueAt(e.step(t, 1).template, "Outputs")); got != `{"CdkOrphanMyTableArn":{"Value":{"Fn::GetAtt":["MyTable","Arn"]}}}` {
			t.Errorf("step 1's outputs = %s", got)
		}
		if got := valueAt(e.step(t, 2).template, "Resources", "MyFunction", "Properties", "Environment", "Variables", "ENDPOINT", "Fn::Sub"); got != "https://my-table.Arn/stream" {
			t.Errorf("ENDPOINT = %v, want the resolved Arn", got)
		}
	})
	t.Run("step 2 removes DependsOn references", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		if _, err := e.orphanTable(t); err != nil {
			t.Fatal(err)
		}
		if _, ok := valueAt(e.step(t, 2).template, "Resources", "MyTableReplica").(*cfntemplate.Object).Get("DependsOn"); ok {
			t.Error("MyTableReplica still has DependsOn")
		}
	})
	t.Run("step 3 removes orphaned resources", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		if _, err := e.orphanTable(t); err != nil {
			t.Fatal(err)
		}
		if got := valueAt(e.step(t, 3).template, "Resources").(*cfntemplate.Object).Keys(); !slices.Equal(got, []string{"MyFunction"}) {
			t.Errorf("step 3's resources = %q, want MyFunction alone", got)
		}
		st, _ := e.m.Stack("TestStack")
		if got := valueAt(st.Template, "Resources").(*cfntemplate.Object).Keys(); !slices.Equal(got, []string{"MyFunction"}) {
			t.Errorf("the stack's resources = %q, want MyFunction alone", got)
		}
	})
	t.Run("calls deployStack three times", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		if _, err := e.orphanTable(t); err != nil {
			t.Fatal(err)
		}
		if n := len(e.f.CallsTo("ExecuteChangeSet")); len(e.steps(t)) != 3 || n != 3 {
			t.Errorf("%d change sets created, %d executed, want 3 of each", len(e.steps(t)), n)
		}
	})
	t.Run("all steps share a unique change set name suffix", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		if _, err := e.orphanTable(t); err != nil {
			t.Fatal(err)
		}
		var suffixes []string
		for i, s := range e.steps(t) {
			prefix := "cdk-orphan-step" + string(rune('1'+i)) + "-"
			if !strings.HasPrefix(s.name, prefix) || len(s.name) == len(prefix) {
				t.Fatalf("change set %d is %s, want %s<operation ID>", i, s.name, prefix)
			}
			suffixes = append(suffixes, strings.TrimPrefix(s.name, prefix))
		}
		if suffixes[0] != suffixes[1] || suffixes[1] != suffixes[2] {
			t.Errorf("suffixes %q, want one", suffixes)
		}
		e2 := newOrphanEnv(t, orphanDeployed)
		if _, err := e2.orphanTable(t); err != nil {
			t.Fatal(err)
		}
		if again := e2.step(t, 1).name; strings.HasSuffix(again, suffixes[0]) {
			t.Errorf("a second operation's change set %s has the first's suffix", again)
		}
	})
	t.Run("throws if step 3 is a no-op", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		e.f.Handle("CreateChangeSet", func(c awsfake.Call) awsfake.Response {
			if strings.HasPrefix(c.Params.Get("ChangeSetName"), "cdk-orphan-step3-") {
				e.m.OverrideNextChangeSetChanges([]types.Change{})
			}
			return e.m.Serve(c)
		})
		_, err := e.orphanTable(t)
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Code != "OrphanNoOp" || ce.Kind != cdkerr.KindToolkit || !strings.Contains(ce.Msg, "unexpectedly a no-op") {
			t.Errorf("error = %v, want OrphanNoOp", err)
		}
	})
	t.Run("returns resource mapping for all identifiable orphaned resources", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		res, err := e.orphanTable(t)
		if err != nil {
			t.Fatal(err)
		}
		if got := res.ResourceMapping; len(got) != 1 || len(got["MyTable"]) != 1 || got["MyTable"]["TableName"] != "my-table" {
			t.Errorf("mapping = %v, want MyTable's TableName", got)
		}
	})
	t.Run("includes all orphaned resources that have import identifiers", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		e.f.On("GetTemplateSummary", awsfake.QueryResponse("GetTemplateSummary", &cloudformation.GetTemplateSummaryOutput{ResourceIdentifierSummaries: []types.ResourceIdentifierSummary{
			{ResourceType: aws.String("AWS::DynamoDB::Table"), ResourceIdentifiers: []string{"TableName"}},
			{ResourceType: aws.String("Custom::DynamoDBReplica"), ResourceIdentifiers: []string{"Region"}},
		}}))
		res, err := e.orphanTable(t)
		if err != nil {
			t.Fatal(err)
		}
		if got := res.ResourceMapping; len(got) != 2 || got["MyTable"]["TableName"] != "my-table" || got["MyTableReplica"]["Region"] != "eu-north-1" {
			t.Errorf("mapping = %v, want MyTable's TableName and MyTableReplica's Region", got)
		}
		if !e.hasMessage("", `2. cdk import --resource-mapping-inline '{"MyTableReplica":{"Region":"eu-north-1"},"MyTable":{"TableName":"my-table"}}'`) {
			t.Errorf("messages = %q, want the mapping in upstream's order", textMessages(e.rec, iohost.LevelInfo))
		}
	})
	t.Run("an identifier the deployed template doesn't give is the physical ID, for a type with one", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		e.f.On("GetTemplateSummary", awsfake.QueryResponse("GetTemplateSummary", &cloudformation.GetTemplateSummaryOutput{ResourceIdentifierSummaries: []types.ResourceIdentifierSummary{
			{ResourceType: aws.String("AWS::DynamoDB::Table"), ResourceIdentifiers: []string{"TableId"}},
		}}))
		res, err := e.orphanTable(t)
		if err != nil || res.ResourceMapping["MyTable"]["TableId"] != "my-table" {
			t.Errorf("Orphan() = %+v, %v; want MyTable's TableId, its physical ID", res, err)
		}
	})
	t.Run("warns but does not fail if resource identifier lookup throws", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		e.f.OnError("GetTemplateSummary", http.StatusBadRequest, `<ErrorResponse><Error><Type>Sender</Type><Code>ValidationError</Code><Message>GetTemplateSummary failed</Message></Error><RequestId>1</RequestId></ErrorResponse>`)
		res, err := e.orphanTable(t)
		if err != nil {
			t.Fatal(err)
		}
		if res.ResourceMapping == nil || len(res.ResourceMapping) != 0 {
			t.Errorf("mapping = %#v, want empty, not nil", res.ResourceMapping)
		}
		if w := textMessages(e.rec, iohost.LevelWarn); !slices.Equal(w, []string{"Could not retrieve resource identifiers for import: GetTemplateSummary failed"}) {
			t.Errorf("warnings = %q", w)
		}
		if !e.hasMessage("", "  2. cdk import") || e.hasMessage("", "--resource-mapping-inline") {
			t.Errorf("messages = %q, want cdk import without a mapping", textMessages(e.rec, iohost.LevelInfo))
		}
	})
}

func TestOrphan(t *testing.T) {
	t.Run("the plan, the confirmation, the steps' messages and the result", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		res, err := e.orphanTable(t)
		if err != nil {
			t.Fatal(err)
		}
		// In the order of the manifest's metadata, which writeAssembly sorts.
		want := []OrphanedResource{{"MyTableReplica", "Custom::DynamoDBReplica", "/TestStack/MyTable/Replicaeu-north-1/Default"}, {"MyTable", "AWS::DynamoDB::Table", "/TestStack/MyTable/Resource"}}
		if res.StackName != "TestStack" || !slices.Equal(res.Resources, want) {
			t.Errorf("result = %+v, want TestStack and %v", res, want)
		}
		info := textMessages(e.rec, iohost.LevelInfo)
		for _, text := range []string{
			"Stack: TestStack\nResources to orphan (2):\n  MyTableReplica (Custom::DynamoDBReplica) - /TestStack/MyTable/Replicaeu-north-1/Default\n  MyTable (AWS::DynamoDB::Table) - /TestStack/MyTable/Resource",
			"Step 1/3: Resolving attribute values...",
			"Step 2/3: Decoupling resources...",
			"Step 3/3: Removing resources from stack...",
			"✅ Resources orphaned from TestStack\n\nNext steps:\n  1. Update your CDK code to use the new resource type\n  2. cdk import --resource-mapping-inline '{\"MyTable\":{\"TableName\":\"my-table\"}}'",
		} {
			if !slices.Contains(info, text) {
				t.Errorf("no message %q among %q", text, info)
			}
		}
		debug := textMessages(e.rec, iohost.LevelDebug)
		for _, text := range []string{"Reading existing template for stack TestStack.", "Retrieving template summary for stack TestStack."} {
			if !slices.Contains(debug, text) {
				t.Errorf("no debug message %q", text)
			}
		}
		// Each step's skip check says the forced deployment goes ahead, as upstream's canSkipDeploy does.
		if n := len(slices.DeleteFunc(debug, func(m string) bool { return m != "TestStack: deploying..." })); n != 3 {
			t.Errorf("%d debug messages that a step deploys, want 3", n)
		}
		reqs := e.rec.Requests()
		if len(reqs) != 1 || reqs[0].Code != iohost.ToolkitI8810.ID || reqs[0].Text != "Do you wish to orphan these resources? This will perform 3 CloudFormation deployments." || reqs[0].Data != (iohost.ConfirmationRequest{Motivation: "User confirmation is needed before orphaning resources"}) || reqs[0].Default != true || reqs[0].Action != iohost.ActionOrphan {
			t.Errorf("requests = %+v, want CDK_TOOLKIT_I8810 alone, defaulting to yes, and no CDK_TOOLKIT_I5060", reqs)
		}
	})
	t.Run("the steps deploy the deployed template, not the app's", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		if _, err := e.orphanTable(t); err != nil {
			t.Fatal(err)
		}
		for _, s := range e.steps(t) {
			if valueAt(s.template, "Resources", "LocalOnly") != nil || valueAt(s.template, "Resources", "MyFunction") == nil {
				t.Errorf("%s's template = %s, want the deployed one's", s.name, templateJSON(t, s.template))
			}
		}
	})
	t.Run("nothing is removed until a deployment has set Retain, and each step waits for the one before", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		if _, err := e.orphanTable(t); err != nil {
			t.Fatal(err)
		}
		executed := func(n int) int {
			return e.opIndex("ExecuteChangeSet", func(c awsfake.Call) bool {
				return strings.Contains(c.Params.Get("ChangeSetName"), ":changeSet/cdk-orphan-step"+string(rune('0'+n))+"-")
			})
		}
		created := func(n int) int {
			return e.opIndex("CreateChangeSet", func(c awsfake.Call) bool {
				return strings.HasPrefix(c.Params.Get("ChangeSetName"), "cdk-orphan-step"+string(rune('0'+n))+"-")
			})
		}
		if !(created(1) < executed(1) && executed(1) < created(2) && created(2) < executed(2) && executed(2) < created(3) && created(3) < executed(3)) {
			t.Errorf("steps created and executed at %d %d, %d %d, %d %d, want in turn", created(1), executed(1), created(2), executed(2), created(3), executed(3))
		}
		// Step 2's deployment is waited for, its stack read, before step 3's change set is created.
		waited := false
		for _, c := range e.f.Calls()[executed(2):created(3)] {
			waited = waited || c.Op == "DescribeStacks"
		}
		if !waited {
			t.Error("step 3 was created without waiting for step 2's deployment")
		}
		for _, id := range []string{"MyTable", "MyTableReplica"} {
			if valueAt(e.step(t, 2).template, "Resources", id, "DeletionPolicy") != "Retain" || valueAt(e.step(t, 3).template, "Resources", id) != nil {
				t.Errorf("%s isn't retained by step 2 and removed by step 3", id)
			}
		}
	})
	t.Run("without attributes to resolve, step 1 deploys nothing, but its message is sent", func(t *testing.T) {
		e := newOrphanEnv(t, `{"Resources":{"MyTable":{"Type":"AWS::DynamoDB::Table"},"MyFunction":{"Type":"AWS::Lambda::Function","Properties":{"T":{"Ref":"MyTable"}}}}}`)
		if _, err := e.orphanTable(t); err != nil {
			t.Fatal(err)
		}
		if e.hasStep(t, 1) || !e.hasStep(t, 2) || !e.hasStep(t, 3) || !e.hasMessage("", "Step 1/3: Resolving attribute values...") {
			t.Errorf("change sets %v, want steps 2 and 3 alone, after step 1's message", e.steps(t))
		}
	})
	t.Run("declining the confirmation changes nothing", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		e.rec.Responses = map[string]any{iohost.ToolkitI8810.ID: false}
		_, err := e.orphanTable(t)
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Kind != cdkerr.KindAborted || ce.Code != "OrphanAborted" || ce.Msg != "Orphaning cancelled" {
			t.Errorf("error = %v, want OrphanAborted", err)
		}
		if len(e.f.CallsTo("CreateChangeSet")) != 0 || len(e.f.CallsTo("ListStackResources")) != 0 {
			t.Error("a declined orphan reached the stack's resources")
		}
	})
	t.Run("a resource without a physical ID fails before anything changes", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		e.f.On("ListStackResources", awsfake.QueryResponse("ListStackResources", &cloudformation.ListStackResourcesOutput{StackResourceSummaries: []types.StackResourceSummary{
			{LogicalResourceId: aws.String("MyTable"), PhysicalResourceId: aws.String("my-table"), ResourceType: aws.String("AWS::DynamoDB::Table"), ResourceStatus: types.ResourceStatusCreateComplete, LastUpdatedTimestamp: aws.Time(testTime)},
			{LogicalResourceId: aws.String("MyTableReplica"), ResourceType: aws.String("Custom::DynamoDBReplica"), ResourceStatus: types.ResourceStatusCreateComplete, LastUpdatedTimestamp: aws.Time(testTime)},
		}}))
		_, err := e.orphanTable(t)
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Code != "OrphanMissingPhysicalId" || ce.Msg != "Could not resolve physical resource ID for 'MyTableReplica'" {
			t.Errorf("error = %v, want OrphanMissingPhysicalId", err)
		}
		if len(e.steps(t)) != 0 {
			t.Error("a change set was created")
		}
	})
	t.Run("every page of the stack's resources is read", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.Reset(awsfake.CloudFormationOptions{PageSize: 1})
		e.m.CreateStackSync(awsfake.StackSetup{Name: "TestStack", TemplateBody: orphanDeployed, PhysicalIDs: orphanPhysicalIDs})
		if _, err := e.orphanTable(t); err != nil {
			t.Fatal(err)
		}
		if n := len(e.f.CallsTo("ListStackResources")); n != 3 {
			t.Errorf("%d ListStackResources calls, want a page for each of 3 resources", n)
		}
	})
	t.Run("the paths' errors come before anything is read", func(t *testing.T) {
		for _, tt := range []struct {
			paths []string
			code  string
		}{
			{nil, "MissingConstructPath"},
			{[]string{"Other/MyTable"}, "StackNotFound"},
			{[]string{"TestStack"}, "InvalidConstructPath"},
			{[]string{"TestStack/Nothing"}, "OrphanNoResources"},
		} {
			e := newOrphanEnv(t, orphanDeployed)
			_, err := e.orphan(t, orphanAssembly(t, nil), OrphanOptions{ConstructPaths: tt.paths})
			if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Code != tt.code || ce.Kind != cdkerr.KindToolkit {
				t.Errorf("paths %q: error = %v, want %s", tt.paths, err, tt.code)
			}
			if len(e.rec.Requests()) != 0 || len(e.f.CallsTo("ListStackResources")) != 0 {
				t.Errorf("paths %q: the plan was confirmed or the resources read", tt.paths)
			}
		}
	})
	t.Run("two stacks' paths are refused", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		dir := writeAssembly(t, handStack{id: "A", resources: handles("H")}, handStack{id: "B", resources: handles("H")})
		_, err := e.orphan(t, dir, OrphanOptions{ConstructPaths: []string{"A/H", "B/H"}})
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Code != "MultipleStacks" {
			t.Errorf("error = %v, want MultipleStacks", err)
		}
	})
	t.Run("a stack that isn't deployed has no resources to orphan", func(t *testing.T) {
		e := newDeployEnv(t)
		_, err := e.orphanTable(t)
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Code != "OrphanNoResources" {
			t.Errorf("error = %v, want OrphanNoResources", err)
		}
	})
	t.Run("a stack in a stage, by its hierarchical ID, deployed under its name", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "stage-stack", TemplateBody: `{"Resources":{"B":{"Type":"AWS::S3::Bucket"},"H":{"Type":"AWS::CloudFormation::WaitConditionHandle"}}}`})
		dir := writeAssembly(t, handStack{id: "StageStack", name: "stage-stack", resources: handles("H"), props: map[string]any{}, metadata: logicalIDMetadata("/Stage/Stack/Bucket/Resource", "B")})
		setDisplayName(t, dir, "StageStack", "Stage/Stack")
		res, err := e.orphan(t, dir, OrphanOptions{ConstructPaths: []string{"/Stage/Stack/Bucket"}})
		if err != nil || res.StackName != "stage-stack" || len(res.Resources) != 1 || res.Resources[0].LogicalID != "B" {
			t.Errorf("Orphan() = %+v, %v; want B orphaned from stage-stack", res, err)
		}
	})
	t.Run("the role given is CloudFormation's execution role for every step, its placeholders replaced", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		if _, err := e.orphan(t, orphanAssembly(t, map[string]any{"cloudFormationExecutionRoleArn": "arn:aws:iam::11111:role/stack-exec"}), OrphanOptions{ConstructPaths: []string{"TestStack/MyTable"}, RoleARN: "arn:aws:iam::${AWS::AccountId}:role/exec"}); err != nil {
			t.Fatal(err)
		}
		for _, s := range e.steps(t) {
			awsfake.WantParams(t, s.call, map[string]string{"RoleARN": "arn:aws:iam::11111:role/exec"})
		}
	})
	t.Run("without a role, the stack's execution role", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		if _, err := e.orphan(t, orphanAssembly(t, map[string]any{"cloudFormationExecutionRoleArn": "arn:aws:iam::11111:role/stack-exec"}), OrphanOptions{ConstructPaths: []string{"TestStack/MyTable"}}); err != nil {
			t.Fatal(err)
		}
		for _, s := range e.steps(t) {
			awsfake.WantParams(t, s.call, map[string]string{"RoleARN": "arn:aws:iam::11111:role/stack-exec"})
		}
	})
	t.Run("the steps send no tags or notification topics, and set the stack's termination protection", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		if _, err := e.orphan(t, orphanAssembly(t, map[string]any{"tags": map[string]any{"k": "v"}, "terminationProtection": true}), OrphanOptions{ConstructPaths: []string{"TestStack/MyTable"}}); err != nil {
			t.Fatal(err)
		}
		for _, s := range e.steps(t) {
			for k := range s.call.Params {
				if strings.HasPrefix(k, "Tags") || strings.HasPrefix(k, "NotificationARNs") {
					t.Errorf("%s sent %s", s.name, k)
				}
			}
		}
		if st, _ := e.m.Stack("TestStack"); !st.TerminationProtection {
			t.Error("the stack's termination protection isn't set")
		}
	})
	t.Run("the bootstrap stack read is the toolkit's", func(t *testing.T) {
		dir := orphanAssembly(t, map[string]any{"requiresBootstrapStackVersion": 6})
		e := newOrphanEnv(t, orphanDeployed)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "MyToolkit", Outputs: []types.Output{{OutputKey: aws.String("BootstrapVersion"), OutputValue: aws.String("23")}}})
		cfg := e.f.ConfigFor("eu-west-3")
		tk, err := New(Options{Host: e.rec, AWS: AWSOptions{Config: &cfg}, ToolkitStackName: "MyToolkit"})
		if err != nil {
			t.Fatal(err)
		}
		e.tk = tk
		if _, err := e.orphan(t, dir, OrphanOptions{ConstructPaths: []string{"TestStack/MyTable"}}); err != nil {
			t.Errorf("with the toolkit's MyToolkit: %v", err)
		}
	})
}

// An app synthesized by aws-cdk-lib's default synthesizer: roles, the bootstrap version, a published template and the lookup role's fallback (M.5-D8).
func TestOrphanSynthesizedStack(t *testing.T) {
	e := newDeployEnv(t)
	b, err := os.ReadFile(filepath.Join("..", "internal", "fixtures", "testdata", "stack-with-bucket", "cdk.out", "Stack1.template.json"))
	if err != nil {
		t.Fatal(err)
	}
	e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: string(b)})
	var res *OrphanResult
	synctest.Test(t, func(t *testing.T) {
		res, err = e.tk.Orphan(t.Context(), fixture("stack-with-bucket")(t), OrphanOptions{ConstructPaths: []string{"Stack1/MyBucket"}})
	})
	if err != nil || len(res.Resources) != 1 || res.Resources[0].LogicalID != "MyBucketF68F3FF0" {
		t.Fatalf("Orphan() = %+v, %v; want the bucket orphaned", res, err)
	}
	// The lookup role can't be assumed, so the deployed template is read through the deploy role, after a warning.
	// The bucket is retained already, as aws-cdk-lib's default removal policy has it, and nothing references it, so step 2 changes nothing, which upstream allows, and the forced deployment warns of it.
	if w := textMessages(e.rec, iohost.LevelWarn); len(w) != 2 || !strings.Contains(w[0], "cdk-hnb659fds-lookup-role-123456789012-us-east-1") || !strings.HasPrefix(w[1], "You used the --force flag") {
		t.Errorf("warnings = %q, want the lookup role's, then step 2's forced deployment's", w)
	}
	if e.hasStep(t, 1) || len(e.f.CallsTo("ExecuteChangeSet")) != 1 {
		t.Errorf("change sets %v, %d executed; want steps 2 and 3, and step 3's alone executed", e.steps(t), len(e.f.CallsTo("ExecuteChangeSet")))
	}
	for _, s := range e.steps(t) {
		awsfake.WantParams(t, s.call, map[string]string{"RoleARN": "arn:aws:iam::123456789012:role/cdk-hnb659fds-cfn-exec-role-123456789012-us-east-1"})
		if s.call.Params.Get("TemplateURL") != "" {
			t.Errorf("%s was passed by URL, want the deployed template's body", s.name)
		}
	}
	// The template summary publishes the stack's template first, and reads it from where it was published.
	const key = "0b94555154840be84b75bd70846794c140a97ec39d47373114e0dab537e1cb82.json"
	put := e.opIndex("PutObject", func(c awsfake.Call) bool { return strings.HasSuffix(c.Params.Get("Key"), key) })
	summary := e.opIndex("GetTemplateSummary", func(c awsfake.Call) bool { return strings.HasSuffix(c.Params.Get("TemplateURL"), key) })
	executed := e.opIndex("ExecuteChangeSet", func(c awsfake.Call) bool {
		return strings.Contains(c.Params.Get("ChangeSetName"), ":changeSet/cdk-orphan-step3-")
	})
	if put < 0 || summary < 0 || !(executed < put && put < summary) {
		t.Errorf("step 3 executed at %d, the template published at %d, the summary at %d; want them in turn", executed, put, summary)
	}
}

// A template too large to pass directly is uploaded to the staging bucket before each step's change set, and before the template summary.
func TestOrphanLargeTemplate(t *testing.T) {
	e := newDeployEnv(t)
	e.m.CreateStackSync(awsfake.StackSetup{Name: "CDKToolkit", Outputs: []types.Output{
		{OutputKey: aws.String("BucketName"), OutputValue: aws.String("cdk-hnb659fds-assets-11111-eu-west-3")},
		{OutputKey: aws.String("BucketDomainName"), OutputValue: aws.String("staging.example")},
		{OutputKey: aws.String("BootstrapVersion"), OutputValue: aws.String("23")},
	}})
	padding := strings.Repeat("x", 60*1024)
	e.m.CreateStackSync(awsfake.StackSetup{Name: "TestStack", TemplateBody: `{"Resources":{"MyTable":{"Type":"AWS::DynamoDB::Table"},"MyFunction":{"Type":"AWS::Lambda::Function","Metadata":{"Padding":"` + padding + `"},"Properties":{"T":{"Ref":"MyTable"}}}}}`})
	dir := writeAssembly(t, handStack{id: "TestStack", resources: map[string]any{"MyTable": map[string]any{"Type": "AWS::DynamoDB::Table", "Metadata": map[string]any{"Padding": padding}}}, metadata: logicalIDMetadata("/TestStack/MyTable/Resource", "MyTable")})
	if _, err := e.orphan(t, dir, OrphanOptions{ConstructPaths: []string{"TestStack/MyTable"}}); err != nil {
		t.Fatal(err)
	}
	for _, s := range e.steps(t) {
		u := s.call.Params.Get("TemplateURL")
		put := e.opIndex("PutObject", func(c awsfake.Call) bool { return u == "https://staging.example/"+c.Params.Get("Key") })
		if created := e.opIndex("CreateChangeSet", func(c awsfake.Call) bool { return c.Params.Get("ChangeSetName") == s.name }); u == "" || put < 0 || put > created {
			t.Errorf("%s passed by URL %q, uploaded at %d, created at %d; want the template uploaded first", s.name, u, put, created)
		}
	}
	summary := e.f.CallsTo("GetTemplateSummary")
	if len(summary) != 1 || !strings.HasPrefix(summary[0].Params.Get("TemplateURL"), "https://staging.example/cdk/TestStack/") {
		t.Errorf("GetTemplateSummary calls %+v, want the app's template by its uploaded URL", summary)
	}
	if n := len(e.f.CallsTo("PutObject")); n != 3 {
		t.Errorf("%d uploads, want steps 2 and 3's templates and the app's", n)
	}
}

// testTime is a fixed time for responses that need one.
var testTime = time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

// setDisplayName gives the artifact id of the assembly in dir a display name, its hierarchical ID.
func setDisplayName(t *testing.T, dir, id, name string) {
	t.Helper()
	if err := editJSON(filepath.Join(dir, "manifest.json"), func(m map[string]any) {
		m["artifacts"].(map[string]any)[id].(map[string]any)["displayName"] = name
	}); err != nil {
		t.Fatal(err)
	}
}

// addParameters declares params in the template of the stack id of the assembly in dir.
func addParameters(t *testing.T, dir, id string, params map[string]any) {
	t.Helper()
	if err := editJSON(filepath.Join(dir, id+".template.json"), func(m map[string]any) {
		m["Parameters"] = params
	}); err != nil {
		t.Fatal(err)
	}
}

// The boundaries of upstream's safety order: no step starts once one has failed, and nothing is removed until step 2 has succeeded.
func TestOrphanFailedSteps(t *testing.T) {
	t.Run("a failed step 1 stops before step 2, wrapping the deployment's error", func(t *testing.T) {
		for _, atExecution := range []bool{false, true} {
			e := newOrphanEnv(t, orphanDeployed)
			e.failStep(1, atExecution)
			res, err := e.orphanTable(t)
			if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Kind != cdkerr.KindDeployment || !strings.HasPrefix(err.Error(), "orphan step 1: ") || res != nil {
				t.Errorf("at execution %t: error = %v, want step 1's deployment error", atExecution, err)
			}
			if e.hasStep(t, 2) || e.hasMessage("", "Step 2/3") {
				t.Errorf("at execution %t: step 2 started", atExecution)
			}
			st, _ := e.m.Stack("TestStack")
			if valueAt(st.Template, "Resources", "MyTable", "DeletionPolicy") != nil || len(e.m.RetainedResources()) != 0 {
				t.Errorf("at execution %t: the stack changed", atExecution)
			}
		}
	})
	t.Run("a failed step 2 stops before step 3, and the stack rolls back", func(t *testing.T) {
		for _, atExecution := range []bool{false, true} {
			e := newOrphanEnv(t, orphanDeployed)
			e.failStep(2, atExecution)
			res, err := e.orphanTable(t)
			if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Kind != cdkerr.KindDeployment || !strings.HasPrefix(err.Error(), "orphan step 2: ") || res != nil {
				t.Errorf("at execution %t: error = %v, want step 2's deployment error", atExecution, err)
			}
			if e.hasStep(t, 3) || e.hasMessage("", "Step 3/3") {
				t.Errorf("at execution %t: step 3 started", atExecution)
			}
			st, _ := e.m.Stack("TestStack")
			if valueAt(st.Template, "Resources", "MyTable", "DeletionPolicy") != nil || valueAt(st.Template, "Resources", "MyFunction", "Properties", "Environment", "Variables", "TABLE_NAME", "Ref") != "MyTable" {
				t.Errorf("at execution %t: the stack's template = %s, want step 1's", atExecution, templateJSON(t, st.Template))
			}
		}
	})
	t.Run("a failed step 3 leaves the resources retained and decoupled, and running again completes it", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		e.failStep(3, true)
		res, err := e.orphanTable(t)
		if err == nil || !strings.HasPrefix(err.Error(), "orphan step 3: ") || res != nil {
			t.Fatalf("error = %v, want step 3's", err)
		}
		st, _ := e.m.Stack("TestStack")
		if valueAt(st.Template, "Resources", "MyTable", "DeletionPolicy") != "Retain" || valueAt(st.Template, "Resources", "MyFunction", "Properties", "Environment", "Variables", "TABLE_NAME") != "my-table" {
			t.Fatalf("the stack's template = %s, want step 2's", templateJSON(t, st.Template))
		}
		e.f.Handle("ExecuteChangeSet", e.m.Serve)
		e.from = len(e.f.Calls())
		before := len(e.steps(t))
		res, err = e.orphanTable(t)
		if err != nil || len(res.Resources) != 2 {
			t.Fatalf("the second run: %+v, %v", res, err)
		}
		var names []string
		for _, s := range e.steps(t)[before:] {
			names = append(names, s.name[:len("cdk-orphan-stepN")])
		}
		if !slices.Equal(names, []string{"cdk-orphan-step2", "cdk-orphan-step3"}) {
			t.Errorf("the second run's change sets %q, want steps 2 and 3, step 1 having nothing to resolve", names)
		}
		if r := e.m.RetainedResources(); len(r) != 2 || r[0].LogicalID != "MyTable" || r[0].PhysicalID != "my-table" || r[1].LogicalID != "MyTableReplica" {
			t.Errorf("retained %+v, want MyTable and MyTableReplica", r)
		}
	})
	t.Run("a stack paused in a failed state fails its first step, leaving no change set", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "TestStack", Status: "UPDATE_FAILED", TemplateBody: `{"Resources":{"MyTable":{"Type":"AWS::DynamoDB::Table"},"MyFunction":{"Type":"AWS::Lambda::Function","Properties":{"T":{"Ref":"MyTable"}}}}}`})
		_, err := e.orphanTable(t)
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Code != "OrphanDeployFailed" || ce.Msg != "Step 2: unexpected deployment result 'failpaused-need-rollback-first'" {
			t.Errorf("error = %v, want OrphanDeployFailed", err)
		}
		if e.opIndex("DeleteChangeSet", func(c awsfake.Call) bool {
			return strings.Contains(c.Params.Get("ChangeSetName"), ":changeSet/cdk-orphan-step2-")
		}) < 0 {
			t.Error("step 2's change set wasn't deleted")
		}
		if e.hasStep(t, 3) || len(e.f.CallsTo("ExecuteChangeSet")) != 0 {
			t.Error("a change set was executed, or step 3 started")
		}
	})
	t.Run("a change set left unexecuted that can't be deleted fails the step with OrphanDeployFailed and the deletion's error", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "TestStack", Status: "UPDATE_FAILED", TemplateBody: `{"Resources":{"MyTable":{"Type":"AWS::DynamoDB::Table"},"MyFunction":{"Type":"AWS::Lambda::Function","Properties":{"T":{"Ref":"MyTable"}}}}}`})
		// The change set is deleted by name before it is created, and by its ARN once it is left unexecuted.
		arm := e.failOnce("DeleteChangeSet", "no deleting", func(c awsfake.Call) bool { return strings.Contains(c.Params.Get("ChangeSetName"), ":changeSet/") })
		_ = arm()
		res, err := e.orphanTable(t)
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Code != "OrphanDeployFailed" || !strings.Contains(err.Error(), "failpaused-need-rollback-first") || !strings.Contains(err.Error(), "orphan step 2: ") || !strings.Contains(err.Error(), "no deleting") || res != nil || e.hasStep(t, 3) {
			t.Errorf("Orphan() = %+v, %v; want step 2's OrphanDeployFailed with the deletion's error joined", res, err)
		}
	})
}

// Cancellation: nothing starts once the context is done (D9, G.10).
func TestOrphanCancellation(t *testing.T) {
	t.Run("between steps, the stack is left as the last step left it", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		dir := orphanAssembly(t, nil)
		var err error
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			tk := e.toolkitWith(t, onText{Recorder: e.rec, on: "Step 2/3", do: cancelling(cancel)})
			_, err = tk.Orphan(ctx, inDir(dir)(t), OrphanOptions{ConstructPaths: []string{"TestStack/MyTable"}})
		})
		if !errors.Is(err, context.Canceled) || strings.HasPrefix(err.Error(), "orphan step") {
			t.Errorf("error = %v, want the cancellation, before step 2 started", err)
		}
		if !e.hasStep(t, 1) || e.hasStep(t, 2) {
			t.Errorf("change sets %v, want step 1's alone", e.steps(t))
		}
	})
	t.Run("while the plan is confirmed, nothing changes", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		dir := orphanAssembly(t, nil)
		var err error
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			tk := e.toolkitWith(t, onText{Recorder: e.rec, on: "Do you wish to orphan", do: cancelling(cancel)})
			_, err = tk.Orphan(ctx, inDir(dir)(t), OrphanOptions{ConstructPaths: []string{"TestStack/MyTable"}})
		})
		if !errors.Is(err, context.Canceled) || len(e.f.CallsTo("ListStackResources")) != 0 {
			t.Errorf("error = %v, %d ListStackResources calls; want the cancellation before any", err, len(e.f.CallsTo("ListStackResources")))
		}
	})
	t.Run("once step 3 has finished, the result comes with the error", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		dir := orphanAssembly(t, nil)
		var res *OrphanResult
		var err error
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			e.f.Handle("GetTemplateSummary", func(c awsfake.Call) awsfake.Response {
				cancel()
				return e.m.Serve(c)
			})
			res, err = e.tk.Orphan(ctx, inDir(dir)(t), OrphanOptions{ConstructPaths: []string{"TestStack/MyTable"}})
		})
		if !errors.Is(err, context.Canceled) || res == nil || len(res.Resources) != 2 || res.ResourceMapping == nil || len(res.ResourceMapping) != 0 {
			t.Errorf("Orphan() = %+v, %v; want the result, without a mapping, and the cancellation", res, err)
		}
		if w := textMessages(e.rec, iohost.LevelWarn); len(w) != 0 {
			t.Errorf("warnings = %q, want none", w)
		}
	})
}

// Once step 3 has finished, the host's errors come beside the result.
func TestOrphanHostErrorsAfterStep3(t *testing.T) {
	t.Run("refusing the warning that the mapping can't be read", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		e.f.OnError("GetTemplateSummary", http.StatusBadRequest, `<ErrorResponse><Error><Type>Sender</Type><Code>ValidationError</Code><Message>no</Message></Error><RequestId>1</RequestId></ErrorResponse>`)
		e.refusing(t, func(m iohost.Message) bool { return m.Level == iohost.LevelWarn })
		res, err := e.orphanTable(t)
		if err == nil || res == nil || len(res.Resources) != 2 || res.ResourceMapping == nil || len(res.ResourceMapping) != 0 {
			t.Errorf("Orphan() = %+v, %v; want the result, without a mapping, and the host's error", res, err)
		}
	})
	t.Run("refusing the final message", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		e.refusing(t, func(m iohost.Message) bool { return strings.HasPrefix(m.Text, "✅ Resources orphaned") })
		res, err := e.orphanTable(t)
		if err == nil || res == nil || res.ResourceMapping["MyTable"]["TableName"] != "my-table" {
			t.Errorf("Orphan() = %+v, %v; want the result, with its mapping, and the host's error", res, err)
		}
	})
}

// onText records what it is sent, and calls do when it is sent a message or request whose text contains on, failing with do's error.
type onText struct {
	*toolkittest.Recorder
	on string
	do func() error
}

func (h onText) Notify(ctx context.Context, msg iohost.Message) error {
	if strings.Contains(msg.Text, h.on) {
		if err := h.do(); err != nil {
			return err
		}
	}
	return h.Recorder.Notify(ctx, msg)
}

func (h onText) Request(ctx context.Context, req iohost.Request) (any, error) {
	if strings.Contains(req.Text, h.on) {
		if err := h.do(); err != nil {
			return nil, err
		}
	}
	return h.Recorder.Request(ctx, req)
}

// cancelling returns an onText's do that cancels.
func cancelling(cancel context.CancelFunc) func() error {
	return func() error {
		cancel()
		return nil
	}
}

// failOnce makes the first call to op after arm is called, whose parameters match accepts, fail with a ValidationError with message msg, and returns arm.
func (e *deployEnv) failOnce(op, msg string, match func(awsfake.Call) bool) (arm func() error) {
	armed := false
	e.f.Handle(op, func(c awsfake.Call) awsfake.Response {
		if armed && match(c) {
			armed = false
			return awsfake.Response{Status: http.StatusBadRequest, Body: `<ErrorResponse><Error><Type>Sender</Type><Code>ValidationError</Code><Message>` + msg + `</Message></Error><RequestId>1</RequestId></ErrorResponse>`}
		}
		return e.m.Serve(c)
	})
	return func() error {
		armed = true
		return nil
	}
}

// The failures before step 3 return no result, and no step starts after one; a failure after it is a warning.
// An attribute that resolves to no value is left unreplaced, as upstream leaves it.
func TestOrphanFailures(t *testing.T) {
	stack := func(c awsfake.Call) bool { return c.Params.Get("StackName") == "TestStack" }
	t.Run("reading the deployed template", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		arm := e.failOnce("DescribeStacks", "no reading", stack)
		_ = arm()
		res, err := e.orphanTable(t)
		if err == nil || !strings.Contains(err.Error(), "no reading") || res != nil || len(e.rec.Requests()) != 0 {
			t.Errorf("Orphan() = %+v, %v; want the lookup's error, before the confirmation", res, err)
		}
	})
	t.Run("reaching the stack through its lookup role and its deploy role", func(t *testing.T) {
		e := newDeployEnv(t)
		e.f.FailAssumeRole("AccessDenied", "no roles")
		var res *OrphanResult
		var err error
		synctest.Test(t, func(t *testing.T) {
			res, err = e.tk.Orphan(t.Context(), fixture("stack-with-bucket")(t), OrphanOptions{ConstructPaths: []string{"Stack1/MyBucket"}})
		})
		if err == nil || !strings.Contains(err.Error(), "no roles") || res != nil || len(e.f.CallsTo("DescribeStacks")) != 0 {
			t.Errorf("Orphan() = %+v, %v; want the deploy role's error, before the stack is read", res, err)
		}
	})
	t.Run("sending the plan", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		e.refusing(t, func(m iohost.Message) bool { return strings.HasPrefix(m.Text, "Stack: TestStack") })
		res, err := e.orphanTable(t)
		if err == nil || res != nil || len(e.rec.Requests()) != 0 {
			t.Errorf("Orphan() = %+v, %v; want the host's error, before the confirmation", res, err)
		}
	})
	t.Run("asking for the confirmation", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		e.tk = e.toolkitWith(t, onText{Recorder: e.rec, on: "Do you wish to orphan", do: func() error { return errors.New("no answer") }})
		res, err := e.orphanTable(t)
		if err == nil || err.Error() != "no answer" || res != nil || len(e.f.CallsTo("ListStackResources")) != 0 {
			t.Errorf("Orphan() = %+v, %v; want the host's error, before the resources are read", res, err)
		}
	})
	t.Run("listing the resources", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		arm := e.failOnce("ListStackResources", "no listing", anyCall)
		_ = arm()
		res, err := e.orphanTable(t)
		if err == nil || !strings.Contains(err.Error(), "no listing") || res != nil || len(e.steps(t)) != 0 {
			t.Errorf("Orphan() = %+v, %v; want the listing's error, before any step", res, err)
		}
	})
	t.Run("reading the resolved attributes", func(t *testing.T) {
		// Between step 1's execution and step 2's change set, the stack is read until step 1 completes, then for its outputs, then by step 2's lookup.
		clean := newOrphanEnv(t, orphanDeployed)
		if _, err := clean.orphanTable(t); err != nil {
			t.Fatal(err)
		}
		executed := clean.opIndex("ExecuteChangeSet", anyCall)
		reads := 0
		for _, c := range clean.f.Calls()[executed:clean.opIndex("CreateChangeSet", func(c awsfake.Call) bool {
			return strings.HasPrefix(c.Params.Get("ChangeSetName"), "cdk-orphan-step2-")
		})] {
			if c.Op == "DescribeStacks" && stack(c) {
				reads++
			}
		}
		e := newOrphanEnv(t, orphanDeployed)
		n := 0
		arm := e.failOnce("DescribeStacks", "no outputs", func(c awsfake.Call) bool {
			if !stack(c) {
				return false
			}
			n++
			return n == reads-1
		})
		e.f.Handle("ExecuteChangeSet", func(c awsfake.Call) awsfake.Response {
			_ = arm()
			return e.m.Serve(c)
		})
		res, err := e.orphanTable(t)
		if err == nil || !strings.Contains(err.Error(), "no outputs") || strings.HasPrefix(err.Error(), "orphan step") || res != nil || e.hasStep(t, 2) {
			t.Errorf("Orphan() = %+v, %v; want the outputs' error, after step 1 and before step 2", res, err)
		}
	})
	t.Run("an attribute resolved to an empty value isn't replaced", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		e.f.Handle("DescribeStacks", func(c awsfake.Call) awsfake.Response {
			r := e.m.Serve(c)
			r.Body = strings.ReplaceAll(r.Body, "<OutputValue>my-table.StreamArn</OutputValue>", "<OutputValue></OutputValue>")
			return r
		})
		_, _ = e.orphanTable(t)
		vars := valueAt(e.step(t, 2).template, "Resources", "MyFunction", "Properties", "Environment", "Variables")
		if got := templateJSON(t, valueAt(vars, "STREAM_ARN")); got != `{"Fn::GetAtt":["MyTable","StreamArn"]}` {
			t.Errorf("STREAM_ARN = %s, want the GetAtt", got)
		}
		if got := templateJSON(t, valueAt(vars, "CONNECTION", "Fn::Sub")); !strings.Contains(got, "table/my-table/${MyTable.StreamArn}") {
			t.Errorf("CONNECTION = %s, want the attribute's reference kept", got)
		}
	})
	t.Run("decoupling the template", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "TestStack", TemplateBody: `{"Resources":{"T(":{"Type":"AWS::SNS::Topic"},"F":{"Type":"AWS::Lambda::Function","Properties":{"S":{"Fn::Sub":"x"}}}}}`, PhysicalIDs: map[string]string{"T(": "t"}})
		dir := writeAssembly(t, handStack{id: "TestStack", resources: handles("H"), metadata: logicalIDMetadata("/TestStack/T/Resource", "T(")})
		res, err := e.orphan(t, dir, OrphanOptions{ConstructPaths: []string{"TestStack/T"}})
		if err == nil || strings.HasPrefix(err.Error(), "orphan step") || res != nil || len(e.steps(t)) != 0 {
			t.Errorf("Orphan() = %+v, %v; want the logical ID pattern's error, before any step", res, err)
		}
	})
	t.Run("looking the stack up for a step", func(t *testing.T) {
		e := newOrphanEnv(t, `{"Resources":{"MyTable":{"Type":"AWS::DynamoDB::Table"},"MyFunction":{"Type":"AWS::Lambda::Function","Properties":{"T":{"Ref":"MyTable"}}}}}`)
		e.tk = e.toolkitWith(t, onText{Recorder: e.rec, on: "Step 2/3", do: e.failOnce("DescribeStacks", "no lookup", stack)})
		res, err := e.orphanTable(t)
		if err == nil || !strings.HasPrefix(err.Error(), "orphan step 2: ") || !strings.Contains(err.Error(), "no lookup") || res != nil || len(e.steps(t)) != 0 {
			t.Errorf("Orphan() = %+v, %v; want step 2's lookup error, before its change set", res, err)
		}
	})
	t.Run("a step's template too large to pass directly, without a bootstrap stack", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "TestStack", TemplateBody: `{"Resources":{"MyTable":{"Type":"AWS::DynamoDB::Table"},"MyFunction":{"Type":"AWS::Lambda::Function","Metadata":{"Padding":"` + strings.Repeat("x", 60*1024) + `"},"Properties":{"T":{"Ref":"MyTable"}}}}}`})
		dir := writeAssembly(t, handStack{id: "TestStack", resources: handles("H"), metadata: logicalIDMetadata("/TestStack/MyTable/Resource", "MyTable")})
		res, err := e.orphan(t, dir, OrphanOptions{ConstructPaths: []string{"TestStack/MyTable"}})
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Code != "TemplateTooLargeToDeploy" || !strings.HasPrefix(err.Error(), "orphan step 2: ") || res != nil || len(e.steps(t)) != 0 {
			t.Errorf("Orphan() = %+v, %v; want step 2's TemplateTooLargeToDeploy, before its change set", res, err)
		}
	})
	t.Run("publishing the template for its summary is a warning", func(t *testing.T) {
		e := newDeployEnv(t)
		b, err := os.ReadFile(filepath.Join("..", "internal", "fixtures", "testdata", "stack-with-bucket", "cdk.out", "Stack1.template.json"))
		if err != nil {
			t.Fatal(err)
		}
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: string(b)})
		e.f.OnError("PutObject", http.StatusForbidden, awsfake.S3Error("AccessDenied", "no uploads"))
		var res *OrphanResult
		synctest.Test(t, func(t *testing.T) {
			res, err = e.tk.Orphan(t.Context(), fixture("stack-with-bucket")(t), OrphanOptions{ConstructPaths: []string{"Stack1/MyBucket"}})
		})
		if w := textMessages(e.rec, iohost.LevelWarn); err != nil || res == nil || len(e.f.CallsTo("GetTemplateSummary")) != 0 || !strings.HasPrefix(w[len(w)-1], "Could not retrieve resource identifiers for import: ") || !strings.Contains(w[len(w)-1], "Failed to publish asset Stack1 Template") {
			t.Errorf("Orphan() = %+v, %v, warnings %q; want the upload's warning, and no summary", res, err, w)
		}
	})
	t.Run("the app's template too large to pass directly for its summary, without a bootstrap stack, is a warning", func(t *testing.T) {
		e := newOrphanEnv(t, orphanDeployed)
		dir := writeAssembly(t, handStack{id: "TestStack", resources: map[string]any{"MyTable": map[string]any{"Type": "AWS::DynamoDB::Table", "Metadata": map[string]any{"Padding": strings.Repeat("x", 60*1024)}}}, metadata: logicalIDMetadata("/TestStack/MyTable/Resource", "MyTable")})
		res, err := e.orphan(t, dir, OrphanOptions{ConstructPaths: []string{"TestStack/MyTable"}})
		if w := textMessages(e.rec, iohost.LevelWarn); err != nil || res == nil || len(e.f.CallsTo("GetTemplateSummary")) != 0 || !slices.Equal(w, []string{`Could not retrieve resource identifiers for import: Template too large to deploy ("cdk bootstrap" is required)`}) {
			t.Errorf("Orphan() = %+v, %v, warnings %q; want the template's warning, and no summary", res, err, w)
		}
	})
}

// A stack whose creation failed is refused after the plan, before CDK_TOOLKIT_I8810 and before anything changes, with a KindToolkit error with no Code, where upstream's first step deletes it and creates it afresh from the deployed template, orphaning new resources (M.5-D4).
func TestOrphanRefusesFailedCreation(t *testing.T) {
	for _, status := range []string{"ROLLBACK_COMPLETE", "ROLLBACK_FAILED"} {
		t.Run(status, func(t *testing.T) {
			e := newDeployEnv(t)
			e.m.CreateStackSync(awsfake.StackSetup{Name: "TestStack", Status: status, TemplateBody: `{"Resources":{"MyTable":{"Type":"AWS::DynamoDB::Table"},"MyFunction":{"Type":"AWS::Lambda::Function","Properties":{"T":{"Ref":"MyTable"}}}}}`})
			e.f.On("ListStackResources", awsfake.QueryResponse("ListStackResources", &cloudformation.ListStackResourcesOutput{StackResourceSummaries: []types.StackResourceSummary{
				{LogicalResourceId: aws.String("MyTable"), PhysicalResourceId: aws.String("deleted-table"), ResourceType: aws.String("AWS::DynamoDB::Table"), ResourceStatus: types.ResourceStatusDeleteComplete, LastUpdatedTimestamp: aws.Time(testTime)},
			}}))
			res, err := e.orphanTable(t)
			ce, ok := errors.AsType[*cdkerr.Error](err)
			if want := "Stack TestStack failed creation and is in " + status + ": there is nothing to orphan"; res != nil || !ok || ce.Kind != cdkerr.KindToolkit || ce.Code != "" || ce.Error() != want {
				t.Errorf("Orphan() = %+v, %#v; want a KindToolkit error with no Code: %s", res, err, want)
			}
			if r := e.rec.Requests(); len(r) != 0 {
				t.Errorf("requests = %+v, want no CDK_TOOLKIT_I8810", r)
			}
			if e.hasMessage("", "Resources to orphan") {
				t.Error("the plan was shown, want the refusal first")
			}
			for _, op := range []string{"CreateChangeSet", "ExecuteChangeSet", "DeleteStack", "CreateStack", "UpdateStack", "ListStackResources"} {
				if n := len(e.f.CallsTo(op)); n != 0 {
					t.Errorf("%s calls = %d, want 0", op, n)
				}
			}
			if st, _ := e.m.Stack("TestStack"); st.Status != status {
				t.Errorf("the stack is %s, want it left %s", st.Status, status)
			}
		})
	}
}

// The fixes of upstream's defects M.5-D3, M.5-D5 and M.5-D6, each with what upstream does.
func TestOrphanFixes(t *testing.T) {
	t.Run("M.5-D3: the steps' parameters are those of the template each deploys, every one keeping its deployed value", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{
			Name:         "TestStack",
			TemplateBody: `{"Parameters":{"Old":{"Type":"String","Default":"default"},"Shared":{"Type":"String"}},"Resources":{"MyTable":{"Type":"AWS::DynamoDB::Table"},"MyFunction":{"Type":"AWS::Lambda::Function","Properties":{"T":{"Ref":"MyTable"}}}}}`,
			Parameters:   []types.Parameter{{ParameterKey: aws.String("Old"), ParameterValue: aws.String("kept")}, {ParameterKey: aws.String("Shared"), ParameterValue: aws.String("shared")}},
		})
		dir := writeAssembly(t, handStack{id: "TestStack", resources: map[string]any{"MyTable": map[string]any{"Type": "AWS::DynamoDB::Table"}}, metadata: logicalIDMetadata("/TestStack/MyTable/Resource", "MyTable")})
		// Upstream sends the app's parameters: Shared alone, so Old takes its default; and New, which has no default and no deployed value, fails the first step with MissingParameters.
		addParameters(t, dir, "TestStack", map[string]any{"Shared": map[string]any{"Type": "String"}, "New": map[string]any{"Type": "String"}})
		if _, err := e.orphan(t, dir, OrphanOptions{ConstructPaths: []string{"TestStack/MyTable"}}); err != nil {
			t.Fatal(err)
		}
		for _, s := range e.steps(t) {
			awsfake.WantParams(t, s.call, map[string]string{"Parameters.member.1.ParameterKey": "Old", "Parameters.member.1.UsePreviousValue": "true", "Parameters.member.2.ParameterKey": "Shared", "Parameters.member.2.UsePreviousValue": "true", "Parameters.member.3.ParameterKey": ""})
		}
		st, _ := e.m.Stack("TestStack")
		if i := slices.IndexFunc(st.Parameters, func(p types.Parameter) bool { return aws.ToString(p.ParameterKey) == "Old" }); i < 0 || aws.ToString(st.Parameters[i].ParameterValue) != "kept" {
			t.Errorf("parameters %+v, want Old kept, where upstream's takes its default", st.Parameters)
		}
	})
	t.Run("M.5-D5: a value with a replacement pattern is written as it is in an Fn::Sub", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "TestStack", TemplateBody: `{"Resources":{"MyTable":{"Type":"AWS::DynamoDB::Table"},"MyFunction":{"Type":"AWS::Lambda::Function","Properties":{"S":{"Fn::Sub":"id=${MyTable}"},"R":{"Ref":"MyTable"}}}}}`, PhysicalIDs: map[string]string{"MyTable": "a$&b"}})
		if _, err := e.orphanTable(t); err != nil {
			t.Fatal(err)
		}
		props := valueAt(e.step(t, 2).template, "Resources", "MyFunction", "Properties")
		// Upstream writes the Fn::Sub's as "id=a${MyTable}b", "$&" substituted by the match.
		if valueAt(props, "S", "Fn::Sub") != "id=a$&b" || valueAt(props, "R") != "a$&b" {
			t.Errorf("MyFunction's properties = %s, want the value as it is", templateJSON(t, props))
		}
	})
	t.Run("M.5-D6: a resource at the path given is matched, and overlapping paths list it once", func(t *testing.T) {
		// Upstream fails the first with OrphanNoResources before the confirmation, and lists MyTableReplica twice in the second, "Resources to orphan (3):".
		e := newOrphanEnv(t, orphanDeployed)
		res, err := e.orphan(t, orphanAssembly(t, nil), OrphanOptions{ConstructPaths: []string{"TestStack/MyTable/Resource"}})
		if err != nil || len(res.Resources) != 1 || res.Resources[0].LogicalID != "MyTable" || !e.hasMessage("", "Resources to orphan (1):") {
			t.Errorf("Orphan() = %+v, %v; want MyTable", res, err)
		}
		e = newOrphanEnv(t, orphanDeployed)
		res, err = e.orphan(t, orphanAssembly(t, nil), OrphanOptions{ConstructPaths: []string{"TestStack/MyTable", "TestStack/MyTable/Replicaeu-north-1"}})
		if err != nil || len(res.Resources) != 2 || !e.hasMessage("", "Resources to orphan (2):") {
			t.Errorf("Orphan() = %+v, %v; want MyTable and MyTableReplica, once each", res, err)
		}
	})
}

// D10's done-when: an orphaned resource survives the deletion of its stack, and what referenced it holds its value.
func TestOrphanedResourceSurvivesStackDeletion(t *testing.T) {
	e := newDeployEnv(t)
	e.m.CreateStackSync(awsfake.StackSetup{Name: "TestStack", TemplateBody: `{"Resources":{
		"Bucket":{"Type":"AWS::S3::Bucket","Properties":{"BucketName":"my-bucket"}},
		"Function":{"Type":"AWS::Lambda::Function","Properties":{"Environment":{"Variables":{"BUCKET":{"Ref":"Bucket"},"BUCKET_ARN":{"Fn::GetAtt":["Bucket","Arn"]}}}}}}}`, PhysicalIDs: map[string]string{"Bucket": "my-bucket"}})
	dir := writeAssembly(t, handStack{id: "TestStack", resources: map[string]any{"Bucket": map[string]any{"Type": "AWS::S3::Bucket"}}, metadata: logicalIDMetadata("/TestStack/Bucket/Resource", "Bucket", "/TestStack/Function/Resource", "Function")})
	res, err := e.orphan(t, dir, OrphanOptions{ConstructPaths: []string{"TestStack/Bucket"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := res.ResourceMapping; len(got) != 1 || got["Bucket"]["BucketName"] != "my-bucket" {
		t.Errorf("mapping = %v, want the bucket's name", got)
	}
	st, _ := e.m.Stack("TestStack")
	vars := valueAt(st.Template, "Resources", "Function", "Properties", "Environment", "Variables")
	if valueAt(vars, "BUCKET") != "my-bucket" || valueAt(vars, "BUCKET_ARN") != "my-bucket.Arn" || valueAt(st.Template, "Resources", "Bucket") != nil {
		t.Fatalf("the stack's template = %s, want the function holding the bucket's values and no bucket", templateJSON(t, st.Template))
	}
	synctest.Test(t, func(t *testing.T) {
		if _, err := e.tk.Destroy(t.Context(), inDir(dir)(t), DestroyOptions{Stacks: all()}); err != nil {
			t.Fatal(err)
		}
	})
	if st, _ := e.m.Stack(st.ID); st.Status != "DELETE_COMPLETE" {
		t.Errorf("the stack is %s, want it deleted", st.Status)
	}
	want := awsfake.RetainedResource{StackName: "TestStack", StackID: st.ID, LogicalID: "Bucket", Type: "AWS::S3::Bucket", PhysicalID: "my-bucket"}
	if r := e.m.RetainedResources(); len(r) != 1 || r[0] != want {
		t.Errorf("retained %+v, want the bucket, retained when step 3 removed it", r)
	}
}
