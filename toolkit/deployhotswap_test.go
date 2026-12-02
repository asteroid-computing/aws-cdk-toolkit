// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/deploy"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The tests of upstream's actions/deploy-hotswap.test.ts, and of the hotswap tests of api/deployments/deploy-stack.test.ts and cloudformation-deployments.test.ts that M.1-D13 lists, against L.1's CloudFormation model and awsfake's Cloud Control, rather than mocks of Deployments and tryHotswapDeployment; then tests of M.1's decisions that the deploy action carries out.
// Upstream's warning tests deploy the fixture two-empty-stacks, whose stacks are in an account the toolkit's credentials aren't for, which a hotswap can't use, as upstream's can't; these deploy two stacks written by hand instead.
// Upstream's test of the ECS property overrides, which checks that they reach deployStack, here checks that they reach ECS's UpdateService and its wait.

const (
	hotStack      = "Hot"
	hotMachine    = "AWS::StepFunctions::StateMachine"
	hotMachineARN = "arn:aws:states:eu-west-3:11111:stateMachine:my-machine"
	hotFallbackUA = "cdk-hotswap/fallback"
)

// hotEnv is newDeployEnv's toolkit and models, with awsfake's Cloud Control and the state machine's registry schema.
type hotEnv struct {
	*deployEnv
	cc *awsfake.CloudControl
}

func newHotEnv(t *testing.T) *hotEnv {
	t.Helper()
	e := &hotEnv{deployEnv: newDeployEnv(t)}
	e.cc = awsfake.NewCloudControl(e.f, 0)
	e.m.SetResourceSchema(hotMachine, `{"primaryIdentifier": ["/properties/Arn"]}`)
	return e
}

// machineDef is a state machine whose definition is definition, as JSON.
func machineDef(definition string) map[string]any {
	var d any
	if err := json.Unmarshal([]byte(definition), &d); err != nil {
		panic(err)
	}
	return map[string]any{"Type": hotMachine, "Properties": map[string]any{"DefinitionString": d}}
}

// givenHot sets up the deployed stack Hot, whose state machine's definition is "old", with the template's parameters and the stack's parameter values.
func (e *hotEnv) givenHot(t *testing.T, parameters string, values ...types.Parameter) {
	t.Helper()
	// The keys are in hotAssembly's order, so that the template is the same as one synthesized the same.
	template := `{`
	if parameters != "" {
		template += `"Parameters": ` + parameters + `, `
	}
	template += `"Resources": {"Machine": {"Properties": {"DefinitionString": "old"}, "Type": "` + hotMachine + `"}}}`
	e.m.CreateStackSync(awsfake.StackSetup{Name: hotStack, TemplateBody: template, Parameters: values, PhysicalIDs: map[string]string{"Machine": hotMachineARN}})
}

// hotAssembly writes an assembly of the stack Hot, with the resources, and the template's parameters when not nil, and returns its directory.
func hotAssembly(t *testing.T, resources map[string]any, parameters map[string]any) string {
	t.Helper()
	dir := writeAssembly(t, handStack{id: hotStack, resources: resources})
	if parameters != nil {
		path := filepath.Join(dir, hotStack+".template.json")
		if err := editJSON(path, func(m map[string]any) { m["Parameters"] = parameters }); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// definitionPatch returns the definition the one UpdateResource request sent the state machine, or fails.
func (e *hotEnv) definitionPatch(t *testing.T) string {
	t.Helper()
	calls := e.f.CallsTo("UpdateResource")
	if len(calls) != 1 {
		t.Fatalf("UpdateResource calls = %d, want 1", len(calls))
	}
	var in struct{ TypeName, Identifier, PatchDocument string }
	if err := json.Unmarshal([]byte(calls[0].Body), &in); err != nil {
		t.Fatal(err)
	}
	if in.TypeName != hotMachine || in.Identifier != hotMachineARN {
		t.Errorf("UpdateResource of %s %s, want the state machine", in.TypeName, in.Identifier)
	}
	var patch []struct {
		Op    string `json:"op"`
		Path  string `json:"path"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal([]byte(in.PatchDocument), &patch); err != nil {
		t.Fatal(err)
	}
	if len(patch) != 1 || patch[0].Op != "replace" || patch[0].Path != "/DefinitionString" {
		t.Fatalf("patch = %+v, want the definition replaced", patch)
	}
	return patch[0].Value
}

// hasText reports whether a message has text containing s.
func (e *hotEnv) hasText(s string) bool {
	return slices.ContainsFunc(e.rec.Messages(), func(m iohost.Message) bool { return strings.Contains(m.Text, s) })
}

// hotswapWarnings returns the hotswap warnings sent.
func (e *deployEnv) hotswapWarnings() []iohost.Message {
	var out []iohost.Message
	for _, m := range e.rec.Messages() {
		if m.Level == iohost.LevelWarn && strings.Contains(strings.ToLower(m.Text), "hotswap deployments") {
			out = append(out, m)
		}
	}
	return out
}

// cacheOf returns the hotswap cache of the stack Hot in the assembly in dir, or nil.
func cacheOf(dir string) *deploy.HotswapCache {
	return deploy.ReadHotswapCache(dir, hotStack, "11111", "eu-west-3", nil)
}

// writeHotCache writes a hotswap cache for the stack Hot in the assembly in dir.
func writeHotCache(t *testing.T, dir string) {
	t.Helper()
	if err := deploy.WriteHotswapCache(dir, hotStack, "11111", "eu-west-3", nil, nil); err != nil {
		t.Fatal(err)
	}
	if cacheOf(dir) == nil {
		t.Fatal("the cache wasn't written")
	}
}

// userAgents reports whether every call to the operations carries the fallback's user agent, and whether any does.
func (e *hotEnv) fallbackUserAgent(ops ...string) (all, any bool) {
	all = true
	n := 0
	for _, op := range ops {
		for _, c := range e.f.CallsTo(op) {
			n++
			has := strings.Contains(c.Header.Get("User-Agent"), hotFallbackUA)
			all = all && has
			any = any || has
		}
	}
	return all && n > 0, any
}

func TestDeployHotswapUpstream(t *testing.T) {
	twoStacks := func(t *testing.T) Source {
		return inDir(writeAssembly(t, handStack{id: "Stack1", resources: handles("Handle")}, handStack{id: "Stack2", resources: handles("Handle")}))(t)
	}
	t.Run("deploy with hotswap/does print hotswap warnings for hotswap with fallback", func(t *testing.T) {
		e := newHotEnv(t)
		if _, err := e.deploy(t, twoStacks, DeployOptions{Method: &HotswapDeployment{Fallback: &ChangeSetDeployment{}}}); err != nil {
			t.Fatal(err)
		}
		if w := e.hotswapWarnings(); len(w) != 1 || w[0].Code != iohost.ToolkitW5400.ID {
			t.Errorf("hotswap warnings = %+v, want CDK_TOOLKIT_W5400 once", w)
		}
	})
	t.Run("deploy with hotswap/does print hotswap warnings for hotswap only", func(t *testing.T) {
		e := newHotEnv(t)
		if _, err := e.deploy(t, twoStacks, DeployOptions{Method: &HotswapDeployment{}}); err != nil {
			t.Fatal(err)
		}
		want := "⚠️ Hotswap deployments deliberately introduce CloudFormation drift to speed up deployments\n⚠️ They should only be used for development - never use them for your production Stacks!"
		if w := e.hotswapWarnings(); len(w) != 1 || w[0].Code != iohost.ToolkitW5400.ID || w[0].Text != want {
			t.Errorf("hotswap warnings = %+v, want CDK_TOOLKIT_W5400 once, %q", w, want)
		}
	})
	for _, method := range []DeploymentMethod{nil, &ChangeSetDeployment{}} {
		name := "deploy without hotswap/does not print hotswap warnings for default method"
		if method != nil {
			name = "deploy without hotswap/does not print hotswap warnings for change-set method"
		}
		t.Run(name, func(t *testing.T) {
			e := newHotEnv(t)
			if _, err := e.deploy(t, twoStacks, DeployOptions{Method: method}); err != nil {
				t.Fatal(err)
			}
			if w := e.hotswapWarnings(); len(w) != 0 {
				t.Errorf("hotswap warnings = %+v, want none", w)
			}
		})
	}

	// deploy-stack.test.ts
	t.Run("calls tryHotswapDeployment() if deploymentMethod is hotswap with fallback", func(t *testing.T) {
		e := newHotEnv(t)
		dir := hotAssembly(t, map[string]any{"Machine": machineDef(`"new"`)}, nil)
		if _, err := e.deploy(t, inDir(dir), DeployOptions{Method: &HotswapDeployment{Fallback: &ChangeSetDeployment{}}}); err != nil {
			t.Fatal(err)
		}
		if got := e.rec.WithCode(iohost.ToolkitI5400.ID); len(got) != 1 {
			t.Errorf("I5400 messages = %d, want 1", len(got))
		}
		// The stack doesn't exist, so the hotswap falls back, and the fallback's calls carry its user agent.
		if !e.hasText("Falling back to doing a full deployment") {
			t.Error("no message that the deployment falls back")
		}
		if all, _ := e.fallbackUserAgent("CreateChangeSet", "ExecuteChangeSet"); !all {
			t.Errorf("the fallback's calls don't all carry %s", hotFallbackUA)
		}
		if _, any := e.fallbackUserAgent("ListStackResources", "GetTemplate", "DescribeType"); any {
			t.Errorf("the hotswap's calls carry %s", hotFallbackUA)
		}
	})
	t.Run("calls tryHotswapDeployment() if deploymentMethod is hotswap-only", func(t *testing.T) {
		e := newHotEnv(t)
		e.givenHot(t, "")
		dir := hotAssembly(t, map[string]any{"Machine": machineDef(`"old"`)}, nil)
		res, err := e.deploy(t, inDir(dir), DeployOptions{Method: &HotswapDeployment{}, Force: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Stacks) != 1 || !strings.HasPrefix(res.Stacks[0].StackARN, "arn:aws:cloudformation:") {
			t.Errorf("result = %+v, want the stack", res)
		}
		if !e.hasText(hotStack + " (no changes)") {
			t.Error("the stack isn't reported a no-op")
		}
		if got := e.rec.WithCode(iohost.ToolkitI5400.ID); len(got) != 1 {
			t.Errorf("I5400 messages = %d, want 1", len(got))
		}
		if _, any := e.fallbackUserAgent("DescribeStacks", "GetTemplate", "ListStackResources", "CreateChangeSet"); any {
			t.Errorf("a call carries %s", hotFallbackUA)
		}
	})
	t.Run("correctly passes CFN parameters when hotswapping", func(t *testing.T) {
		e := newHotEnv(t)
		e.givenHot(t, "")
		dir := hotAssembly(t, map[string]any{"Machine": machineDef(`{"Fn::Join": ["|", [{"Ref": "A"}, {"Ref": "B"}]]}`)}, nil)
		if _, err := e.deploy(t, inDir(dir), DeployOptions{Method: &HotswapDeployment{Fallback: &ChangeSetDeployment{}}, Parameters: StackParameters{Values: map[string]string{"A": "A-value", "B": "B=value", "D": ""}}}); err != nil {
			t.Fatal(err)
		}
		if got := e.definitionPatch(t); got != "A-value|B=value" {
			t.Errorf("definition = %q, want the parameters' values", got)
		}
	})
	t.Run("correctly passes SSM parameters when hotswapping", func(t *testing.T) {
		e := newHotEnv(t)
		declared := `{"SomeParameter": {"Type": "AWS::SSM::Parameter::Value<String>", "Default": "ParameterName"}}`
		e.givenHot(t, declared, types.Parameter{ParameterKey: aws.String("SomeParameter"), ParameterValue: aws.String("ParameterName"), ResolvedValue: aws.String("SomeValue")})
		dir := hotAssembly(t, map[string]any{"Machine": machineDef(`{"Ref": "SomeParameter"}`)}, map[string]any{"SomeParameter": map[string]any{"Type": "AWS::SSM::Parameter::Value<String>", "Default": "ParameterName"}})
		if _, err := e.deploy(t, inDir(dir), DeployOptions{Method: &HotswapDeployment{Fallback: &ChangeSetDeployment{}}}); err != nil {
			t.Fatal(err)
		}
		if got := e.definitionPatch(t); got != "SomeValue" {
			t.Errorf("definition = %q, want the parameter's resolved value", got)
		}
	})
	t.Run("prints revert-drift recommendation on successful hotswap deployment", func(t *testing.T) {
		e := newHotEnv(t)
		e.givenHot(t, "")
		dir := hotAssembly(t, map[string]any{"Machine": machineDef(`"new"`)}, nil)
		if _, err := e.deploy(t, inDir(dir), DeployOptions{Method: &HotswapDeployment{}}); err != nil {
			t.Fatal(err)
		}
		if !e.hasText("Your next non-hotswap deployment with aws://11111/eu-west-3 should include '--revert-drift' to resolve the drift that was introduced while hotswapping.") {
			t.Error("no revert-drift recommendation")
		}
	})
	t.Run("hotswap template cache/writeHotswapTemplateCache is called on a successful hotswap deployment", func(t *testing.T) {
		e := newHotEnv(t)
		e.givenHot(t, "")
		dir := hotAssembly(t, map[string]any{"Machine": machineDef(`"new"`)}, nil)
		if _, err := e.deploy(t, inDir(dir), DeployOptions{Method: &HotswapDeployment{Fallback: &ChangeSetDeployment{}}}); err != nil {
			t.Fatal(err)
		}
		if got := e.definitionPatch(t); got != "new" {
			t.Errorf("definition = %q, want new", got)
		}
		if cacheOf(dir) == nil {
			t.Error("the cache wasn't written")
		}
		if got := e.calls("CreateChangeSet", "ExecuteChangeSet"); len(got) != 0 {
			t.Errorf("calls %v, want no change set", got)
		}
	})
	t.Run("hotswap template cache/invalidateHotswapTemplateCache is called on a non-hotswap deployment", func(t *testing.T) {
		e := newHotEnv(t)
		e.givenHot(t, "")
		dir := hotAssembly(t, map[string]any{"Machine": machineDef(`"new"`)}, nil)
		writeHotCache(t, dir)
		if _, err := e.deploy(t, inDir(dir), DeployOptions{Method: &ChangeSetDeployment{}}); err != nil {
			t.Fatal(err)
		}
		if cacheOf(dir) != nil {
			t.Error("the cache wasn't removed")
		}
	})
	t.Run("hotswap template cache/invalidateHotswapTemplateCache is called on a hotswap fallback deployment", func(t *testing.T) {
		e := newHotEnv(t)
		e.givenHot(t, "")
		dir := hotAssembly(t, map[string]any{"Machine": machineDef(`"new"`), "Topic": map[string]any{"Type": "AWS::SNS::Topic"}}, nil)
		writeHotCache(t, dir)
		if _, err := e.deploy(t, inDir(dir), DeployOptions{Method: &HotswapDeployment{Fallback: &ChangeSetDeployment{}}}); err != nil {
			t.Fatal(err)
		}
		if got := e.calls("CreateChangeSet", "ExecuteChangeSet"); !slices.Equal(got, []string{"CreateChangeSet", "ExecuteChangeSet"}) {
			t.Errorf("calls %v, want the fallback's change set", got)
		}
		if cacheOf(dir) != nil {
			t.Error("the cache wasn't removed")
		}
	})
	t.Run("does not call tryHotswapDeployment() if deploymentMethod is not hotswap", func(t *testing.T) {
		e := newHotEnv(t)
		dir := hotAssembly(t, map[string]any{"Machine": machineDef(`"new"`)}, nil)
		if _, err := e.deploy(t, inDir(dir), DeployOptions{}); err != nil {
			t.Fatal(err)
		}
		if got := e.rec.WithCode(iohost.ToolkitI5400.ID); len(got) != 0 {
			t.Errorf("I5400 messages = %d, want none", len(got))
		}
	})
	t.Run("rollback still defaults to enabled even if 'hotswap' is enabled", func(t *testing.T) {
		e := newHotEnv(t)
		dir := hotAssembly(t, map[string]any{"Machine": machineDef(`"new"`)}, nil)
		if _, err := e.deploy(t, inDir(dir), DeployOptions{Method: &HotswapDeployment{Fallback: &ChangeSetDeployment{}}}); err != nil {
			t.Fatal(err)
		}
		calls := e.f.CallsTo("ExecuteChangeSet")
		if len(calls) != 1 || calls[0].Params.Get("DisableRollback") == "true" {
			t.Errorf("ExecuteChangeSet calls = %+v, want one, rolling back", calls)
		}
	})
	t.Run("deploy is not skipped if we are deploying and there is a change from the last hotswap deployment", func(t *testing.T) {
		e := newHotEnv(t)
		e.givenHot(t, "")
		dir := hotAssembly(t, map[string]any{"Machine": machineDef(`"old"`)}, nil)
		// The last hotswap left the state machine with another definition.
		if err := deploy.WriteHotswapCache(dir, hotStack, "11111", "eu-west-3", nil, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := e.deploy(t, inDir(dir), DeployOptions{}); err != nil {
			t.Fatal(err)
		}
		if got := e.calls("CreateChangeSet"); len(got) != 1 {
			t.Errorf("calls %v, want a change set", got)
		}
	})
	t.Run("deploy is skipped if no changes detected between current and previous hotswap templates", func(t *testing.T) {
		e := newHotEnv(t)
		e.givenHot(t, "")
		dir := hotAssembly(t, map[string]any{"Machine": machineDef(`"old"`)}, nil)
		// The cache holds the template as it is synthesized.
		if _, err := e.deploy(t, inDir(dir), DeployOptions{Method: &HotswapDeployment{}, Force: true}); err != nil {
			t.Fatal(err)
		}
		if cacheOf(dir) == nil {
			t.Fatal("the cache wasn't written")
		}
		first := len(e.rec.Messages())
		if _, err := e.deploy(t, inDir(dir), DeployOptions{Method: &HotswapDeployment{}}); err != nil {
			t.Fatal(err)
		}
		second := e.rec.Messages()[first:]
		if slices.ContainsFunc(second, func(m iohost.Message) bool { return m.Code == iohost.ToolkitI5400.ID }) {
			t.Error("the second deployment attempted a hotswap")
		}
		if !slices.ContainsFunc(second, func(m iohost.Message) bool {
			return m.Level == iohost.LevelInfo && m.Text == "✨ hotswap deployment skipped - no changes were detected (use --force to override)"
		}) {
			t.Errorf("messages = %+v, want one that the hotswap was skipped", second)
		}
	})

	// cloudformation-deployments.test.ts
	t.Run("passes through deploymentMethod with hotswap to deployStack()", func(t *testing.T) {
		e := newHotEnv(t)
		e.givenHot(t, "")
		dir := hotAssembly(t, map[string]any{"Machine": machineDef(`"new"`)}, nil)
		if _, err := e.deploy(t, inDir(dir), DeployOptions{Method: &HotswapDeployment{Fallback: &ChangeSetDeployment{}}}); err != nil {
			t.Fatal(err)
		}
		attempts := e.rec.WithCode(iohost.ToolkitI5400.ID)
		if len(attempts) != 1 {
			t.Fatalf("I5400 messages = %d, want 1", len(attempts))
		}
		if a := attempts[0].Data.(iohost.HotswapDeploymentAttempt); a.Mode != iohost.HotswapFallBack || a.Stack.StackName != hotStack {
			t.Errorf("I5400 payload = %+v, want the stack in fall-back mode", a)
		}
	})
}

// givenUnresolvable sets up the stack Hot with a deployed nested stack, and returns an assembly in which the nested stack's parameter names no parameter, which can't be evaluated.
func (e *hotEnv) givenUnresolvable(t *testing.T) string {
	t.Helper()
	const nestedTemplate = `{"Parameters": {"P": {"Type": "String"}}, "Resources": {"Handle": {"Type": "AWS::CloudFormation::WaitConditionHandle"}}}`
	nestedID := e.m.CreateStackSync(awsfake.StackSetup{Name: "HotNested", TemplateBody: nestedTemplate})
	nested := func(url string) map[string]any {
		return map[string]any{"Type": "AWS::CloudFormation::Stack", "Properties": map[string]any{"TemplateURL": url, "Parameters": map[string]any{"P": map[string]any{"Ref": "Missing"}}}, "Metadata": map[string]any{"aws:asset:path": "nested.template.json"}}
	}
	deployed, err := json.Marshal(map[string]any{"Resources": map[string]any{"Machine": machineDef(`"old"`), "Nested": nested("https://www.amazoff.com")}}, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	e.m.CreateStackSync(awsfake.StackSetup{Name: hotStack, TemplateBody: string(deployed), PhysicalIDs: map[string]string{"Machine": hotMachineARN, "Nested": nestedID}})
	dir := hotAssembly(t, map[string]any{"Machine": machineDef(`"new"`), "Nested": nested("https://www.amazon.com")}, nil)
	if err := os.WriteFile(filepath.Join(dir, "nested.template.json"), []byte(nestedTemplate), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestDeployHotswapDecisions(t *testing.T) {
	t.Run("the deployment is approved once, before the hotswap, and the fallback isn't approved again (M.1-D5)", func(t *testing.T) {
		e := newHotEnv(t)
		e.givenHot(t, "")
		dir := hotAssembly(t, map[string]any{"Machine": machineDef(`"new"`), "Topic": map[string]any{"Type": "AWS::SNS::Topic"}}, nil)
		if _, err := e.deploy(t, inDir(dir), DeployOptions{Method: &HotswapDeployment{Fallback: &ChangeSetDeployment{}}}); err != nil {
			t.Fatal(err)
		}
		if reqs := e.rec.Requests(); len(reqs) != 1 || reqs[0].Code != iohost.ToolkitI5060.ID {
			t.Fatalf("requests = %+v, want the one approval", reqs)
		}
		msgs := e.rec.Messages()
		approval := slices.IndexFunc(msgs, func(m iohost.Message) bool { return m.Code == iohost.ToolkitI5060.ID })
		attempt := slices.IndexFunc(msgs, func(m iohost.Message) bool { return m.Code == iohost.ToolkitI5400.ID })
		if approval < 0 || attempt < approval {
			t.Errorf("approval at %d, hotswap at %d, want the approval first", approval, attempt)
		}
		if got := e.calls("CreateChangeSet", "ExecuteChangeSet"); !slices.Equal(got, []string{"CreateChangeSet", "ExecuteChangeSet"}) {
			t.Errorf("calls %v, want the fallback's change set executed", got)
		}
		if !e.hasText("Could not perform a hotswap deployment, as the stack Hot contains non-Asset changes") {
			t.Error("no message that the stack can't be hotswapped")
		}
	})
	t.Run("a declined deployment hotswaps nothing (M.1-D5)", func(t *testing.T) {
		e := newHotEnv(t)
		e.givenHot(t, "")
		e.rec.Responses = map[string]any{iohost.ToolkitI5060.ID: false}
		dir := hotAssembly(t, map[string]any{"Machine": machineDef(`"new"`)}, nil)
		_, err := e.deploy(t, inDir(dir), DeployOptions{Method: &HotswapDeployment{}})
		if errorCode(err) != "DeployAborted" {
			t.Errorf("Deploy() error = %v, want DeployAborted", err)
		}
		if got := e.rec.WithCode(iohost.ToolkitI5400.ID); len(got) != 0 {
			t.Errorf("I5400 messages = %d, want none", len(got))
		}
		if got := len(e.f.CallsTo("UpdateResource")); got != 0 {
			t.Errorf("UpdateResource calls = %d, want none", got)
		}
	})
	t.Run("a direct fallback deploys directly, with the fallback's user agent (M.1-D12)", func(t *testing.T) {
		e := newHotEnv(t)
		e.givenHot(t, "")
		dir := hotAssembly(t, map[string]any{"Machine": machineDef(`"new"`), "Topic": map[string]any{"Type": "AWS::SNS::Topic"}}, nil)
		if _, err := e.deploy(t, inDir(dir), DeployOptions{Method: &HotswapDeployment{Fallback: &DirectDeployment{}}}); err != nil {
			t.Fatal(err)
		}
		if got := e.calls("CreateChangeSet", "UpdateStack"); !slices.Equal(got, []string{"UpdateStack"}) {
			t.Errorf("calls %v, want UpdateStack alone", got)
		}
		if all, _ := e.fallbackUserAgent("UpdateStack"); !all {
			t.Errorf("UpdateStack doesn't carry %s", hotFallbackUA)
		}
		if got := len(e.f.CallsTo("UpdateResource")); got != 0 {
			t.Errorf("UpdateResource calls = %d, want none", got)
		}
	})
	t.Run("a change set fallback that isn't executed is left for review", func(t *testing.T) {
		e := newHotEnv(t)
		e.givenHot(t, "")
		dir := hotAssembly(t, map[string]any{"Machine": machineDef(`"new"`), "Topic": map[string]any{"Type": "AWS::SNS::Topic"}}, nil)
		if _, err := e.deploy(t, inDir(dir), DeployOptions{Method: &HotswapDeployment{Fallback: &ChangeSetDeployment{NoExecute: true}}}); err != nil {
			t.Fatal(err)
		}
		// A change set left from before is deleted first, as for any change set deployment.
		if got := e.calls("CreateChangeSet", "ExecuteChangeSet", "DeleteChangeSet"); len(got) == 0 || got[len(got)-1] != "CreateChangeSet" || slices.Contains(got, "ExecuteChangeSet") {
			t.Errorf("calls %v, want the change set created and kept", got)
		}
	})
	t.Run("hotswap-only mode skips what it can't hotswap, and deploys nothing else", func(t *testing.T) {
		e := newHotEnv(t)
		e.givenHot(t, "")
		dir := hotAssembly(t, map[string]any{"Machine": machineDef(`"new"`), "Topic": map[string]any{"Type": "AWS::SNS::Topic"}}, nil)
		res, err := e.deploy(t, inDir(dir), DeployOptions{Method: &HotswapDeployment{}})
		if err != nil {
			t.Fatal(err)
		}
		if got := e.definitionPatch(t); got != "new" {
			t.Errorf("definition = %q, want new", got)
		}
		if got := e.calls("CreateChangeSet", "UpdateStack"); len(got) != 0 {
			t.Errorf("calls %v, want none", got)
		}
		if len(res.Stacks) != 1 || res.Stacks[0].StackName != hotStack {
			t.Errorf("result = %+v, want the stack", res)
		}
	})
	t.Run("a template that can't be resolved falls back", func(t *testing.T) {
		e := newHotEnv(t)
		dir := e.givenUnresolvable(t)
		if _, err := e.deploy(t, inDir(dir), DeployOptions{Method: &HotswapDeployment{Fallback: &ChangeSetDeployment{}}}); err != nil {
			t.Fatal(err)
		}
		if !e.hasText("Could not perform a hotswap deployment, because the CloudFormation template could not be resolved: ") {
			t.Error("no message that the template can't be resolved")
		}
		if got := e.calls("CreateChangeSet", "ExecuteChangeSet"); !slices.Equal(got, []string{"CreateChangeSet", "ExecuteChangeSet"}) {
			t.Errorf("calls %v, want the fallback's change set executed", got)
		}
	})
	t.Run("a template that can't be resolved deploys nothing without a fallback", func(t *testing.T) {
		e := newHotEnv(t)
		dir := e.givenUnresolvable(t)
		res, err := e.deploy(t, inDir(dir), DeployOptions{Method: &HotswapDeployment{}})
		if err != nil {
			t.Fatal(err)
		}
		if !e.hasText("Could not perform a hotswap deployment, because the CloudFormation template could not be resolved: ") {
			t.Error("no message that the template can't be resolved")
		}
		if got := e.calls("CreateChangeSet", "UpdateStack", "UpdateResource"); len(got) != 0 {
			t.Errorf("calls %v, want none", got)
		}
		if len(res.Stacks) != 1 || !e.hasText(hotStack+" (no changes)") {
			t.Errorf("result = %+v, want the stack, a no-op", res)
		}
	})
	for _, fallback := range []HotswapFallback{&ChangeSetDeployment{}, nil} {
		name := "a cancellation while evaluating fails the stack, starts no fallback and writes no cache, with a fallback"
		if fallback == nil {
			name = "a cancellation while evaluating fails the stack and writes no cache, without a fallback"
		}
		t.Run(name, func(t *testing.T) {
			e := newHotEnv(t)
			resources := func(value string) map[string]any {
				return map[string]any{"Bucket": map[string]any{"Type": "AWS::S3::Bucket"}, "Machine": machineDef(`{"Fn::Join": ["", ["` + value + `", {"Fn::GetAtt": ["Bucket", "UnknownAttribute"]}]]}`)}
			}
			deployed, err := json.Marshal(map[string]any{"Resources": resources("old")}, json.Deterministic(true))
			if err != nil {
				t.Fatal(err)
			}
			e.m.CreateStackSync(awsfake.StackSetup{Name: hotStack, TemplateBody: string(deployed), PhysicalIDs: map[string]string{"Machine": hotMachineARN, "Bucket": "my-bucket"}})
			dir := hotAssembly(t, resources("new"), nil)
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				e.f.Handle("GetResource", func(awsfake.Call) awsfake.Response {
					cancel()
					return awsfake.Response{Status: 400, Body: `{"__type": "ResourceNotFoundException", "Message": "Resource not found"}`}
				})
				_, err = e.tk.Deploy(ctx, inDir(dir)(t), DeployOptions{Method: &HotswapDeployment{Fallback: fallback}})
			})
			if !errors.Is(err, context.Canceled) {
				t.Errorf("Deploy() error = %v, want the cancellation", err)
			}
			if e.hasText("Falling back") || e.hasText("Could not perform a hotswap deployment") {
				t.Error("the cancellation was taken for a stack that can't be hotswapped")
			}
			if got := e.calls("CreateChangeSet", "UpdateStack", "UpdateResource"); len(got) != 0 {
				t.Errorf("calls %v, want none", got)
			}
			if cacheOf(dir) != nil {
				t.Error("the cache was written")
			}
		})
	}
	t.Run("a deployment after a hotswap is reverted keeps the cache when its change set is empty, so the next one isn't skipped (G.6-D5)", func(t *testing.T) {
		e := newHotEnv(t)
		e.givenHot(t, "")
		reverted := hotAssembly(t, map[string]any{"Machine": machineDef(`"old"`)}, nil)
		// T1 is hotswapped, and the cache holds it.
		hotswapped := hotAssembly(t, map[string]any{"Machine": machineDef(`"new"`)}, nil)
		if _, err := e.deploy(t, inDir(hotswapped), DeployOptions{Method: &HotswapDeployment{}}); err != nil {
			t.Fatal(err)
		}
		// The CLI and this toolkit share the assembly directory, so the reverted app, T0, is synthesized where the cache is.
		if err := os.Rename(filepath.Join(hotswapped, ".hotswap-cache"), filepath.Join(reverted, ".hotswap-cache")); err != nil {
			t.Fatal(err)
		}
		if cacheOf(reverted) == nil {
			t.Fatal("no cache after the hotswap")
		}
		// T0 is CloudFormation's template, so only the cache stops the skip; the change set is empty.
		e.from = len(e.f.Calls())
		if _, err := e.deploy(t, inDir(reverted), DeployOptions{}); err != nil {
			t.Fatal(err)
		}
		if got := e.calls("CreateChangeSet", "ExecuteChangeSet"); !slices.Equal(got, []string{"CreateChangeSet"}) {
			t.Errorf("calls %v, want an empty change set, not executed", got)
		}
		// The resources are still as the hotswap left them, at T1, so the cache is kept, and the next deployment isn't skipped either.
		if cacheOf(reverted) == nil {
			t.Error("the cache was deleted")
		}
		e.from = len(e.f.Calls())
		if _, err := e.deploy(t, inDir(reverted), DeployOptions{}); err != nil {
			t.Fatal(err)
		}
		if got := e.calls("CreateChangeSet", "ExecuteChangeSet"); !slices.Equal(got, []string{"CreateChangeSet"}) {
			t.Errorf("calls %v, want another empty change set, not a skip", got)
		}
	})
	t.Run("an executed change set deletes the cache of a stack in a stage, in its nested assembly's directory", func(t *testing.T) {
		e := newHotEnv(t)
		outdir := t.TempDir()
		cache := filepath.Join(outdir, "assembly-Stage", ".hotswap-cache", "Stage-StackInStage.11111_eu-west-3.json")
		if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cache, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		// The fixture's stack in the stage has no resources, so it is given one, to be deployed.
		src := func(t *testing.T) Source {
			dir := fixtures.CloudAssembly(t, "stack-with-stage")
			stripTemplateAssets(t, dir)
			if err := editJSON(filepath.Join(dir, "assembly-Stage", "StageStackInStage42D6D8D8.template.json"), func(m map[string]any) { m["Resources"] = handles("Handle") }); err != nil {
				t.Fatal(err)
			}
			return FromAssemblyBuilder(func(_ context.Context, p BuilderProps) (string, error) {
				return p.Outdir, os.CopyFS(p.Outdir, os.DirFS(dir))
			}, AssemblyBuilderOptions{Outdir: outdir, DisableDefaultEnvironment: true})
		}
		if _, err := e.deploy(t, src, DeployOptions{Stacks: patterns("Stage/StackInStage")}); err != nil {
			t.Fatal(err)
		}
		if got := e.calls("ExecuteChangeSet"); len(got) != 1 {
			t.Fatalf("calls %v, want the change set executed", got)
		}
		if _, err := os.Stat(cache); !os.IsNotExist(err) {
			t.Errorf("cache stat: %v, want it deleted", err)
		}
	})
	t.Run("a failed update fails the stack, and doesn't fall back (M.1-D6)", func(t *testing.T) {
		e := newHotEnv(t)
		e.givenHot(t, "")
		e.cc.FailNextUpdate("NotStabilized", "it fell over")
		dir := hotAssembly(t, map[string]any{"Machine": machineDef(`"new"`)}, nil)
		_, err := e.deploy(t, inDir(dir), DeployOptions{Method: &HotswapDeployment{Fallback: &ChangeSetDeployment{}}})
		if errorCode(err) != "HotswapFailed" || !strings.HasPrefix(err.Error(), "Hot failed: [cloudcontrol] Failed to update "+hotMachineARN+" ("+hotMachine+")") {
			t.Errorf("Deploy() error = %v, want the stack failed with HotswapFailed", err)
		}
		if got := e.calls("CreateChangeSet"); len(got) != 0 {
			t.Errorf("calls %v, want no fallback", got)
		}
		if cacheOf(dir) != nil {
			t.Error("the cache was written")
		}
	})
}

func TestDeployHotswapLambda(t *testing.T) {
	t.Run("a Lambda function's code asset is published and then hotswapped", func(t *testing.T) {
		e := newHotEnv(t)
		e.f.On("UpdateFunctionCode", `{}`)
		e.f.On("GetFunction", `{"Configuration": {"LastUpdateStatus": "Successful"}}`)
		// The function was last deployed with other code; the model doesn't read a template from its URL, so the deployed stack is set up as it would be.
		const function = "Function1904AA941"
		template := fixtures.ReadFile(t, "stack-with-asset/cdk.out/Stack1.template.json")
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: strings.Replace(string(template), stack1Code+".zip", "old.zip", 1), PhysicalIDs: map[string]string{function: "Stack1-Function1-abc"}})
		if _, err := e.deploy(t, fixture("stack-with-asset"), DeployOptions{Method: &HotswapDeployment{}}); err != nil {
			t.Fatal(err)
		}
		calls := e.f.CallsTo("UpdateFunctionCode")
		if len(calls) != 1 {
			t.Fatalf("UpdateFunctionCode calls = %d, want 1", len(calls))
		}
		awsfake.WantParams(t, calls[0], map[string]string{"FunctionName": "Stack1-Function1-abc"})
		var in struct{ S3Bucket, S3Key string }
		if err := json.Unmarshal([]byte(calls[0].Body), &in); err != nil {
			t.Fatal(err)
		}
		if in.S3Bucket != "cdk-hnb659fds-assets-11111-eu-west-3" || in.S3Key != stack1Code+".zip" {
			t.Errorf("UpdateFunctionCode code = %+v, want the published asset", in)
		}
		if !slices.Contains(e.uploaded(), stack1Code+".zip") {
			t.Errorf("uploaded %q, want the code asset", e.uploaded())
		}
		if !e.hasText("hotswapped!") {
			t.Error("no message says the function was hotswapped")
		}
	})
}

func TestDeployHotswapECS(t *testing.T) {
	// taskDef is the stack Hot's task definition with the image, and a service that refers to it.
	taskDef := func(image string) map[string]any {
		return map[string]any{
			"TaskDef": map[string]any{"Type": "AWS::ECS::TaskDefinition", "Properties": map[string]any{"Family": "my-task-def", "ContainerDefinitions": []any{map[string]any{"Image": image}}}},
			"Service": map[string]any{"Type": "AWS::ECS::Service", "Properties": map[string]any{"TaskDefinition": map[string]any{"Ref": "TaskDef"}}},
		}
	}
	t.Run("hotswap property overrides", func(t *testing.T) {
		e := newHotEnv(t)
		dir := hotAssembly(t, taskDef("image2"), nil)
		deployed, err := os.ReadFile(filepath.Join(dir, hotStack+".template.json"))
		if err != nil {
			t.Fatal(err)
		}
		const serviceARN = "arn:aws:ecs:eu-west-3:11111:service/my-cluster/my-service"
		e.m.CreateStackSync(awsfake.StackSetup{Name: hotStack, TemplateBody: strings.Replace(string(deployed), "image2", "image1", 1), PhysicalIDs: map[string]string{"Service": serviceARN}})
		e.f.On("RegisterTaskDefinition", `{"taskDefinition": {"taskDefinitionArn": "arn:aws:ecs:eu-west-3:11111:task-definition/my-task-def:3"}}`)
		e.f.On("UpdateService", `{"service": {"clusterArn": "arn:aws:ecs:eu-west-3:11111:cluster/my-cluster"}}`)
		e.f.On("DescribeServices", `{"services": [{"deployments": [{}]}]}`)
		if _, err := e.deploy(t, inDir(dir), DeployOptions{Method: &HotswapDeployment{ECS: ECSHotswapProperties{MaximumHealthyPercent: 100, MinimumHealthyPercent: 0}}}); err != nil {
			t.Fatal(err)
		}
		calls := e.f.CallsTo("UpdateService")
		if len(calls) != 1 {
			t.Fatalf("UpdateService calls = %d, want 1", len(calls))
		}
		var in struct {
			DeploymentConfiguration struct{ MinimumHealthyPercent, MaximumPercent *int }
			ForceNewDeployment      bool
		}
		if err := json.Unmarshal([]byte(calls[0].Body), &in, json.MatchCaseInsensitiveNames(true)); err != nil {
			t.Fatal(err)
		}
		if c := in.DeploymentConfiguration; c.MinimumHealthyPercent == nil || *c.MinimumHealthyPercent != 0 || c.MaximumPercent == nil || *c.MaximumPercent != 100 || !in.ForceNewDeployment {
			t.Errorf("UpdateService = %s, want minimum 0, maximum 100 and a forced new deployment", calls[0].Body)
		}
		if !e.hasText("Deployment time:") {
			t.Error("no message gives the deployment time")
		}
	})
	for _, c := range []struct {
		name string
		ecs  ECSHotswapProperties
		code string
	}{
		{"a negative minimum healthy percent is refused", ECSHotswapProperties{MinimumHealthyPercent: -1}, "InvalidEcsMinHealthyPercent"},
		{"a negative maximum healthy percent is refused", ECSHotswapProperties{MaximumHealthyPercent: -1}, "InvalidEcsMaxHealthyPercent"},
		{"a negative stabilization timeout is refused", ECSHotswapProperties{StabilizationTimeout: -time.Second}, "InvalidEcsStabilizationTimeout"},
	} {
		t.Run(c.name+", before the app is synthesized", func(t *testing.T) {
			e := newHotEnv(t)
			src := &producedSource{}
			_, err := e.deploy(t, func(*testing.T) Source { return src }, DeployOptions{Method: &HotswapDeployment{ECS: c.ecs}})
			if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Code != c.code {
				t.Errorf("Deploy() error = %v, want Code %s", err, c.code)
			}
			if src.produced {
				t.Error("the app was synthesized")
			}
			if n := len(e.f.Calls()); n != 0 {
				t.Errorf("%d calls, want none", n)
			}
		})
	}
}

// producedSource records whether it was asked for its assembly, and has none.
type producedSource struct{ produced bool }

func (s *producedSource) produce(context.Context, services) (*Assembly, error) {
	s.produced = true
	return nil, errors.New("no assembly")
}
