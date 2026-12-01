// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package hotswap

import (
	"context"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/deploy"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The harness of upstream's hotswap-test-setup.ts: a deployed stack in awsfake's CloudFormation model, its resources as ListStackResources lists them, set by each test as upstream's pushStackResourceSummaries sets them, Cloud Control's requests in awsfake's model, the services' calls answered as upstream's mock clients answer them, and the stack to deploy in an assembly written by hand.

// stackName is upstream's STACK_NAME.
const stackName = "withouterrors"

// The environment of upstream's mock SDK provider: its account and region, and the partition its STS mock returns.
var testEnv = cloudassembly.Environment{Name: "aws://123456789012/here", Account: "123456789012", Region: "here"}

const testPartition = "swa"

// modes are the two modes upstream's describe.each runs most tests in.
var modes = []iohost.HotswapMode{iohost.HotswapFallBack, iohost.HotswapOnly}

type env struct {
	f   *awsfake.Server
	m   *awsfake.CloudFormation
	cc  *awsfake.CloudControl
	rec *toolkittest.Recorder

	mu        sync.Mutex
	summaries map[string][]types.StackResourceSummary // by stack name
}

// run runs test in a synctest bubble, with an env made outside it, as the fake's server must be.
func run(t *testing.T, name string, test func(t *testing.T, e *env)) {
	t.Run(name, func(t *testing.T) {
		f := awsfake.New(t)
		e := &env{f: f, m: awsfake.NewCloudFormation(f, awsfake.CloudFormationOptions{}), cc: awsfake.NewCloudControl(f, 0), rec: &toolkittest.Recorder{}, summaries: map[string][]types.StackResourceSummary{}}
		f.Handle("ListStackResources", e.listStackResources)
		e.serviceDefaults()
		synctest.Test(t, func(t *testing.T) { test(t, e) })
	})
}

// runModes runs test once in each mode, as upstream's describe.each does.
func runModes(t *testing.T, name string, test func(t *testing.T, e *env, mode iohost.HotswapMode)) {
	for _, mode := range modes {
		run(t, string(mode)+" mode: "+name, func(t *testing.T, e *env) { test(t, e, mode) })
	}
}

// listStackResources answers with the summaries a test set for the stack, as upstream's mock does.
func (e *env) listStackResources(c awsfake.Call) awsfake.Response {
	e.mu.Lock()
	defer e.mu.Unlock()
	return awsfake.Response{Status: 200, Body: awsfake.QueryResponse("ListStackResources", &cloudformation.ListStackResourcesOutput{StackResourceSummaries: e.summaries[c.Params.Get("StackName")]})}
}

// summary is upstream's stackSummaryOf.
func summary(logicalID, resourceType, physicalID string) types.StackResourceSummary {
	return types.StackResourceSummary{LogicalResourceId: aws.String(logicalID), ResourceType: aws.String(resourceType), PhysicalResourceId: aws.String(physicalID), ResourceStatus: types.ResourceStatusCreateComplete}
}

// resources adds summaries to the stack's resources: upstream's pushStackResourceSummaries and pushNestedStackResourceSummaries.
func (e *env) resources(stack string, summaries ...types.StackResourceSummary) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.summaries[stack] = append(e.summaries[stack], summaries...)
}

// deployed sets up the deployed stack named name with template: upstream's setCurrentCfnStackTemplate and addTemplateToCloudFormationLookupMock.
func (e *env) deployed(name, template string) {
	e.m.CreateStackSync(awsfake.StackSetup{Name: name, TemplateBody: template})
}

// artifact writes an assembly of the stack named name, whose template is template, beside the files, by path, such as nested stacks' templates, and returns the stack.
func artifact(t *testing.T, name, template string, files map[string]string) *cloudassembly.Stack {
	t.Helper()
	dir := t.TempDir()
	write := func(path, content string) {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(name+".template.json", template)
	for path, content := range files {
		write(path, content)
	}
	write("manifest.json", `{"version": "54.0.0", "artifacts": {"`+name+`": {"type": "aws:cloudformation:stack", "environment": "aws://123456789012/here", "properties": {"templateFile": "`+name+`.template.json"}}}}`)
	a, err := cloudassembly.Load(dir, cloudassembly.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return a.Stacks()[0]
}

// try attempts a hotswap deployment of stack: upstream's tryHotswapDeployment of its mock SDK provider.
// The deployed stack is the model's, an empty one named as the stack when the test set none.
func (e *env) try(t *testing.T, mode iohost.HotswapMode, stack *cloudassembly.Stack, params map[string]string) (*deploy.Deployed, error) {
	t.Helper()
	return e.tryContext(t.Context(), t, mode, stack, params)
}

func (e *env) tryContext(ctx context.Context, t *testing.T, mode iohost.HotswapMode, stack *cloudassembly.Stack, params map[string]string) (*deploy.Deployed, error) {
	t.Helper()
	cfg := e.f.ConfigFor(testEnv.Region)
	cfn := cloudformation.NewFromConfig(cfg)
	if s, err := cfnstack.Lookup(ctx, cfn, stack.StackName, false); err != nil || !s.Exists() {
		e.deployed(stack.StackName, `{}`)
	}
	deployed, err := cfnstack.Lookup(ctx, cfn, stack.StackName, false)
	if err != nil {
		t.Fatal(err)
	}
	template, err := cfntemplate.ReadTemplateFile(stack.TemplatePath())
	if err != nil {
		t.Fatal(err)
	}
	return Try(ctx, Options{
		IO:          iohelper.New(e.rec, iohost.ActionDeploy),
		Stack:       stack,
		Template:    template,
		Environment: testEnv,
		Credentials: e.credentials,
		Deployed:    deployed,
		Parameters:  params,
		Mode:        mode,
	})
}

// credentials returns the fake's configuration, and the partition of upstream's STS mock.
func (e *env) credentials(context.Context) (aws.Config, string, error) {
	return e.f.ConfigFor(testEnv.Region), testPartition, nil
}

// update is a Cloud Control UpdateResource request.
type update struct {
	TypeName, Identifier, PatchDocument string
}

// updates returns the UpdateResource requests sent.
func (e *env) updates(t *testing.T) []update {
	t.Helper()
	var out []update
	for _, c := range e.f.CallsTo("UpdateResource") {
		var u update
		if err := json.Unmarshal([]byte(c.Body), &u); err != nil {
			t.Fatal(err)
		}
		out = append(out, u)
	}
	return out
}

// wantUpdate checks that the one UpdateResource request sent was want.
func (e *env) wantUpdate(t *testing.T, want update) {
	t.Helper()
	got := e.updates(t)
	if len(got) != 1 || got[0] != want {
		t.Errorf("UpdateResource requests = %+v, want %+v", got, want)
	}
}

// wantNoUpdate checks that no UpdateResource request was sent.
func (e *env) wantNoUpdate(t *testing.T) {
	t.Helper()
	if got := e.updates(t); len(got) != 0 {
		t.Errorf("UpdateResource requests = %+v, want none", got)
	}
}

// wantResult checks a hotswap's result: nil, for fall-back mode with a change it can't hotswap, or a result that is a no-op or not.
func wantResult(t *testing.T, res *deploy.Deployed, err error, wantNil, noOp bool) {
	t.Helper()
	if err != nil {
		t.Fatalf("Try() error = %v", err)
	}
	switch {
	case wantNil && res != nil:
		t.Errorf("Try() = %+v, want nil", res)
	case !wantNil && res == nil:
		t.Error("Try() = nil, want a result")
	case !wantNil && res.NoOp != noOp:
		t.Errorf("Try() no-op = %t, want %t", res.NoOp, noOp)
	}
}

// wantSkipped checks the result of a change that can't be hotswapped: nil in fall-back mode, and a no-op in hotswap-only mode.
func wantSkipped(t *testing.T, mode iohost.HotswapMode, res *deploy.Deployed, err error) {
	t.Helper()
	wantResult(t, res, err, mode == iohost.HotswapFallBack, true)
}

// patch writes a JSON patch as JSON.stringify writes it.
func patch(ops ...string) string {
	return "[" + strings.Join(ops, ",") + "]"
}

// messages returns the text of the messages with code, or of the messages without one when code is empty.
func (e *env) messages(code string) []string {
	var out []string
	for _, m := range e.rec.Messages() {
		if m.Code == code {
			out = append(out, m.Text)
		}
	}
	return out
}
