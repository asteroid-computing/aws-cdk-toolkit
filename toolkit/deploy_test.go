// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/deploy"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The tests of upstream's actions/deploy.test.ts that need no asset publishing, and the facade tests of api/deployments/cloudformation-deployments.test.ts that K.3 lists, against L.1's CloudFormation and STS models rather than mocks of Deployments, then tests of K.3's decisions and of the rules G.6, G.10 and G.11 left to the action.
// Every stack in the fixture corpus publishes its own template as an asset, so these tests mostly deploy the fixtures with their template assets stripped, as a synthesizer that passes templates inline would write them, or assemblies written by hand, so that they are about the deployment alone; deployassets_test.go tests the deployments that publish (K.7).

// deployEnv is newDestroyEnv's toolkit and models, with the bootstrap version parameter at 23, which deploying the fixtures and rolling back need, and the staging bucket of withStaging.
type deployEnv struct {
	*destroyEnv
	from int // the calls before this index are left out of calls
}

func newDeployEnv(t *testing.T) *deployEnv {
	t.Helper()
	e := &deployEnv{destroyEnv: newDestroyEnv(t)}
	e.withStaging()
	e.f.On("GetParameter", `{"Parameter":{"Name":"/cdk-bootstrap/hnb659fds/version","Value":"23"}}`)
	return e
}

// deploy deploys src in a synctest bubble.
func (e *deployEnv) deploy(t *testing.T, src func(t *testing.T) Source, opts DeployOptions) (*DeployResult, error) {
	t.Helper()
	var res *DeployResult
	var err error
	synctest.Test(t, func(t *testing.T) {
		res, err = e.tk.Deploy(t.Context(), src(t), opts)
	})
	return res, err
}

// stripped returns a source of the named fixture with its stacks' template assets removed.
func stripped(name string) func(t *testing.T) Source {
	return func(t *testing.T) Source {
		return strippedSource(t, name, "")
	}
}

// fixture returns a source of the named fixture as it is.
func fixture(name string) func(t *testing.T) Source {
	return func(t *testing.T) Source {
		return fixtureSource(t, name, "")
	}
}

// inDir returns a source of the assembly in dir.
func inDir(dir string) func(t *testing.T) Source {
	return func(*testing.T) Source {
		return FromAssemblyDirectory(dir, AssemblyDirectoryOptions{})
	}
}

// strippedSource returns a source that synthesizes the named fixture into outdir, or a temporary directory when outdir is empty, with its stacks' template assets removed: no stackTemplateAssetObjectUrl, and no file asset for a stack's template in its asset manifest.
func strippedSource(t *testing.T, name, outdir string) Source {
	t.Helper()
	dir := fixtures.CloudAssembly(t, name)
	stripTemplateAssets(t, dir)
	return FromAssemblyBuilder(func(_ context.Context, p BuilderProps) (string, error) {
		return p.Outdir, os.CopyFS(p.Outdir, os.DirFS(dir))
	}, AssemblyBuilderOptions{Outdir: outdir, DisableDefaultEnvironment: true})
}

// stripTemplateAssets removes the template assets of the stacks of the assembly in dir, as strippedSource describes.
func stripTemplateAssets(t *testing.T, dir string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		switch {
		case d.Name() == "manifest.json":
			return editJSON(path, func(m map[string]any) {
				artifacts, _ := m["artifacts"].(map[string]any)
				for _, a := range artifacts {
					if props, ok := a.(map[string]any)["properties"].(map[string]any); ok {
						delete(props, "stackTemplateAssetObjectUrl")
					}
				}
			})
		case strings.HasSuffix(d.Name(), ".assets.json"):
			return editJSON(path, func(m map[string]any) {
				files, _ := m["files"].(map[string]any)
				for id, f := range files {
					source, _ := f.(map[string]any)["source"].(map[string]any)
					if p, _ := source["path"].(string); strings.HasSuffix(p, ".template.json") && !strings.HasSuffix(p, ".nested.template.json") {
						delete(files, id)
					}
				}
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func editJSON(path string, edit func(map[string]any)) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	edit(m)
	if b, err = json.Marshal(m, json.Deterministic(true)); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// handStack is a stack of an assembly written by hand: environment-agnostic, with no roles and no assets.
type handStack struct {
	id        string
	name      string // the stack name; empty means id
	resources map[string]any
	outputs   map[string]any
	deps      []string
	props     map[string]any // further properties of the artifact
	metadata  map[string]any // the artifact's metadata, by construct path
}

// writeAssembly writes an assembly of the stacks to a new directory and returns it.
func writeAssembly(t *testing.T, stacks ...handStack) string {
	t.Helper()
	dir := t.TempDir()
	artifacts := map[string]any{}
	for _, s := range stacks {
		template := map[string]any{"Resources": s.resources}
		if s.outputs != nil {
			template["Outputs"] = s.outputs
		}
		b, err := json.Marshal(template, json.Deterministic(true))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, s.id+".template.json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
		props := map[string]any{"templateFile": s.id + ".template.json"}
		if s.name != "" {
			props["stackName"] = s.name
		}
		for k, v := range s.props {
			props[k] = v
		}
		a := map[string]any{"type": "aws:cloudformation:stack", "environment": "aws://unknown-account/unknown-region", "properties": props}
		if s.deps != nil {
			a["dependencies"] = s.deps
		}
		if s.metadata != nil {
			a["metadata"] = s.metadata
		}
		artifacts[s.id] = a
	}
	b, err := json.Marshal(map[string]any{"version": "54.0.0", "artifacts": artifacts}, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// handles returns resources of one wait condition handle for each name.
func handles(names ...string) map[string]any {
	r := map[string]any{}
	for _, n := range names {
		r[n] = map[string]any{"Type": "AWS::CloudFormation::WaitConditionHandle"}
	}
	return r
}

// roleWith returns a source of stack-with-role, its template assets removed, with resource added to Stack1's template as logical ID id.
func roleWith(id string, resource map[string]any) func(t *testing.T) Source {
	return func(t *testing.T) Source {
		dir := fixtures.CloudAssembly(t, "stack-with-role")
		stripTemplateAssets(t, dir)
		mustEditJSON(t, filepath.Join(dir, "Stack1.template.json"), func(m map[string]any) {
			m["Resources"].(map[string]any)[id] = resource
		})
		return inDir(dir)(t)
	}
}

// pausedAfterFailedUpdate sets up Stack1, holding the resource Before, and updates it to stack-with-role with a resource that fails, with rollback disabled, so that it is paused in UPDATE_FAILED with the failed update's template, and rolls back to the one before.
func pausedAfterFailedUpdate(t *testing.T, e *deployEnv) {
	t.Helper()
	e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: `{"Resources": {"Before": {"Type": "AWS::CloudFormation::WaitConditionHandle"}}}`})
	failing := roleWith("Failing", map[string]any{"Type": "Test::Resource::Type", "Properties": map[string]any{"Fail": true}})
	if _, err := e.deploy(t, failing, DeployOptions{Rollback: RollbackDisabled}); err == nil {
		t.Fatal("the failing update succeeded")
	}
	if st, _ := e.m.Stack("Stack1"); st.Status != "UPDATE_FAILED" {
		t.Fatalf("stack is %s, want UPDATE_FAILED", st.Status)
	}
}

// paused sets up a stack named name paused in status, with a template other than any fixture's.
func (e *deployEnv) paused(name, status string) {
	e.m.CreateStackSync(awsfake.StackSetup{Name: name, Status: status, TemplateBody: `{"Resources": {"Old": {"Type": "Test::Resource::Type"}}}`})
}

// calls returns the names of the operations called, in order, among ops.
func (e *deployEnv) calls(ops ...string) []string {
	var out []string
	for _, c := range e.f.Calls()[e.from:] {
		if slices.Contains(ops, c.Op) {
			out = append(out, c.Op)
		}
	}
	return out
}

// withOutputs makes each stack's executed change set leave it with outputs, which the model doesn't compute from templates.
func (e *deployEnv) withOutputs(outputs map[string]map[string]string) {
	e.f.Handle("ExecuteChangeSet", func(c awsfake.Call) awsfake.Response {
		r := e.m.Serve(c)
		name := stackNameOf(c.Params.Get("StackName"))
		e.m.EditStack(name, func(st *awsfake.FakeStack) {
			st.Outputs = nil
			for k, v := range outputs[name] {
				st.Outputs = append(st.Outputs, types.Output{OutputKey: aws.String(k), OutputValue: aws.String(v)})
			}
		})
		return r
	})
}

// withEvent adds a resource event to the stack when its change set is executed.
func (e *deployEnv) withEvent(event types.StackEvent) {
	e.f.Handle("ExecuteChangeSet", func(c awsfake.Call) awsfake.Response {
		r := e.m.Serve(c)
		name := stackNameOf(c.Params.Get("StackName"))
		e.m.EditStack(name, func(st *awsfake.FakeStack) {
			ev := event
			ev.StackId, ev.StackName, ev.EventId, ev.Timestamp = aws.String(st.ID), aws.String(st.Name), aws.String("injected-"+aws.ToString(ev.LogicalResourceId)), aws.Time(time.Now())
			st.Events = slices.Insert(st.Events, 0, ev)
		})
		return r
	})
}

// stackNameOf returns the stack a StackName parameter names, by name or ARN.
func stackNameOf(nameOrARN string) string {
	if _, rest, ok := strings.Cut(nameOrARN, ":stack/"); ok {
		name, _, _ := strings.Cut(rest, "/")
		return name
	}
	return nameOrARN
}

func successfulDeployment(t *testing.T, rec *toolkittest.Recorder) {
	t.Helper()
	for _, m := range rec.WithCode(iohost.ToolkitI5000.ID) {
		if m.Action == iohost.ActionDeploy && m.Level == iohost.LevelInfo && strings.Contains(m.Text, "Deployment time:") {
			return
		}
	}
	t.Errorf("messages = %+v, want CDK_TOOLKIT_I5000 with the deployment time", rec.Messages())
}

// findError returns the first *cdkerr.Error in err's tree that match accepts, or nil.
func findError(err error, match func(*cdkerr.Error) bool) *cdkerr.Error {
	if ce, ok := err.(*cdkerr.Error); ok && match(ce) {
		return ce
	}
	switch u := err.(type) {
	case interface{ Unwrap() error }:
		if next := u.Unwrap(); next != nil {
			return findError(next, match)
		}
	case interface{ Unwrap() []error }:
		for _, next := range u.Unwrap() {
			if ce := findError(next, match); ce != nil {
				return ce
			}
		}
	}
	return nil
}

func errorCode(err error) string {
	if ce, ok := errors.AsType[*cdkerr.Error](err); ok {
		return ce.Code
	}
	return ""
}

func TestDeployUpstream(t *testing.T) {
	t.Run("deploy from builder", func(t *testing.T) {
		e := newDeployEnv(t)
		if _, err := e.deploy(t, stripped("two-empty-stacks"), DeployOptions{}); err != nil {
			t.Fatal(err)
		}
		successfulDeployment(t, e.rec)
	})
	t.Run("emits resource counters", func(t *testing.T) {
		e := newDeployEnv(t)
		if _, err := e.deploy(t, stripped("two-empty-stacks"), DeployOptions{}); err != nil {
			t.Fatal(err)
		}
		msgs := e.rec.WithCode(iohost.ToolkitI5001.ID)
		if len(msgs) != 2 {
			t.Fatalf("CDK_TOOLKIT_I5001 messages = %+v, want one per stack", msgs)
		}
		for _, m := range msgs {
			if d, ok := iohost.ToolkitI5001.Data(m); !ok || d.Counters["resources"] != 1 || !strings.Contains(m.Text, "Total time:") {
				t.Errorf("CDK_TOOLKIT_I5001 = %+v, want the resources counter and the total time", m)
			}
		}
	})
	t.Run("two-phase deploy with change-set approval/calls deployStack with execute:false then execute-change-set", func(t *testing.T) {
		e := newDeployEnv(t)
		if _, err := e.deploy(t, stripped("stack-with-bucket"), DeployOptions{Method: &ChangeSetDeployment{}}); err != nil {
			t.Fatal(err)
		}
		if got := e.calls("CreateChangeSet", "ExecuteChangeSet"); !slices.Equal(got, []string{"CreateChangeSet", "ExecuteChangeSet"}) {
			t.Fatalf("calls %v, want one change set created, then executed", got)
		}
		created := e.f.CallsTo("CreateChangeSet")[0]
		executed := e.f.CallsTo("ExecuteChangeSet")[0]
		if name := executed.Params.Get("ChangeSetName"); !strings.HasPrefix(name, "arn:") || created.Params.Get("ChangeSetName") != "cdk-deploy-change-set" {
			t.Errorf("executed %q, want the change set created, cdk-deploy-change-set, by its ARN", name)
		}
	})
	t.Run("two-phase deploy with change-set approval/uses template-only diff with method=direct", func(t *testing.T) {
		e := newDeployEnv(t)
		if _, err := e.deploy(t, stripped("stack-with-bucket"), DeployOptions{Method: &DirectDeployment{}}); err != nil {
			t.Fatal(err)
		}
		if got := e.calls("CreateChangeSet", "CreateStack", "UpdateStack"); !slices.Equal(got, []string{"CreateStack"}) {
			t.Errorf("calls %v, want only CreateStack", got)
		}
		reqs := e.rec.Requests()
		if len(reqs) != 1 || reqs[0].Code != iohost.ToolkitI5060.ID {
			t.Fatalf("requests %+v, want the approval", reqs)
		}
		if p, ok := iohost.ToolkitI5060.Data(reqs[0].Message); !ok || p.ChangeSet != nil {
			t.Errorf("approval data %#v, want no change set", reqs[0].Data)
		}
	})
	// An empty change set is reached with Force on an unchanged stack, since the skip check skips it otherwise.
	unchanged := func(e *deployEnv, fixture, stack string, outputs ...types.Output) {
		synctest.Test(t, func(t *testing.T) {
			if _, err := e.tk.Deploy(t.Context(), strippedSource(t, fixture, ""), DeployOptions{}); err != nil {
				t.Fatal(err)
			}
		})
		e.m.EditStack(stack, func(st *awsfake.FakeStack) { st.Outputs = outputs })
		e.from = len(e.f.Calls())
	}
	t.Run("two-phase deploy with change-set approval/skips execute when prepare returns noOp", func(t *testing.T) {
		e := newDeployEnv(t)
		unchanged(e, "stack-with-bucket", "Stack1")
		if _, err := e.deploy(t, stripped("stack-with-bucket"), DeployOptions{Method: &ChangeSetDeployment{}, Force: true}); err != nil {
			t.Fatal(err)
		}
		if got := e.calls("CreateChangeSet", "ExecuteChangeSet"); !slices.Equal(got, []string{"CreateChangeSet"}) {
			t.Errorf("calls %v, want a change set created and not executed", got)
		}
	})
	t.Run("two-phase deploy with change-set approval/noOp deploy still prints outputs, deployment time, and stack ARN", func(t *testing.T) {
		e := newDeployEnv(t)
		unchanged(e, "stack-with-bucket", "Stack1", types.Output{OutputKey: aws.String("BucketName"), OutputValue: aws.String("my-bucket")})
		res, err := e.deploy(t, stripped("stack-with-bucket"), DeployOptions{Method: &ChangeSetDeployment{}, Force: true})
		if err != nil {
			t.Fatal(err)
		}
		arn := res.Stacks[0].StackARN
		for code, text := range map[string]string{iohost.ToolkitI5900.ID: "(no changes)", iohost.ToolkitI5901.ID: "Stack1.BucketName = my-bucket"} {
			if !e.hasMessage(code, text) {
				t.Errorf("messages = %+v, want %s with %q", e.rec.Messages(), code, text)
			}
		}
		if !e.hasMessage(iohost.ToolkitI5901.ID, "Stack ARN:\n"+arn) || arn == "" {
			t.Errorf("messages = %+v, want the stack's ARN %q", e.rec.Messages(), arn)
		}
		successfulDeployment(t, e.rec)
	})
	t.Run("two-phase deploy with change-set approval/noOp deploy skips the require-approval prompt", func(t *testing.T) {
		e := newDeployEnv(t)
		unchanged(e, "stack-with-role", "Stack1")
		e.rec = &toolkittest.Recorder{}
		e.tk = e.toolkitWith(t, e.rec)
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{Method: &ChangeSetDeployment{}, Force: true}); err != nil {
			t.Fatal(err)
		}
		if reqs := e.rec.WithCode(iohost.ToolkitI5060.ID); len(reqs) != 0 {
			t.Errorf("requests %+v, want no approval of an empty change set", reqs)
		}
	})
	t.Run("two-phase deploy with change-set approval/non-executing change-set skips deploy loop", func(t *testing.T) {
		e := newDeployEnv(t)
		res, err := e.deploy(t, stripped("stack-with-bucket"), DeployOptions{Method: &ChangeSetDeployment{NoExecute: true}})
		if err != nil {
			t.Fatal(err)
		}
		if got := e.calls("CreateChangeSet", "ExecuteChangeSet", "DeleteChangeSet"); !slices.Equal(got, []string{"CreateChangeSet"}) {
			t.Errorf("calls %v, want a change set created and kept", got)
		}
		st, _ := e.m.Stack("Stack1")
		if len(st.ChangeSets) != 1 || len(res.Stacks) != 1 {
			t.Errorf("change sets %+v, result %+v; want the change set kept, and the stack in the result", st.ChangeSets, res)
		}
		msgs := e.rec.WithCode(iohost.ToolkitI5900.ID)
		if d, ok := iohost.ToolkitI5900.Data(msgs[0]); !ok || d.ChangeSet == nil || d.NoOp {
			t.Errorf("CDK_TOOLKIT_I5900 data = %#v, want the change set", msgs[0].Data)
		}
	})
	t.Run("deployment options/parameters are passed in", func(t *testing.T) {
		e := newDeployEnv(t)
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{Parameters: StackParameters{Values: map[string]string{"my-param": "my-value"}, ReplaceExisting: true}}); err != nil {
			t.Fatal(err)
		}
		awsfake.WantParams(t, e.f.CallsTo("CreateChangeSet")[0], map[string]string{"Parameters.member.1.ParameterKey": "my-param", "Parameters.member.1.ParameterValue": "my-value"})
		successfulDeployment(t, e.rec)
	})
	t.Run("deployment options/express option is passed in", func(t *testing.T) {
		e := newDeployEnv(t)
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{Express: true}); err != nil {
			t.Fatal(err)
		}
		awsfake.WantParams(t, e.f.CallsTo("CreateChangeSet")[0], map[string]string{"DeploymentConfig.Mode": "EXPRESS"})
		successfulDeployment(t, e.rec)
	})
	t.Run("deployment options/stackEventPollingInterval option is passed in", func(t *testing.T) {
		e := newDeployEnv(t)
		reads := e.readsAfter("ExecuteChangeSet")
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{StackEventPollingInterval: 10 * time.Second}); err != nil {
			t.Fatal(err)
		}
		if len(*reads) < 2 || (*reads)[1]-(*reads)[0] != 10*time.Second {
			t.Errorf("status read at %v after the execution, want reads 10s apart", *reads)
		}
		successfulDeployment(t, e.rec)
	})
	stabilizing := types.StackEvent{LogicalResourceId: aws.String("MyBucket"), ResourceType: aws.String("AWS::S3::Bucket"), ResourceStatus: types.ResourceStatusCreateComplete, ResourceStatusReason: aws.String("Resource is stabilizing")}
	t.Run("deployment options/warns about resources still stabilizing in Express Mode", func(t *testing.T) {
		e := newDeployEnv(t)
		e.withEvent(stabilizing)
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{Express: true}); err != nil {
			t.Fatal(err)
		}
		if !e.hasMessage(iohost.ToolkitW5902.ID, "Stack deployed using Express Mode. Resources still stabilizing: MyBucket") {
			t.Errorf("messages = %+v, want the warning", e.rec.Messages())
		}
	})
	t.Run("deployment options/does not warn about stabilizing resources when not in Express Mode", func(t *testing.T) {
		e := newDeployEnv(t)
		e.withEvent(stabilizing)
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{}); err != nil {
			t.Fatal(err)
		}
		if msgs := e.rec.WithCode(iohost.ToolkitW5902.ID); len(msgs) != 0 {
			t.Errorf("messages = %+v, want no warning", msgs)
		}
	})
	t.Run("deployment options/notification arns are passed in", func(t *testing.T) {
		e := newDeployEnv(t)
		arn := "arn:aws:sns:us-east-1:1111111111:resource"
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{NotificationARNs: []string{arn}}); err != nil {
			t.Fatal(err)
		}
		c := e.f.CallsTo("CreateChangeSet")[0]
		awsfake.WantParams(t, c, map[string]string{"NotificationARNs.member.1": arn, "NotificationARNs.member.2": ""})
		successfulDeployment(t, e.rec)
	})
	t.Run("deployment options/notification arns from stack are passed in", func(t *testing.T) {
		e := newDeployEnv(t)
		arn := "arn:aws:sns:us-east-1:222222222222:resource"
		if _, err := e.deploy(t, stripped("stack-with-notification-arns"), DeployOptions{NotificationARNs: []string{arn}}); err != nil {
			t.Fatal(err)
		}
		awsfake.WantParams(t, e.f.CallsTo("CreateChangeSet")[0], map[string]string{
			"NotificationARNs.member.1": arn,
			"NotificationARNs.member.2": "arn:aws:sns:us-east-1:1111111111:resource",
			"NotificationARNs.member.3": "arn:aws:sns:us-east-1:1111111111:other-resource",
		})
		successfulDeployment(t, e.rec)
	})
	t.Run("deployment options/non sns notification arn results in error", func(t *testing.T) {
		e := newDeployEnv(t)
		_, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{NotificationARNs: []string{"arn:aws:sqs:us-east-1:1111111111:resource"}})
		if err == nil || !strings.Contains(err.Error(), "Notification arn arn:aws:sqs:us-east-1:1111111111:resource is not a valid arn for an SNS topic") || errorCode(err) != "InvalidSnsTopicArn" {
			t.Errorf("Deploy() = %v, want InvalidSnsTopicArn", err)
		}
	})
	t.Run("deployment options/a BootstrapError from deployment remains discoverable via the cause chain", func(t *testing.T) {
		e := newDeployEnv(t)
		e.f.On("GetParameter", `{"Parameter":{"Name":"/cdk-bootstrap/hnb659fds/version","Value":"5"}}`)
		_, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{})
		if err == nil || !strings.Contains(err.Error(), "failed:") {
			t.Fatalf("Deploy() = %v, want the stack's failure", err)
		}
		// K.3-D11: the stack's error wraps its cause, so errors.As finds the bootstrap error without walking causes by hand.
		found := findError(err, func(ce *cdkerr.Error) bool { return ce.Kind == cdkerr.KindBootstrap })
		if found == nil || found.Environment == nil || *found.Environment != (cdkerr.Environment{Account: "11111", Region: "eu-west-3"}) || found.Code != "OutdatedBootstrapStack" {
			t.Errorf("Deploy() = %v, want the bootstrap error with its environment among its causes", err)
		}
		if !errors.Is(err, cdkerr.ErrBootstrap) {
			t.Errorf("errors.Is(%v, ErrBootstrap) = false", err)
		}
	})
	t.Run("deployment results/did-deploy-result", func(t *testing.T) {
		e := newDeployEnv(t)
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{}); err != nil {
			t.Fatal(err)
		}
		successfulDeployment(t, e.rec)
	})
	t.Run("deployment results/failpaused-need-rollback-first", func(t *testing.T) {
		e := newDeployEnv(t)
		e.paused("Stack1", "UPDATE_FAILED")
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{}); err != nil {
			t.Fatal(err)
		}
		if got := e.calls("CreateChangeSet", "DeleteChangeSet", "RollbackStack", "ExecuteChangeSet"); !slices.Equal(got, []string{"DeleteChangeSet", "CreateChangeSet", "DeleteChangeSet", "RollbackStack", "DeleteChangeSet", "CreateChangeSet", "ExecuteChangeSet"}) {
			t.Errorf("calls %v, want the change set deleted before the rollback, then a new one created and executed", got)
		}
		st, _ := e.m.Stack("Stack1")
		if st.Status != "UPDATE_COMPLETE" {
			t.Errorf("stack is %s, want UPDATE_COMPLETE", st.Status)
		}
		successfulDeployment(t, e.rec)
	})
	t.Run("deployment results/replacement-requires-rollback", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: `{"Resources": {"Role1ABCC5F0": {"Type": "AWS::IAM::Role"}}}`})
		e.m.OverrideNextChangeSetChanges([]types.Change{replacement("Role1ABCC5F0")})
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{Rollback: RollbackDisabled}); err != nil {
			t.Fatal(err)
		}
		successfulDeployment(t, e.rec)
	})
	t.Run("deploy returns stack information", func(t *testing.T) {
		e := newDeployEnv(t)
		e.withOutputs(map[string]map[string]string{"Stack1": {"OutputKey1": "OutputValue1", "OutputKey2": "OutputValue2"}, "Stack2": {"OutputKey1": "OutputValue1", "OutputKey2": "OutputValue2"}})
		res, err := e.deploy(t, stripped("two-empty-stacks"), DeployOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Stacks) != 2 {
			t.Fatalf("result %+v, want both stacks", res)
		}
		for i, s := range res.Stacks {
			name := []string{"Stack1", "Stack2"}[i]
			st, _ := e.m.Stack(name)
			// K.3-D4: the resolved environment, where upstream's test asserts unknown-account and unknown-region.
			want := DeployedStack{StackName: name, HierarchicalID: name, Environment: cloudassembly.Environment{Name: "aws://11111/eu-west-3", Account: "11111", Region: "eu-west-3"}, StackARN: st.ID, Outputs: map[string]string{"OutputKey1": "OutputValue1", "OutputKey2": "OutputValue2"}}
			if s.StackName != want.StackName || s.HierarchicalID != want.HierarchicalID || s.Environment.Account != want.Environment.Account || s.Environment.Region != want.Environment.Region || s.StackARN != want.StackARN || len(s.Outputs) != 2 || s.Outputs["OutputKey2"] != "OutputValue2" || len(s.DeleteFailures) != 0 {
				t.Errorf("result %d = %+v, want %+v", i, s, want)
			}
		}
	})
	t.Run("deploy contains nested assembly hierarchical id", func(t *testing.T) {
		e := newDeployEnv(t)
		res, err := e.deploy(t, stripped("nested-assembly"), DeployOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Stacks) != 1 || res.Stacks[0].HierarchicalID != "Stage/Stack1" {
			t.Errorf("result %+v, want Stage/Stack1", res)
		}
	})
	t.Run("deploy result includes deleteFailures from the deployment", func(t *testing.T) {
		e := newDeployEnv(t)
		e.given("Stack1", "Stack2")
		e.withEvent(types.StackEvent{LogicalResourceId: aws.String("MyBucket"), PhysicalResourceId: aws.String("my-bucket-12345"), ResourceType: aws.String("AWS::S3::Bucket"), ResourceStatus: types.ResourceStatusDeleteFailed, ResourceStatusReason: aws.String("The bucket is not empty")})
		res, err := e.deploy(t, stripped("two-empty-stacks"), DeployOptions{})
		if err != nil {
			t.Fatal(err)
		}
		want := []iohost.ResourceDeleteFailure{{LogicalResourceID: "MyBucket", PhysicalResourceID: "my-bucket-12345", ResourceType: "AWS::S3::Bucket", Reason: "The bucket is not empty"}}
		for _, s := range res.Stacks {
			if !slices.Equal(s.DeleteFailures, want) {
				t.Errorf("%s's delete failures %+v, want %+v", s.StackName, s.DeleteFailures, want)
			}
		}
		if len(res.Stacks) != 2 {
			t.Errorf("result %+v, want both stacks", res)
		}
	})
	t.Run("action disposes of assembly produced by source", func(t *testing.T) {
		e := newDeployEnv(t)
		outdir := t.TempDir()
		synctest.Test(t, func(t *testing.T) {
			if _, err := e.tk.Deploy(t.Context(), strippedSource(t, "two-empty-stacks", outdir), DeployOptions{}); err != nil {
				t.Fatal(err)
			}
		})
		wantNoLocks(t, outdir)
	})
}

// replacement is a change that replaces the resource logicalID.
func replacement(logicalID string) types.Change {
	return types.Change{Type: types.ChangeTypeResource, ResourceChange: &types.ResourceChange{Action: types.ChangeActionModify, LogicalResourceId: aws.String(logicalID), ResourceType: aws.String("AWS::IAM::Role"), Replacement: types.ReplacementTrue, PolicyAction: types.PolicyActionReplaceAndDelete}}
}

// readsAfter records, for each DescribeStacks call after the first call to op, how long after that call it came.
func (e *deployEnv) readsAfter(op string) *[]time.Duration {
	var mu sync.Mutex
	var at time.Time
	reads := &[]time.Duration{}
	e.f.Handle(op, func(c awsfake.Call) awsfake.Response {
		mu.Lock()
		if at.IsZero() {
			at = time.Now()
		}
		mu.Unlock()
		return e.m.Serve(c)
	})
	e.f.Handle("DescribeStacks", func(c awsfake.Call) awsfake.Response {
		mu.Lock()
		if !at.IsZero() {
			*reads = append(*reads, time.Since(at))
		}
		mu.Unlock()
		return e.m.Serve(c)
	})
	return reads
}

// toolkitWith returns a toolkit like e's whose host is h.
func (e *deployEnv) toolkitWith(t *testing.T, h iohost.Host) *Toolkit {
	t.Helper()
	cfg := e.f.ConfigFor("eu-west-3")
	tk, err := New(Options{Host: h, AWS: AWSOptions{Config: &cfg}})
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

// The facade tests of upstream's api/deployments/cloudformation-deployments.test.ts that K.3 lists, as action tests.
func TestDeployFacadeUpstream(t *testing.T) {
	t.Run("passes through stackEventPollingInterval to deployStack()", func(t *testing.T) {
		e := newDeployEnv(t)
		reads := e.readsAfter("CreateStack")
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{Method: &DirectDeployment{}, StackEventPollingInterval: 10 * time.Second}); err != nil {
			t.Fatal(err)
		}
		if len(*reads) < 2 || (*reads)[1]-(*reads)[0] != 10*time.Second {
			t.Errorf("status read at %v after the creation, want reads 10s apart", *reads)
		}
	})
	t.Run("placeholders are substituted in CloudFormation execution role", func(t *testing.T) {
		e := newDeployEnv(t)
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{}); err != nil {
			t.Fatal(err)
		}
		awsfake.WantParams(t, e.f.CallsTo("CreateChangeSet")[0], map[string]string{"RoleARN": "arn:aws:iam::11111:role/cdk-hnb659fds-cfn-exec-role-11111-eu-west-3"})
	})
	t.Run("role with placeholders is assumed if assumerole is given", func(t *testing.T) {
		e := newDeployEnv(t)
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{}); err != nil {
			t.Fatal(err)
		}
		assumed := e.f.AssumedRoles()
		if len(assumed) == 0 || assumed[0].RoleARN != "arn:aws:iam::11111:role/cdk-hnb659fds-deploy-role-11111-eu-west-3" {
			t.Errorf("assumed %+v, want the deploy role", assumed)
		}
	})
	requiring := func(t *testing.T, ssm string) string {
		props := map[string]any{"requiresBootstrapStackVersion": 99}
		if ssm != "" {
			props["bootstrapStackVersionSsmParameter"] = ssm
		}
		return writeAssembly(t, handStack{id: "boop", resources: handles("Handle"), props: props})
	}
	t.Run("deployment fails if bootstrap stack is missing", func(t *testing.T) {
		e := newDeployEnv(t)
		_, err := e.deploy(t, inDir(requiring(t, "")), DeployOptions{})
		if err == nil || !strings.Contains(err.Error(), "requires a bootstrap stack") {
			t.Errorf("Deploy() = %v, want the missing bootstrap stack", err)
		}
	})
	toolkitStack := func(e *deployEnv, version string) {
		e.m.CreateStackSync(awsfake.StackSetup{Name: "CDKToolkit", Outputs: []types.Output{{OutputKey: aws.String("BucketName"), OutputValue: aws.String("BUCKET_NAME")}, {OutputKey: aws.String("BucketDomainName"), OutputValue: aws.String("BUCKET_ENDPOINT")}, {OutputKey: aws.String("BootstrapVersion"), OutputValue: aws.String(version)}}})
	}
	t.Run("deployment fails if bootstrap stack is too old", func(t *testing.T) {
		e := newDeployEnv(t)
		toolkitStack(e, "5")
		_, err := e.deploy(t, inDir(requiring(t, "")), DeployOptions{})
		if err == nil || !strings.Contains(err.Error(), "requires bootstrap stack version '99', found '5'") {
			t.Errorf("Deploy() = %v, want the old bootstrap stack", err)
		}
	})
	t.Run("bootstrap version failure keeps the BootstrapError as cause", func(t *testing.T) {
		e := newDeployEnv(t)
		toolkitStack(e, "5")
		_, err := e.deploy(t, inDir(requiring(t, "")), DeployOptions{})
		ce, ok := errors.AsType[*cdkerr.Error](err)
		if !ok || ce.Code != "BootstrapVersionValidation" || !strings.HasPrefix(ce.Msg, "boop: ") {
			t.Fatalf("Deploy() = %v, want BootstrapVersionValidation", err)
		}
		cause, ok := ce.Err.(*cdkerr.Error)
		if !ok || cause.Kind != cdkerr.KindBootstrap || cause.Environment == nil || *cause.Environment != (cdkerr.Environment{Account: "11111", Region: "eu-west-3"}) {
			t.Errorf("cause %#v, want the bootstrap error with its environment", ce.Err)
		}
	})
	for _, canLookup := range []bool{false, true} {
		t.Run("if toolkit stack be found but SSM parameter name is present deployment succeeds/"+map[bool]string{false: "false", true: "true"}[canLookup], func(t *testing.T) {
			e := newDeployEnv(t)
			if canLookup {
				toolkitStack(e, "2")
			}
			e.f.On("GetParameter", `{"Parameter":{"Name":"/some/parameter","Value":"99"}}`)
			if _, err := e.deploy(t, inDir(requiring(t, "/some/parameter")), DeployOptions{}); err != nil {
				t.Fatal(err)
			}
			c := e.f.CallsTo("GetParameter")
			if len(c) != 1 || !strings.Contains(c[0].Body, `"Name":"/some/parameter"`) {
				t.Errorf("GetParameter calls %+v, want /some/parameter read", c)
			}
		})
	}
	t.Run("stackExists/uses lookup role if requested: false", func(t *testing.T) {
		// The empty-stack path's existence check, upstream's stackExists without tryLookupRole, reads with the deploy role.
		e := newDeployEnv(t)
		if _, err := e.deploy(t, stripped("stack-with-stage"), DeployOptions{Stacks: patterns("TopLevelStack")}); err != nil {
			t.Fatal(err)
		}
		assumed := e.f.AssumedRoles()
		if len(assumed) != 1 || assumed[0].RoleARN != "arn:aws:iam::11111:role/cdk-hnb659fds-deploy-role-11111-eu-west-3" {
			t.Errorf("assumed %+v, want the deploy role", assumed)
		}
	})
}

// Tests of K.3's decisions, and of the rules G.6, G.10 and G.11 left to the deploy action.
func TestDeployDecisions(t *testing.T) {
	t.Run("an existing change set is executed, with its stack's assets taken as published, though they are checked, as upstream's are", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", Status: "ROLLBACK_COMPLETE", TemplateBody: `{"Resources": {"Old": {"Type": "Test::Resource::Type"}}}`})
		e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "Stack1", Name: "prepared", TemplateBody: `{"Resources": {"New": {"Type": "Test::Resource::Type"}}}`})
		res, err := e.deploy(t, fixture("stack-with-role"), DeployOptions{Method: &ExecuteChangeSetDeployment{Name: "prepared"}})
		if err != nil {
			t.Fatal(err)
		}
		// No failed creation deleted, no skip check, and no change set prepared; the deployed template is read once, for both descriptions of the change set, the approval's and the execution's, which are checked against it, as upstream's are since aws-cdk-cli#2045, and the stack is looked up for each, so that the execution reads its state from after approval, as upstream's does.
		if got := e.calls("DeleteStack", "GetTemplate", "CreateChangeSet", "ExecuteChangeSet"); !slices.Equal(got, []string{"GetTemplate", "ExecuteChangeSet"}) {
			t.Errorf("calls %v, want the deployed template read once, then only the execution", got)
		}
		var lookups int
		for _, c := range e.f.Calls() {
			if c.Op == "ExecuteChangeSet" {
				break
			}
			if c.Op == "DescribeStacks" && c.Params.Get("StackName") == "Stack1" {
				lookups++
			}
		}
		if lookups != 2 {
			t.Errorf("%d lookups of Stack1 before the execution, want 2, the approval's and the execution's", lookups)
		}
		// The template asset is checked, and, though missing, neither built nor published.
		if got := e.calls("ListObjectsV2", "PutObject"); !slices.Equal(got, []string{"ListObjectsV2"}) {
			t.Errorf("calls %v, want the template asset checked only", got)
		}
		if n := len(e.rec.WithCode(iohost.ToolkitI5210.ID)) + len(e.rec.WithCode(iohost.ToolkitI5220.ID)); n != 0 {
			t.Errorf("%d asset spans, want none", n)
		}
		if len(res.Stacks) != 1 {
			t.Errorf("result %+v, want the stack", res)
		}
		if reqs := e.rec.WithCode(iohost.ToolkitI5060.ID); len(reqs) != 1 {
			t.Errorf("%d CDK_TOOLKIT_I5060 requests, want 1", len(reqs))
		} else if p, ok := reqs[0].Data.(iohost.DeployConfirmationRequest); !ok || p.ChangeSet == nil || aws.ToString(p.ChangeSet.ChangeSetName) != "prepared" {
			t.Errorf("CDK_TOOLKIT_I5060 data %#v, want the existing change set", reqs[0].Data)
		}
	})
	t.Run("an existing change set with no changes is still approved, then fails as not executable, as upstream's does", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: `{"Resources": {"Old": {"Type": "Test::Resource::Type"}}}`})
		e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "Stack1", Name: "prepared", Status: "FAILED", StatusReason: "The submitted information didn't contain changes. Submit different information to create a change set."})
		_, err := e.deploy(t, fixture("stack-with-role"), DeployOptions{Method: &ExecuteChangeSetDeployment{Name: "prepared"}})
		if n := len(e.rec.WithCode(iohost.ToolkitI5060.ID)); n != 1 {
			t.Errorf("%d CDK_TOOLKIT_I5060 requests, want 1", n)
		}
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.DeploymentCode != "ChangeSetNotReady" {
			t.Errorf("Deploy() = %v, want the change set not ready", err)
		}
		if got := e.calls("ExecuteChangeSet", "DeleteChangeSet"); len(got) != 0 {
			t.Errorf("calls %v, want the change set neither executed nor deleted", got)
		}
	})
	t.Run("an existing change set that failed fails before approval, as upstream's check of it does", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: `{"Resources": {"Old": {"Type": "Test::Resource::Type"}}}`})
		e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "Stack1", Name: "prepared", Status: "FAILED", StatusReason: "Template format error: Unrecognized resource types: [Test::Unknown]"})
		e.f.On("ListHookResults", `{"HookResults": []}`)
		_, err := e.deploy(t, fixture("stack-with-role"), DeployOptions{Method: &ExecuteChangeSetDeployment{Name: "prepared"}})
		if n := len(e.rec.WithCode(iohost.ToolkitI5060.ID)); n != 0 {
			t.Errorf("%d CDK_TOOLKIT_I5060 requests, want none", n)
		}
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Kind != cdkerr.KindDeployment {
			t.Errorf("Deploy() = %v, want a deployment error", err)
		}
	})
	t.Run("the replacement path executes the approved change set again, with rollback on (K.3-D5)", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: `{"Resources": {"Role1ABCC5F0": {"Type": "AWS::IAM::Role"}}}`})
		e.m.OverrideNextChangeSetChanges([]types.Change{replacement("Role1ABCC5F0")})
		res, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{Rollback: RollbackDisabled})
		if err != nil {
			t.Fatal(err)
		}
		// Upstream's calls are DeleteChangeSet, CreateChangeSet, DeleteChangeSet, then DeleteChangeSet, CreateChangeSet and ExecuteChangeSet: the approved change set removed, and a new one created and executed.
		if got := e.calls("CreateChangeSet", "DeleteChangeSet", "ExecuteChangeSet"); !slices.Equal(got, []string{"DeleteChangeSet", "CreateChangeSet", "ExecuteChangeSet"}) {
			t.Errorf("calls %v, want one change set created and executed, where upstream creates a second", got)
		}
		reqs := e.rec.WithCode(iohost.ToolkitI5060.ID)
		executed := e.f.CallsTo("ExecuteChangeSet")
		if len(reqs) != 1 || len(executed) != 1 {
			t.Fatalf("%d CDK_TOOLKIT_I5060 requests and %d executions, want one of each", len(reqs), len(executed))
		}
		approved, ok := reqs[0].Data.(iohost.DeployConfirmationRequest)
		if !ok || approved.ChangeSet == nil {
			t.Fatalf("CDK_TOOLKIT_I5060 data %#v, want the change set", reqs[0].Data)
		}
		awsfake.WantParams(t, executed[0], map[string]string{"ChangeSetName": aws.ToString(approved.ChangeSet.ChangeSetId)})
		if executed[0].Params.Get("DisableRollback") != "" {
			t.Errorf("ExecuteChangeSet params %v, want rollback on", executed[0].Params)
		}
		if st, _ := e.m.Stack("Stack1"); st.Status != "UPDATE_COMPLETE" || len(res.Stacks) != 1 {
			t.Errorf("stack is %s, result %+v; want UPDATE_COMPLETE and the stack", st.Status, res)
		}
		if n := len(e.rec.WithCode(iohost.ToolkitI5050.ID)); n != 1 {
			t.Errorf("%d CDK_TOOLKIT_I5050 requests, want 1", n)
		}
		if reqs := e.rec.WithCode(iohost.ToolkitI5050.ID); len(reqs) == 1 && !strings.HasPrefix(reqs[0].Text, "Change includes a replacement which cannot be deployed while rollback is disabled. Perform a deployment with rollback enabled") {
			t.Errorf("CDK_TOOLKIT_I5050 = %q, want upstream's question", reqs[0].Text)
		}
	})
	t.Run("declining the replacement's rollback aborts, leaving no change set", func(t *testing.T) {
		e := newDeployEnv(t)
		e.rec.Responses = map[string]any{iohost.ToolkitI5050.ID: false}
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: `{"Resources": {"Role1ABCC5F0": {"Type": "AWS::IAM::Role"}}}`})
		e.m.OverrideNextChangeSetChanges([]types.Change{replacement("Role1ABCC5F0")})
		_, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{Rollback: RollbackDisabled})
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Kind != cdkerr.KindAborted || ce.Code != "ReplacementRollbackAborted" || ce.Msg != "Rollback cancelled" {
			t.Errorf("Deploy() = %v, want ReplacementRollbackAborted", err)
		}
		if st, _ := e.m.Stack("Stack1"); len(st.ChangeSets) != 0 || len(e.f.CallsTo("ExecuteChangeSet")) != 0 {
			t.Errorf("change sets %+v, want none left and none executed", st.ChangeSets)
		}
	})
	t.Run("an express replacement with rollback disabled is deployed by a new change set with rollback enabled, approved again (K.3-D5 in express mode)", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: `{"Resources": {"Role1ABCC5F0": {"Type": "AWS::IAM::Role"}}}`})
		e.m.OverrideNextChangeSetChanges([]types.Change{replacement("Role1ABCC5F0")})
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{Express: true}); err != nil {
			t.Fatal(err)
		}
		if got := e.calls("CreateChangeSet", "DeleteChangeSet", "ExecuteChangeSet"); !slices.Equal(got, []string{"DeleteChangeSet", "CreateChangeSet", "DeleteChangeSet", "DeleteChangeSet", "CreateChangeSet", "ExecuteChangeSet"}) {
			t.Errorf("calls %v, want the first change set deleted, and a second created and executed", got)
		}
		created := e.f.CallsTo("CreateChangeSet")
		if len(created) == 2 {
			if created[0].Params.Has("DeploymentConfig.DisableRollback") {
				t.Errorf("first CreateChangeSet params %v, want express mode's default", created[0].Params)
			}
			awsfake.WantParams(t, created[1], map[string]string{"DeploymentConfig.Mode": "EXPRESS", "DeploymentConfig.DisableRollback": "false"})
		}
		if n := len(e.rec.WithCode(iohost.ToolkitI5050.ID)); n != 1 {
			t.Errorf("%d CDK_TOOLKIT_I5050 requests, want 1", n)
		}
		reqs := e.rec.WithCode(iohost.ToolkitI5060.ID)
		executed := e.f.CallsTo("ExecuteChangeSet")
		if len(reqs) != 2 || len(executed) != 1 {
			t.Fatalf("%d CDK_TOOLKIT_I5060 requests and %d executions, want two and one", len(reqs), len(executed))
		}
		second, ok := reqs[1].Data.(iohost.DeployConfirmationRequest)
		if !ok || second.ChangeSet == nil {
			t.Fatalf("second CDK_TOOLKIT_I5060 data %#v, want the new change set", reqs[1].Data)
		}
		awsfake.WantParams(t, executed[0], map[string]string{"ChangeSetName": aws.ToString(second.ChangeSet.ChangeSetId)})
		if st, _ := e.m.Stack("Stack1"); st.Status != "UPDATE_COMPLETE" {
			t.Errorf("stack is %s, want UPDATE_COMPLETE", st.Status)
		}
	})
	t.Run("an express replacement in a hotswap's fallback change set is approved again, with the deployed template's diff", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: `{"Resources": {"Role1ABCC5F0": {"Type": "AWS::IAM::Role"}, "Before": {"Type": "AWS::SQS::Queue"}}}`})
		e.m.OverrideNextChangeSetChanges([]types.Change{replacement("Role1ABCC5F0")})
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{Method: &HotswapDeployment{Fallback: &ChangeSetDeployment{}}, Express: true}); err != nil {
			t.Fatal(err)
		}
		reqs := e.rec.WithCode(iohost.ToolkitI5060.ID)
		if len(reqs) != 2 {
			t.Fatalf("%d CDK_TOOLKIT_I5060 requests, want two", len(reqs))
		}
		second, _ := iohost.ToolkitI5060.Data(reqs[1])
		if _, ok := second.TemplateDiffs.Diff.Resources.Get("Before"); !ok || second.ChangeSet == nil {
			t.Errorf("second CDK_TOOLKIT_I5060 = %+v, want the deployed stack's diff and the new change set", second)
		}
	})
	t.Run("declining the new express change set aborts, leaving no change set", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: `{"Resources": {"Role1ABCC5F0": {"Type": "AWS::IAM::Role"}}}`})
		e.m.OverrideNextChangeSetChanges([]types.Change{replacement("Role1ABCC5F0")})
		tk := e.toolkitWith(t, &secondDeclined{Recorder: e.rec, code: iohost.ToolkitI5060.ID})
		var err error
		synctest.Test(t, func(t *testing.T) {
			_, err = tk.Deploy(t.Context(), stripped("stack-with-role")(t), DeployOptions{Express: true})
		})
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Kind != cdkerr.KindAborted || ce.Code != "DeployAborted" {
			t.Errorf("Deploy() = %v, want DeployAborted", err)
		}
		if st, _ := e.m.Stack("Stack1"); len(st.ChangeSets) != 0 || len(e.f.CallsTo("ExecuteChangeSet")) != 0 {
			t.Errorf("change sets %+v, want none left and none executed", st.ChangeSets)
		}
	})
	t.Run("an existing express change set with rollback disabled and a replacement fails at once (K.3-D5 in express mode)", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: `{"Resources": {"Role1ABCC5F0": {"Type": "AWS::IAM::Role"}}}`})
		e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "Stack1", Name: "prepared", Changes: []types.Change{replacement("Role1ABCC5F0")}, DeploymentConfig: &types.DeploymentConfig{Mode: types.DeploymentConfigModeExpress, DisableRollback: aws.Bool(true)}})
		_, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{Method: &ExecuteChangeSetDeployment{Name: "prepared"}, Express: true})
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Kind != cdkerr.KindToolkit || ce.Code != "ExpressReplacementRequiresRollback" {
			t.Errorf("Deploy() = %v, want ExpressReplacementRequiresRollback", err)
		}
		if n := len(e.rec.WithCode(iohost.ToolkitI5050.ID)); n != 0 {
			t.Errorf("%d CDK_TOOLKIT_I5050 requests, want none", n)
		}
		if got := e.calls("ExecuteChangeSet", "DeleteChangeSet", "CreateChangeSet"); len(got) != 0 {
			t.Errorf("calls %v, want the change set neither executed nor deleted, and none created", got)
		}
	})
	t.Run("a stack stuck after an express deployment is refused with --force, without a prompt, rollback or execution", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", Status: "UPDATE_FAILED", TemplateBody: `{"Resources": {"Old": {"Type": "Test::Resource::Type"}}}`, DeploymentConfig: &types.DeploymentConfig{Mode: types.DeploymentConfigModeExpress, DisableRollback: aws.Bool(true)}})
		_, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{Express: true, Rollback: RollbackEnabled, Force: true})
		if ce := findError(err, func(ce *cdkerr.Error) bool { return ce.Code == "ExpressStackFailPaused" }); ce == nil || !strings.Contains(ce.Msg, "cdk deploy --express --no-rollback") {
			t.Errorf("Deploy() = %v, want ExpressStackFailPaused", err)
		}
		if n := len(e.rec.WithCode(iohost.ToolkitI5050.ID)); n != 0 {
			t.Errorf("%d CDK_TOOLKIT_I5050 requests, want none", n)
		}
		if got := e.calls("RollbackStack", "ExecuteChangeSet"); len(got) != 0 {
			t.Errorf("calls %v, want no rollback and no execution", got)
		}
	})
	t.Run("the retry after a rollback is approved again, with the rolled-back stack's diff and the new change set", func(t *testing.T) {
		e := newDeployEnv(t)
		pausedAfterFailedUpdate(t, e)
		asked := len(e.rec.WithCode(iohost.ToolkitI5060.ID))
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{}); err != nil {
			t.Fatal(err)
		}
		reqs := e.rec.WithCode(iohost.ToolkitI5060.ID)[asked:]
		if n := len(e.rec.WithCode(iohost.ToolkitI5050.ID)); len(reqs) != 2 || n != 1 {
			t.Fatalf("%d CDK_TOOLKIT_I5060 and %d CDK_TOOLKIT_I5050 requests, want two and one", len(reqs), n)
		}
		if r := e.rec.WithCode(iohost.ToolkitI5050.ID)[0]; !strings.HasPrefix(r.Text, `Stack is in a paused fail state (UPDATE_FAILED) and command line arguments do not include "--no-rollback". Perform a deployment with rollback enabled`) {
			t.Errorf("CDK_TOOLKIT_I5050 = %q, want upstream's question", r.Text)
		}
		first, _ := iohost.ToolkitI5060.Data(reqs[0])
		second, _ := iohost.ToolkitI5060.Data(reqs[1])
		// The paused stack holds the failed update's template, and the rolled-back one the template before it.
		if _, ok := first.TemplateDiffs.Diff.Resources.Get("Failing"); !ok {
			t.Error("the first approval's diff doesn't remove the failed update's resource")
		}
		if _, ok := second.TemplateDiffs.Diff.Resources.Get("Before"); !ok {
			t.Error("the second approval's diff doesn't remove the rolled-back stack's resource")
		}
		executed := e.f.CallsTo("ExecuteChangeSet")
		if second.ChangeSet == nil || len(executed) == 0 || aws.ToString(second.ChangeSet.ChangeSetId) == aws.ToString(first.ChangeSet.ChangeSetId) {
			t.Fatalf("second CDK_TOOLKIT_I5060 change set %v, want the new one", second.ChangeSet)
		}
		awsfake.WantParams(t, executed[len(executed)-1], map[string]string{"ChangeSetName": aws.ToString(second.ChangeSet.ChangeSetId)})
	})
	t.Run("declining the approval after a rollback aborts, leaving no change set", func(t *testing.T) {
		e := newDeployEnv(t)
		pausedAfterFailedUpdate(t, e)
		executions := len(e.f.CallsTo("ExecuteChangeSet"))
		tk := e.toolkitWith(t, &secondDeclined{Recorder: e.rec, code: iohost.ToolkitI5060.ID})
		var err error
		synctest.Test(t, func(t *testing.T) {
			_, err = tk.Deploy(t.Context(), stripped("stack-with-role")(t), DeployOptions{})
		})
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Kind != cdkerr.KindAborted || ce.Code != "DeployAborted" {
			t.Errorf("Deploy() = %v, want DeployAborted", err)
		}
		if st, _ := e.m.Stack("Stack1"); len(st.ChangeSets) != 0 || len(e.f.CallsTo("ExecuteChangeSet")) != executions {
			t.Errorf("change sets %+v, want none left and none executed", st.ChangeSets)
		}
	})
	t.Run("a hotswap's fallback change set after a rollback is approved again, with the rolled-back stack's diff", func(t *testing.T) {
		e := newDeployEnv(t)
		pausedAfterFailedUpdate(t, e)
		asked := len(e.rec.WithCode(iohost.ToolkitI5060.ID))
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{Method: &HotswapDeployment{Fallback: &ChangeSetDeployment{}}}); err != nil {
			t.Fatal(err)
		}
		reqs := e.rec.WithCode(iohost.ToolkitI5060.ID)[asked:]
		if len(reqs) != 2 {
			t.Fatalf("%d CDK_TOOLKIT_I5060 requests, want two", len(reqs))
		}
		second, _ := iohost.ToolkitI5060.Data(reqs[1])
		if _, ok := second.TemplateDiffs.Diff.Resources.Get("Before"); !ok || second.ChangeSet == nil {
			t.Errorf("second CDK_TOOLKIT_I5060 = %+v, want the rolled-back stack's diff and the new change set", second)
		}
	})
	t.Run("a direct retry after a rollback isn't approved again", func(t *testing.T) {
		e := newDeployEnv(t)
		pausedAfterFailedUpdate(t, e)
		asked := len(e.rec.WithCode(iohost.ToolkitI5060.ID))
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{Method: &DirectDeployment{}}); err != nil {
			t.Fatal(err)
		}
		if n := len(e.rec.WithCode(iohost.ToolkitI5060.ID)) - asked; n != 1 {
			t.Errorf("%d CDK_TOOLKIT_I5060 requests, want 1", n)
		}
	})
	t.Run("a direct deployment of a paused stack rolls it back first, then deploys", func(t *testing.T) {
		e := newDeployEnv(t)
		e.paused("Stack1", "UPDATE_FAILED")
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{Method: &DirectDeployment{}}); err != nil {
			t.Fatal(err)
		}
		if got := e.calls("RollbackStack", "UpdateStack", "CreateChangeSet"); !slices.Equal(got, []string{"RollbackStack", "UpdateStack"}) {
			t.Errorf("calls %v, want a rollback, then an update", got)
		}
		if n, m := len(e.rec.WithCode(iohost.ToolkitI5060.ID)), len(e.rec.WithCode(iohost.ToolkitI5050.ID)); n != 1 || m != 1 {
			t.Errorf("%d CDK_TOOLKIT_I5060 and %d CDK_TOOLKIT_I5050 requests, want one of each", n, m)
		}
		if st, _ := e.m.Stack("Stack1"); st.Status != "UPDATE_COMPLETE" {
			t.Errorf("stack is %s, want UPDATE_COMPLETE", st.Status)
		}
	})
	t.Run("declining the rollback first aborts", func(t *testing.T) {
		e := newDeployEnv(t)
		e.rec.Responses = map[string]any{iohost.ToolkitI5050.ID: false}
		e.paused("Stack1", "UPDATE_FAILED")
		_, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{})
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Kind != cdkerr.KindAborted || ce.Code != "RollbackAborted" {
			t.Errorf("Deploy() = %v, want RollbackAborted", err)
		}
		if n := len(e.f.CallsTo("RollbackStack")); n != 0 {
			t.Errorf("%d rollbacks, want none", n)
		}
	})
	t.Run("a stack still paused after its rollback fails the loop", func(t *testing.T) {
		e := newDeployEnv(t)
		e.paused("Stack1", "UPDATE_FAILED")
		// After the first rollback finishes, the stack is paused again, so the retry needs a rollback too.
		var once sync.Once
		e.f.Handle("DescribeStacks", func(c awsfake.Call) awsfake.Response {
			r := e.m.Serve(c)
			if strings.Contains(r.Body, "<StackStatus>UPDATE_ROLLBACK_COMPLETE</StackStatus>") {
				once.Do(func() { e.m.EditStack("Stack1", func(st *awsfake.FakeStack) { st.Status = "UPDATE_FAILED" }) })
			}
			return r
		})
		_, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{})
		if errorCode(err) != "DeployLoopUnstable" || !strings.HasPrefix(err.Error(), "Stack1 failed: ") {
			t.Errorf("Deploy() = %v, want DeployLoopUnstable", err)
		}
		if n := len(e.f.CallsTo("RollbackStack")); n != 2 {
			t.Errorf("%d rollbacks, want 2", n)
		}
	})
	t.Run("OrphanFailedResourcesDuringRollback skips the failed resources when a replacement needs a rollback first, rollback off (K.3-D7)", func(t *testing.T) {
		e := newDeployEnv(t)
		first := writeAssembly(t, handStack{id: "S", resources: map[string]any{"R": map[string]any{"Type": "Test::Resource::Type"}}})
		failing := writeAssembly(t, handStack{id: "S", resources: map[string]any{"R": map[string]any{"Type": "Test::Resource::Type", "Properties": map[string]any{"FailRollback": true}}, "F": map[string]any{"Type": "Test::Resource::Type", "Properties": map[string]any{"Fail": true}}}})
		e.m.CreateStackSync(awsfake.StackSetup{Name: "CDKToolkit", Outputs: []types.Output{{OutputKey: aws.String("BootstrapVersion"), OutputValue: aws.String("23")}}})
		third := writeAssembly(t, handStack{id: "S", resources: map[string]any{"R": map[string]any{"Type": "Test::Resource::Type", "Properties": map[string]any{"X": 1}}}})
		synctest.Test(t, func(t *testing.T) {
			if _, err := e.tk.Deploy(t.Context(), FromAssemblyDirectory(first, AssemblyDirectoryOptions{}), DeployOptions{}); err != nil {
				t.Fatal(err)
			}
			if _, err := e.tk.Deploy(t.Context(), FromAssemblyDirectory(failing, AssemblyDirectoryOptions{}), DeployOptions{}); !errors.Is(err, cdkerr.ErrDeployment) {
				t.Fatalf("Deploy() = %v, want the failure", err)
			}
			if st, _ := e.m.Stack("S"); st.Status != "UPDATE_ROLLBACK_FAILED" {
				t.Fatalf("stack is %s, want UPDATE_ROLLBACK_FAILED", st.Status)
			}
			e.m.OverrideNextChangeSetChanges([]types.Change{replacement("R")})
			if _, err := e.tk.Deploy(t.Context(), FromAssemblyDirectory(third, AssemblyDirectoryOptions{}), DeployOptions{Rollback: RollbackDisabled, OrphanFailedResourcesDuringRollback: true}); err != nil {
				t.Fatal(err)
			}
		})
		c := e.f.CallsTo("ContinueUpdateRollback")
		if len(c) != 1 {
			t.Fatalf("%d continued rollbacks, want 1", len(c))
		}
		awsfake.WantParams(t, c[0], map[string]string{"ForceRollback": "true"})
		// The retry rolls back on failure, though the deployment asked for no rollback.
		executed := e.f.CallsTo("ExecuteChangeSet")
		if last := executed[len(executed)-1]; last.Params.Get("DisableRollback") != "" {
			t.Errorf("the retry's ExecuteChangeSet params %v, want rollback on", last.Params)
		}
		if st, _ := e.m.Stack("S"); st.Status != "UPDATE_COMPLETE" {
			t.Errorf("stack is %s, want UPDATE_COMPLETE", st.Status)
		}
	})
	t.Run("the rollback inside a deploy polls at the deployment's interval, and every message carries the deploy action (K.3-D8)", func(t *testing.T) {
		e := newDeployEnv(t)
		e.paused("Stack1", "UPDATE_FAILED")
		reads := e.readsAfter("RollbackStack")
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{StackEventPollingInterval: 10 * time.Second, RoleARN: "arn:${AWS::Partition}:iam::${AWS::AccountId}:role/mine"}); err != nil {
			t.Fatal(err)
		}
		if len(*reads) < 2 || (*reads)[1]-(*reads)[0] != 10*time.Second {
			t.Errorf("status read at %v after the rollback, want reads 10s apart", *reads)
		}
		awsfake.WantParams(t, e.f.CallsTo("RollbackStack")[0], map[string]string{"RoleARN": "arn:aws:iam::11111:role/mine"})
		starts := e.rec.WithCode(iohost.ToolkitI6100.ID)
		if len(starts) != 1 || starts[0].Action != iohost.ActionDeploy || !strings.Contains(starts[0].Text, "Rolling back Stack1") {
			t.Errorf("CDK_TOOLKIT_I6100 messages = %+v, want one, with the deploy action", starts)
		}
		var step *iohost.Message
		for _, m := range e.rec.Messages() {
			if strings.Contains(m.Text, "Initiating rollback of stack Stack1") {
				step = &m
			}
		}
		// Upstream's step messages carry the rollback action, and no span.
		if step == nil || step.Action != iohost.ActionDeploy || step.SpanID != starts[0].SpanID {
			t.Errorf("rollback step message %+v, want the deploy action and the rollback's span", step)
		}
		for _, m := range e.rec.Messages() {
			if m.Action != iohost.ActionDeploy {
				t.Errorf("message %+v, want the deploy action", m)
			}
		}
		if ends := e.rec.WithCode(iohost.ToolkitI6000.ID); len(ends) != 1 || ends[0].Action != iohost.ActionDeploy {
			t.Errorf("CDK_TOOLKIT_I6000 messages = %+v, want one, with the deploy action", ends)
		}
	})
	t.Run("an empty stack that doesn't exist is skipped", func(t *testing.T) {
		e := newDeployEnv(t)
		res, err := e.deploy(t, stripped("stack-with-stage"), DeployOptions{Stacks: patterns("TopLevelStack")})
		if err != nil {
			t.Fatal(err)
		}
		if !e.hasMessage(iohost.ToolkitW5021.ID, "TopLevelStack: stack has no resources, skipping deployment.") || len(res.Stacks) != 0 || len(e.rec.Requests()) != 0 {
			t.Errorf("Deploy() = %+v, messages %+v; want CDK_TOOLKIT_W5021, no result and no request", res, e.rec.Messages())
		}
	})
	t.Run("an empty stack that exists is destroyed, as the deploy action", func(t *testing.T) {
		e := newDeployEnv(t)
		e.given("TopLevelStack")
		res, err := e.deploy(t, stripped("stack-with-stage"), DeployOptions{Stacks: patterns("TopLevelStack")})
		if err != nil {
			t.Fatal(err)
		}
		if !e.hasMessage(iohost.ToolkitW5022.ID, "TopLevelStack: stack has no resources, deleting existing stack.") || !e.hasMessage(iohost.ToolkitI7900.ID, "TopLevelStack: deployed") || len(res.Stacks) != 0 {
			t.Errorf("Deploy() = %+v, messages %+v; want CDK_TOOLKIT_W5022, the deletion and no result", res, e.rec.Messages())
		}
		if got := e.deleted(); !slices.Equal(got, []string{"TopLevelStack"}) {
			t.Errorf("deleted %v, want TopLevelStack", got)
		}
		reqs := e.rec.Requests()
		if len(reqs) != 1 || reqs[0].Code != iohost.ToolkitI7010.ID || reqs[0].Action != iohost.ActionDeploy {
			t.Errorf("requests %+v, want CDK_TOOLKIT_I7010 for the deploy action", reqs)
		}
	})
	t.Run("declining the empty stack's deletion aborts (K.3-D9)", func(t *testing.T) {
		e := newDeployEnv(t)
		e.given("TopLevelStack")
		e.rec.Responses = map[string]any{iohost.ToolkitI7010.ID: false}
		_, err := e.deploy(t, stripped("stack-with-stage"), DeployOptions{Stacks: patterns("TopLevelStack")})
		if errorCode(err) != "DestroyAborted" || len(e.f.CallsTo("DeleteStack")) != 0 {
			t.Errorf("Deploy() = %v, %d deletions; want DestroyAborted and none", err, len(e.f.CallsTo("DeleteStack")))
		}
	})
	t.Run("the empty stack is deleted polling at the deployment's interval (K.3-D9)", func(t *testing.T) {
		// Upstream polls at the defaults whatever the option says, as the zero option does here.
		for _, tc := range []struct {
			name     string
			interval time.Duration
			want     time.Duration
		}{
			{"the option", 10 * time.Second, 10 * time.Second},
			{"no option, the default, as upstream's always is", 0, 5 * time.Second},
		} {
			t.Run(tc.name, func(t *testing.T) {
				e := newDeployEnv(t)
				e.given("TopLevelStack")
				reads := e.readsAfter("DeleteStack")
				if _, err := e.deploy(t, stripped("stack-with-stage"), DeployOptions{Stacks: patterns("TopLevelStack"), StackEventPollingInterval: tc.interval}); err != nil {
					t.Fatal(err)
				}
				if len(*reads) < 2 || (*reads)[1]-(*reads)[0] != tc.want {
					t.Errorf("status read at %v after the deletion, want reads %v apart", *reads, tc.want)
				}
			})
		}
	})
	t.Run("a failed stack's span is ended, where upstream's is left open (K.3-D10)", func(t *testing.T) {
		e := newDeployEnv(t)
		dir := writeAssembly(t, handStack{id: "Failing", resources: map[string]any{"F": map[string]any{"Type": "Test::Resource::Type", "Properties": map[string]any{"Fail": true}}}})
		if _, err := e.deploy(t, inDir(dir), DeployOptions{}); err == nil {
			t.Fatal("Deploy() succeeded, want the failure")
		}
		starts, ends := e.rec.WithCode(iohost.ToolkitI5100.ID), e.rec.WithCode(iohost.ToolkitI5001.ID)
		if len(starts) != 1 || len(ends) != 1 || ends[0].SpanID != starts[0].SpanID || !strings.Contains(ends[0].Text, "Total time: ") {
			t.Errorf("messages = %+v, want the span started and ended, with the total time", e.rec.Messages())
		}
		if len(e.rec.WithCode(iohost.ToolkitI5900.ID)) != 0 {
			t.Errorf("messages = %+v, want no CDK_TOOLKIT_I5900 for the failed stack", e.rec.Messages())
		}
	})
	t.Run("a stack's error names it and wraps its cause (K.3-D11)", func(t *testing.T) {
		e := newDeployEnv(t)
		dir := writeAssembly(t, handStack{id: "Failing", resources: map[string]any{"F": map[string]any{"Type": "Test::Resource::Type", "Properties": map[string]any{"Fail": true}}}})
		_, err := e.deploy(t, inDir(dir), DeployOptions{})
		ce, ok := errors.AsType[*cdkerr.Error](err)
		if !ok || ce.Kind != cdkerr.KindDeployment || ce.DeploymentCode == "" || !strings.HasPrefix(err.Error(), "Failing failed: ") {
			t.Errorf("Deploy() = %v, want the stack's name, and the deployment error found by errors.As", err)
		}
	})
	t.Run("the stacks deployed before a failure are returned beside it (K.3-D4)", func(t *testing.T) {
		e := newDeployEnv(t)
		dir := writeAssembly(t,
			handStack{id: "Good", resources: handles("Handle")},
			handStack{id: "Failing", resources: map[string]any{"F": map[string]any{"Type": "Test::Resource::Type", "Properties": map[string]any{"Fail": true}}}},
		)
		res, err := e.deploy(t, inDir(dir), DeployOptions{Concurrency: 2})
		if err == nil || res == nil || len(res.Stacks) != 1 || res.Stacks[0].StackName != "Good" {
			t.Errorf("Deploy() = %+v, %v; want Good beside Failing's error", res, err)
		}
	})
	t.Run("the approval carries the change set (K.3-D12)", func(t *testing.T) {
		e := newDeployEnv(t)
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{Concurrency: 3}); err != nil {
			t.Fatal(err)
		}
		reqs := e.rec.Requests()
		if len(reqs) != 1 || !strings.HasSuffix(reqs[0].Text, "\n\nStack includes security-sensitive updates. Do you wish to deploy these changes?") || reqs[0].Action != iohost.ActionDeploy {
			t.Fatalf("requests %+v, want the approval", reqs)
		}
		p, ok := iohost.ToolkitI5060.Data(reqs[0].Message)
		if !ok || p.Motivation != "Stack includes security-sensitive updates" || p.Concurrency != 3 || p.ChangeSet == nil || len(p.ChangeSet.Changes) == 0 {
			t.Errorf("approval data %#v, want the motivation, the concurrency and the change set", reqs[0].Data)
		}
		start := oneMessage(t, e.rec, iohost.ToolkitI5100.ID)
		if d, ok := iohost.ToolkitI5100.Data(start); !ok || d.Total != 1 || d.Current != 1 || d.Stack == nil || start.Text != "Stack1: deploying... [1/1]" {
			t.Errorf("CDK_TOOLKIT_I5100 = %+v, want the progress", start)
		}
		done := oneMessage(t, e.rec, iohost.ToolkitI5900.ID)
		if d, ok := iohost.ToolkitI5900.Data(done); !ok || d.NoOp || d.StackARN == "" || d.Outputs == nil || done.Text != "✅  Stack1" || done.Level != iohost.LevelResult {
			t.Errorf("CDK_TOOLKIT_I5900 = %+v, want the result", done)
		}
	})
	t.Run("declining the approval aborts, leaving no change set nor its stack", func(t *testing.T) {
		e := newDeployEnv(t)
		e.rec.Responses = map[string]any{iohost.ToolkitI5060.ID: false}
		_, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{})
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Kind != cdkerr.KindAborted || ce.Code != "DeployAborted" || ce.Msg != "Deployment cancelled" {
			t.Errorf("Deploy() = %v, want DeployAborted", err)
		}
		if _, ok := e.m.Stack("Stack1"); ok || len(e.f.CallsTo("ExecuteChangeSet")) != 0 {
			t.Errorf("stack left, or the change set executed; want the shell deleted")
		}
	})
	t.Run("a negative concurrency is refused before synthesis (G.8-D5)", func(t *testing.T) {
		e := newDeployEnv(t)
		synthesized := false
		src := FromAssemblyBuilder(func(context.Context, BuilderProps) (string, error) {
			synthesized = true
			return "", errors.New("unreachable")
		}, AssemblyBuilderOptions{})
		_, err := e.tk.Deploy(t.Context(), src, DeployOptions{Concurrency: -1})
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Kind != cdkerr.KindToolkit || synthesized {
			t.Errorf("Deploy() = %v, synthesized %t; want a toolkit error before synthesis", err, synthesized)
		}
	})
	t.Run("at concurrency 2, the producer finishes before the consumer starts", func(t *testing.T) {
		e := newDeployEnv(t)
		var mu sync.Mutex
		var order []string
		e.f.Handle("CreateChangeSet", func(c awsfake.Call) awsfake.Response {
			mu.Lock()
			order = append(order, "prepare "+c.Params.Get("StackName"))
			mu.Unlock()
			return e.m.Serve(c)
		})
		e.f.Handle("DescribeStacks", func(c awsfake.Call) awsfake.Response {
			r := e.m.Serve(c)
			if strings.Contains(r.Body, "<StackStatus>CREATE_COMPLETE</StackStatus>") {
				mu.Lock()
				if s := "done " + stackNameOf(c.Params.Get("StackName")); !slices.Contains(order, s) {
					order = append(order, s)
				}
				mu.Unlock()
			}
			return r
		})
		res, err := e.deploy(t, stripped("cross-stack-references"), DeployOptions{Concurrency: 2})
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"prepare Producer", "done Producer", "prepare consumer-with-its-own-name", "done consumer-with-its-own-name"}; !slices.Equal(order, want) {
			t.Errorf("order %v, want %v", order, want)
		}
		if len(res.Stacks) != 2 || res.Stacks[0].StackName != "Producer" {
			t.Errorf("result %+v, want the producer first", res)
		}
	})
	t.Run("an unchanged deploy reports no changes, with no approval and no change to the stack (G.6-D6)", func(t *testing.T) {
		e := newDeployEnv(t)
		var res *DeployResult
		var mutating []string
		synctest.Test(t, func(t *testing.T) {
			if _, err := e.tk.Deploy(t.Context(), strippedSource(t, "stack-with-bucket", ""), DeployOptions{}); err != nil {
				t.Fatal(err)
			}
			n := len(e.f.Calls())
			e.rec = &toolkittest.Recorder{}
			tk := e.toolkitWith(t, e.rec)
			var err error
			if res, err = tk.Deploy(t.Context(), strippedSource(t, "stack-with-bucket", ""), DeployOptions{}); err != nil {
				t.Fatal(err)
			}
			for _, c := range e.f.Calls()[n:] {
				if !slices.Contains([]string{"DescribeStacks", "GetTemplate", "AssumeRole", "GetCallerIdentity", "GetParameter"}, c.Op) {
					mutating = append(mutating, c.Op)
				}
			}
		})
		if len(mutating) != 0 || len(e.rec.Requests()) != 0 || !e.hasMessage(iohost.ToolkitI5900.ID, "Stack1 (no changes)") || len(res.Stacks) != 1 {
			t.Errorf("calls %v, requests %+v, messages %+v; want no change, no request and (no changes)", mutating, e.rec.Requests(), e.rec.Messages())
		}
	})
	t.Run("an executed change set, or a direct deployment that changes the stack, deletes the hotswap cache, and nothing else does (G.6-D5)", func(t *testing.T) {
		cases := []struct {
			name    string
			setup   func(e *deployEnv)
			opts    DeployOptions
			removed bool
			current bool // the cache holds the stack's own template, so that it doesn't stop the skip
		}{
			{name: "executed", removed: true},
			{name: "a failed execution", setup: func(e *deployEnv) { e.m.Reset(awsfake.CloudFormationOptions{AlwaysFailResources: true}) }, removed: true},
			{name: "skipped", setup: func(e *deployEnv) {
				synctest.Test(t, func(t *testing.T) {
					if _, err := e.tk.Deploy(t.Context(), strippedSource(t, "stack-with-bucket", ""), DeployOptions{}); err != nil {
						t.Fatal(err)
					}
				})
			}, current: true},
			{name: "declined", setup: func(e *deployEnv) { e.rec.Responses = map[string]any{iohost.ToolkitI5060.ID: false} }},
			{name: "forced, with no changes", setup: func(e *deployEnv) {
				synctest.Test(t, func(t *testing.T) {
					if _, err := e.tk.Deploy(t.Context(), strippedSource(t, "stack-with-bucket", ""), DeployOptions{}); err != nil {
						t.Fatal(err)
					}
				})
			}, opts: DeployOptions{Force: true}},
			{name: "not executed", opts: DeployOptions{Method: &ChangeSetDeployment{NoExecute: true}}},
			{name: "a rollback first, declined", setup: func(e *deployEnv) {
				e.paused("Stack1", "UPDATE_FAILED")
				e.rec.Responses = map[string]any{iohost.ToolkitI5050.ID: false}
			}},
			{name: "a replacement's rollback, declined", setup: func(e *deployEnv) {
				e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: `{"Resources": {"MyBucketF68F3FF0": {"Type": "AWS::S3::Bucket"}}}`})
				e.m.OverrideNextChangeSetChanges([]types.Change{replacement("MyBucketF68F3FF0")})
				e.rec.Responses = map[string]any{iohost.ToolkitI5050.ID: false}
			}, opts: DeployOptions{Rollback: RollbackDisabled}},
			{name: "direct", opts: DeployOptions{Method: &DirectDeployment{}}, removed: true},
			{name: "direct, forced, with no changes", setup: func(e *deployEnv) {
				synctest.Test(t, func(t *testing.T) {
					if _, err := e.tk.Deploy(t.Context(), strippedSource(t, "stack-with-bucket", ""), DeployOptions{}); err != nil {
						t.Fatal(err)
					}
				})
			}, opts: DeployOptions{Method: &DirectDeployment{}, Force: true}},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				e := newDeployEnv(t)
				if c.setup != nil {
					c.setup(e)
				}
				outdir := t.TempDir()
				cache := filepath.Join(outdir, ".hotswap-cache", "Stack1.123456789012_us-east-1.json")
				if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(cache, []byte("{}"), 0o644); err != nil {
					t.Fatal(err)
				}
				if c.current {
					// A cache that holds another template stops the skip, as upstream's last check does, so the skipped deployment's holds the stack's own.
					template, err := cfntemplate.ReadTemplateFile(filepath.Join(fixtures.CloudAssembly(t, "stack-with-bucket"), "Stack1.template.json"))
					if err != nil {
						t.Fatal(err)
					}
					if err := deploy.WriteHotswapCache(outdir, "Stack1", "123456789012", "us-east-1", template, nil); err != nil {
						t.Fatal(err)
					}
				}
				synctest.Test(t, func(t *testing.T) {
					e.tk.Deploy(t.Context(), strippedSource(t, "stack-with-bucket", outdir), c.opts)
				})
				if _, err := os.Stat(cache); (err != nil) != c.removed {
					t.Errorf("cache stat: %v, want removed %t", err, c.removed)
				}
			})
		}
	})
}

// cancellingHost cancels when it is sent a request with code, then answers it as its recorder does.
type cancellingHost struct {
	*toolkittest.Recorder
	code   string
	cancel func()
}

func (h *cancellingHost) Request(ctx context.Context, req iohost.Request) (any, error) {
	if req.Code == h.code {
		h.cancel()
	}
	return h.Recorder.Request(ctx, req)
}

// secondDeclined declines the second request with code, and answers every other as its recorder does.
type secondDeclined struct {
	*toolkittest.Recorder
	code string
	n    int
}

func (h *secondDeclined) Request(ctx context.Context, req iohost.Request) (any, error) {
	answer, err := h.Recorder.Request(ctx, req)
	if req.Code == h.code {
		if h.n++; h.n == 2 {
			return false, err
		}
	}
	return answer, err
}

// strictHost is a recorder that refuses a message sent with a context that is done, as a host may.
type strictHost struct{ *toolkittest.Recorder }

func (h strictHost) Notify(ctx context.Context, m iohost.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return h.Recorder.Notify(ctx, m)
}

// Tests of G.10-D6's cancellation of the deploy action, each releasing the lock, writing the outputs file and leaving no change set, and then making no calls.
func TestDeployCancellation(t *testing.T) {
	run := func(t *testing.T, e *deployEnv, fixture string, opts DeployOptions, cancelOn string, setup func(cancel func())) error {
		outdir := t.TempDir()
		outputs := filepath.Join(t.TempDir(), "outputs.json")
		opts.OutputsFile = outputs
		var err error
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			tk := e.tk
			if cancelOn != "" {
				tk = e.toolkitWith(t, &cancellingHost{Recorder: e.rec, code: cancelOn, cancel: cancel})
			}
			if setup != nil {
				setup(cancel)
			}
			_, err = tk.Deploy(ctx, strippedSource(t, fixture, outdir), opts)
			n := len(e.f.Calls())
			time.Sleep(time.Hour)
			if got := len(e.f.Calls()); got != n {
				t.Errorf("%d calls after Deploy returned", got-n)
			}
		})
		wantNoLocks(t, outdir)
		if b, rerr := os.ReadFile(outputs); rerr != nil || len(b) == 0 {
			t.Errorf("outputs file %q, %v; want it written", b, rerr)
		}
		for _, st := range e.m.Stacks() {
			if st.DeletionTime == nil && (len(st.ChangeSets) > 0 || st.Status == "REVIEW_IN_PROGRESS") {
				t.Errorf("stack %s is %s with change sets %+v, want none left", st.Name, st.Status, st.ChangeSets)
			}
		}
		return err
	}
	t.Run("at approval", func(t *testing.T) {
		e := newDeployEnv(t)
		err := run(t, e, "stack-with-role", DeployOptions{}, iohost.ToolkitI5060.ID, nil)
		if !errors.Is(err, context.Canceled) || len(e.f.CallsTo("ExecuteChangeSet")) != 0 || len(e.rec.WithCode(iohost.ToolkitI5100.ID)) != 0 {
			t.Errorf("Deploy() = %v, want the context's error, and no deployment started", err)
		}
	})
	t.Run("during execution", func(t *testing.T) {
		e := newDeployEnv(t)
		err := run(t, e, "stack-with-role", DeployOptions{}, "", func(cancel func()) {
			e.f.Handle("ExecuteChangeSet", func(c awsfake.Call) awsfake.Response {
				cancel()
				return e.m.Serve(c)
			})
		})
		if !errors.Is(err, context.Canceled) || errors.Is(err, cdkerr.ErrDeployment) || len(e.f.CallsTo("ExecuteChangeSet")) != 1 {
			t.Errorf("Deploy() = %v, want the context's error, after the execution was sent", err)
		}
	})
	t.Run("the cancelled stack's span is ended, with a context that isn't done (K.3-D10)", func(t *testing.T) {
		e := newDeployEnv(t)
		var err error
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			e.f.Handle("ExecuteChangeSet", func(c awsfake.Call) awsfake.Response {
				cancel()
				return e.m.Serve(c)
			})
			_, err = e.toolkitWith(t, strictHost{e.rec}).Deploy(ctx, strippedSource(t, "stack-with-role", ""), DeployOptions{})
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Deploy() = %v, want the context's error", err)
		}
		if starts, ends := len(e.rec.WithCode(iohost.ToolkitI5100.ID)), len(e.rec.WithCode(iohost.ToolkitI5001.ID)); starts != 1 || ends != 1 {
			t.Errorf("%d spans started and %d ended, want 1 and 1", starts, ends)
		}
	})
	t.Run("among concurrent stacks", func(t *testing.T) {
		e := newDeployEnv(t)
		err := run(t, e, "two-empty-stacks", DeployOptions{Concurrency: 2}, "", func(cancel func()) {
			var once sync.Once
			e.f.Handle("ExecuteChangeSet", func(c awsfake.Call) awsfake.Response {
				once.Do(cancel)
				return e.m.Serve(c)
			})
		})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Deploy() = %v, want the context's error", err)
		}
	})
}

// Tests of the outputs file in the deploy action (G.11-D3, G.11-D4, G.11-D6).
func TestDeployOutputsFile(t *testing.T) {
	failing := handStack{id: "Failing", resources: map[string]any{"F": map[string]any{"Type": "Test::Resource::Type", "Properties": map[string]any{"Fail": true}}}}
	t.Run("the outputs of the stacks deployed", func(t *testing.T) {
		e := newDeployEnv(t)
		e.withOutputs(map[string]map[string]string{"Stack1": {"B": "2", "A": "1"}})
		path := filepath.Join(t.TempDir(), "sub", "outputs.json")
		res, err := e.deploy(t, stripped("two-empty-stacks"), DeployOptions{OutputsFile: path})
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(path)
		if want := "{\n  \"Stack1\": {\n    \"A\": \"1\",\n    \"B\": \"2\"\n  }\n}\n"; err != nil || string(b) != want {
			t.Errorf("outputs file %q, %v; want %q", b, err, want)
		}
		for _, s := range res.Stacks {
			if s.Outputs == nil || (s.StackName == "Stack2" && len(s.Outputs) != 0) {
				t.Errorf("%s's outputs %#v, want empty, not nil, for a stack with none", s.StackName, s.Outputs)
			}
		}
		if !e.hasMessage(iohost.ToolkitI5901.ID, "Outputs:\nStack1.A = 1\nStack1.B = 2") {
			t.Errorf("messages = %+v, want the outputs", e.rec.Messages())
		}
	})
	t.Run("written when the deployment is declined", func(t *testing.T) {
		e := newDeployEnv(t)
		e.rec.Responses = map[string]any{iohost.ToolkitI5060.ID: false}
		path := filepath.Join(t.TempDir(), "outputs.json")
		if err := os.WriteFile(path, []byte(`{"Old": {}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{OutputsFile: path}); errorCode(err) != "DeployAborted" {
			t.Fatalf("Deploy() = %v, want DeployAborted", err)
		}
		if b, err := os.ReadFile(path); err != nil || string(b) != "{}\n" {
			t.Errorf("outputs file %q, %v; want {}", b, err)
		}
	})
	t.Run("written with no stacks selected", func(t *testing.T) {
		e := newDeployEnv(t)
		path := filepath.Join(t.TempDir(), "outputs.json")
		res, err := e.deploy(t, stripped("two-empty-stacks"), DeployOptions{Stacks: cloudassembly.Selector{Strategy: cloudassembly.StrategyPatternMatch, Patterns: []string{"Nope"}}, OutputsFile: path})
		if err != nil || res == nil || len(res.Stacks) != 0 || !e.hasMessage(iohost.ToolkitE5001.ID, "This app contains no stacks") {
			t.Fatalf("Deploy() = %+v, %v; want an empty result and CDK_TOOLKIT_E5001", res, err)
		}
		if b, err := os.ReadFile(path); err != nil || string(b) != "{}\n" {
			t.Errorf("outputs file %q, %v; want {}", b, err)
		}
	})
	t.Run("a write failure is joined with the deployment's error", func(t *testing.T) {
		e := newDeployEnv(t)
		_, err := e.deploy(t, inDir(writeAssembly(t, failing)), DeployOptions{OutputsFile: t.TempDir()})
		if !errors.Is(err, cdkerr.ErrDeployment) || !strings.Contains(err.Error(), "OutputsFileWriteFailed") && !strings.Contains(err.Error(), "writing the outputs file") {
			t.Errorf("Deploy() = %v, want the deployment's error and the write's", err)
		}
	})
	t.Run("a write failure after a deployment that succeeded is returned with the result", func(t *testing.T) {
		e := newDeployEnv(t)
		res, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{OutputsFile: t.TempDir()})
		if errorCode(err) != "OutputsFileWriteFailed" || res == nil || len(res.Stacks) != 1 {
			t.Errorf("Deploy() = %+v, %v; want the result and the write's error", res, err)
		}
	})
	t.Run("two stacks with one name fail before anything is deployed", func(t *testing.T) {
		e := newDeployEnv(t)
		path := filepath.Join(t.TempDir(), "outputs.json")
		dir := writeAssembly(t, handStack{id: "A", name: "Same", resources: handles("Handle")}, handStack{id: "B", name: "Same", resources: handles("Handle")})
		_, err := e.deploy(t, inDir(dir), DeployOptions{OutputsFile: path})
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Kind != cdkerr.KindToolkit || !strings.Contains(ce.Msg, "A (aws://unknown-account/unknown-region) and B (aws://unknown-account/unknown-region) are both named Same") {
			t.Errorf("Deploy() = %v, want the clash", err)
		}
		if calls := e.f.Calls(); len(calls) != 0 {
			t.Errorf("calls %+v, want none", calls)
		}
		if _, err := os.Stat(path); err == nil {
			t.Error("outputs file written, want none")
		}
	})
	t.Run("a cancelled deployment writes the outputs of the stacks deployed", func(t *testing.T) {
		e := newDeployEnv(t)
		e.withOutputs(map[string]map[string]string{"Good": {"K": "V"}})
		path := filepath.Join(t.TempDir(), "outputs.json")
		dir := writeAssembly(t, handStack{id: "Good", resources: handles("Handle")}, handStack{id: "Later", resources: handles("Handle"), deps: []string{"Good"}})
		var err error
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			tk := e.toolkitWith(t, &cancellingHost{Recorder: e.rec, code: iohost.ToolkitI5060.ID, cancel: func() {
				if len(e.f.CallsTo("ExecuteChangeSet")) == 1 {
					cancel()
				}
			}})
			_, err = tk.Deploy(ctx, FromAssemblyDirectory(dir, AssemblyDirectoryOptions{}), DeployOptions{OutputsFile: path})
		})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Deploy() = %v, want the context's error", err)
		}
		if b, rerr := os.ReadFile(path); rerr != nil || string(b) != "{\n  \"Good\": {\n    \"K\": \"V\"\n  }\n}\n" {
			t.Errorf("outputs file %q, %v; want Good's outputs", b, rerr)
		}
	})
}
