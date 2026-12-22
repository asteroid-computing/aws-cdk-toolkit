// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package deploy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/diagnose"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The tests from upstream's deploy-stack.test.ts that are G.1's, and the change-set cases of deploy-stack-error-surfacing.test.ts, deploy-stack-event-poll-failures.test.ts and deploy-stack-polling-interval.test.ts, against L.1's CloudFormation model through a real SDK client; then tests of the fixes.
// Each runs in a testing/synctest bubble, so the model's delays and the waits' polling take no time.

const (
	defaultStartTemplate  = `{"Description": "Default start template in deploy-stack.test.ts", "Resources": {"MyResource": {"Type": "Test::Resource::Type", "Properties": {"Foo": "Foo"}}}}`
	defaultTargetTemplate = `{"Description": "Default start template in deploy-stack.test.ts", "Resources": {"MyResource": {"Type": "Test::Resource::Type", "Properties": {"Bar": "Bar"}}}}`
)

// testEnvironment is upstream's mockResolvedEnvironment.
var testEnvironment = cloudassembly.Environment{Name: "aws://123456789/bermuda-triangle-1337", Account: "123456789", Region: "bermuda-triangle-1337"}

// env is a model of CloudFormation, a client of it, and what the deployment reports.
type env struct {
	f   *awsfake.Server
	m   *awsfake.CloudFormation
	cfn *cloudformation.Client
	rec *toolkittest.Recorder
	io  *iohelper.Helper
}

// run runs test in a synctest bubble, with an env made outside it, as the fake's server must be.
func run(t *testing.T, name string, test func(t *testing.T, e *env)) {
	t.Run(name, func(t *testing.T) {
		f := awsfake.New(t)
		rec := &toolkittest.Recorder{}
		e := &env{f: f, m: awsfake.NewCloudFormation(f, awsfake.CloudFormationOptions{}), cfn: cloudformation.NewFromConfig(f.ConfigFor("us-east-1")), rec: rec, io: iohelper.New(rec, iohost.ActionDeploy)}
		f.On("ListHookResults", awsfake.QueryResponse("ListHookResults", &cloudformation.ListHookResultsOutput{}))
		synctest.Test(t, func(t *testing.T) { test(t, e) })
	})
}

// writeStack writes an assembly with the stack name, whose template is template and whose further properties are props, as JSON members, and returns it.
func writeStack(t *testing.T, name, template, props string) *cloudassembly.Stack {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name+".template.json"), []byte(template), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := `{"version": "54.0.0", "artifacts": {"` + name + `": {"type": "aws:cloudformation:stack", "environment": "aws://123456789/bermuda-triangle-1337", "properties": {"templateFile": "` + name + `.template.json"` + props + `}}}}`
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	a, err := cloudassembly.Load(dir, cloudassembly.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return a.Stacks()[0]
}

// fakeStack is upstream's FAKE_STACK.
func fakeStack(t *testing.T) *cloudassembly.Stack {
	return writeStack(t, "withouterrors", defaultTargetTemplate, "")
}

// givenStackExists sets up the stack withouterrors, with upstream's default start template, edited by edit.
func (e *env) givenStackExists(edit func(*awsfake.StackSetup)) {
	s := awsfake.StackSetup{Name: "withouterrors", TemplateBody: defaultStartTemplate}
	if edit != nil {
		edit(&s)
	}
	e.m.CreateStackSync(s)
}

// givenChangeSetExists sets up a change set on the stack withouterrors.
func (e *env) givenChangeSetExists(s awsfake.ChangeSetSetup) {
	s.StackName = "withouterrors"
	e.m.CreateChangeSetSync(s)
}

// options are what a test deploys with: upstream's DeployStackOptions, as far as they are G.1's.
type options struct {
	stack            *cloudassembly.Stack
	express          bool
	rollback         Rollback
	changeSet        ChangeSetOptions
	noExecute        bool
	force            bool
	execute          string // the name of an existing change set to execute
	pollingInterval  time.Duration
	notificationARNs []string
	rollbackConf     *types.RollbackConfiguration
	ctx              context.Context
	exploration      func(context.Context) (aws.Config, error) // the diagnoser's exploration access
}

// target returns the target of a deployment of stack, looked up as Lookup finds it.
func (e *env) target(t *testing.T, ctx context.Context, o options, stack *cloudassembly.Stack) (Target, error) {
	deployed, err := Lookup(ctx, e.cfn, e.io, stack.StackName, o.pollingInterval)
	if err != nil {
		return Target{}, err
	}
	d := diagnose.New(diagnose.Options{CFN: e.cfn, IO: e.io, Tracer: diagnose.NewStackTracer(stack), TopLevelStackHierarchicalID: stack.HierarchicalID(), Exploration: o.exploration})
	return Target{CFN: e.cfn, IO: e.io, Deployed: deployed, Artifact: stack, TerminationProtection: stack.TerminationProtection, Diagnoser: d, PollingInterval: o.pollingInterval, Express: o.express, Rollback: o.rollback}, nil
}

// prepare looks the stack up and prepares its change set, as upstream's deployStack does before it executes.
func (e *env) prepare(t *testing.T, o options) (*ChangeSet, error) {
	t.Helper()
	ctx := o.ctx
	if ctx == nil {
		ctx = t.Context()
	}
	stack := o.stack
	if stack == nil {
		stack = fakeStack(t)
	}
	target, err := e.target(t, ctx, o, stack)
	if err != nil {
		return nil, err
	}
	body, err := cfnstack.BodyParameter(ctx, e.io, stack, testEnvironment, nil, nil, nil)
	if err != nil {
		return nil, err
	}
	template, err := cfntemplate.ReadTemplateFile(stack.TemplatePath())
	if err != nil {
		t.Fatal(err)
	}
	params, err := StackParameters{}.Resolve(NewTemplateParameters(template), stack.StackName, nil, target.Deployed.Parameters())
	if err != nil {
		return nil, err
	}
	arns, err := NotificationARNs(o.notificationARNs, false, stack.NotificationARNs)
	if err != nil {
		return nil, err
	}
	return Prepare(ctx, PrepareOptions{Target: target, StackInputs: StackInputs{Template: body, Parameters: params.API, Tags: StackTags(nil, stack.Tags), NotificationARNs: arns, RollbackConfiguration: o.rollbackConf}, ChangeSet: o.changeSet, NoExecute: o.noExecute, Force: o.force})
}

// deploy deploys the stack as upstream's deployStack does with the change-set and execute-change-set methods, as K.3 will: prepare, or describe the existing change set, then execute, and clean up a change set left unexecuted.
func (e *env) deploy(t *testing.T, o options) (Result, error) {
	t.Helper()
	ctx := o.ctx
	if ctx == nil {
		ctx = t.Context()
	}
	var cs *ChangeSet
	var err error
	if o.execute != "" {
		stack := o.stack
		if stack == nil {
			stack = fakeStack(t)
		}
		target, err := e.target(t, ctx, o, stack)
		if err != nil {
			return nil, err
		}
		templates, err := target.changeSetTemplates(ctx)
		if err != nil {
			return nil, err
		}
		if cs, err = DescribeExisting(ctx, target, o.execute, templates); err != nil {
			return nil, err
		}
	} else {
		if cs, err = e.prepare(t, o); err != nil {
			return nil, err
		}
		if o.noExecute {
			return cs.Unexecuted(), nil
		}
	}
	res, err := cs.Execute(ctx)
	if _, ok := res.(*Deployed); !ok {
		if err := cs.Cleanup(ctx); err != nil {
			t.Errorf("Cleanup() = %v", err)
		}
	}
	return res, err
}

// calls returns the calls to op.
func (e *env) calls(op string) []awsfake.Call {
	return e.f.CallsTo(op)
}

// param returns the named parameter of the first call to op, or "<none>" when there was no call, and whether it was set.
func (e *env) param(op, name string) (string, bool) {
	calls := e.calls(op)
	if len(calls) == 0 {
		return "<none>", false
	}
	_, ok := calls[0].Params[name]
	return calls[0].Params.Get(name), ok
}

func (e *env) wantParam(t *testing.T, op, name, want string) {
	t.Helper()
	if got, ok := e.param(op, name); !ok || got != want {
		t.Errorf("%s %s = %q (set %t), want %q", op, name, got, ok, want)
	}
}

func (e *env) wantNoParam(t *testing.T, op, name string) {
	t.Helper()
	if len(e.calls(op)) == 0 {
		t.Errorf("no call to %s", op)
	}
	if got, ok := e.param(op, name); ok {
		t.Errorf("%s %s = %q, want it unset", op, name, got)
	}
}

func (e *env) wantCalls(t *testing.T, op string, n int) {
	t.Helper()
	if got := len(e.calls(op)); got != n {
		t.Errorf("%d calls to %s, want %d", got, op, n)
	}
}

// hasMessage reports whether a message the host received contains text.
func (e *env) hasMessage(level iohost.Level, text string) bool {
	for _, m := range e.rec.Messages() {
		if m.Level == level && strings.Contains(m.Text, text) {
			return true
		}
	}
	return false
}

// mustDeploy deploys, and fails the test unless the stack was deployed.
func (e *env) mustDeploy(t *testing.T, o options) *Deployed {
	t.Helper()
	res, err := e.deploy(t, o)
	if err != nil {
		t.Fatalf("deploy failed: %v", err)
	}
	d, ok := res.(*Deployed)
	if !ok {
		t.Fatalf("result = %#v, want *Deployed", res)
	}
	return d
}

func wantErrorMatching(t *testing.T, err error, pattern string) {
	t.Helper()
	if err == nil || !regexp.MustCompile(pattern).MatchString(err.Error()) {
		t.Errorf("error = %v, want one matching %s", err, pattern)
	}
}

func replacementChange() types.Change {
	return types.Change{Type: types.ChangeTypeResource, ResourceChange: &types.ResourceChange{
		PolicyAction:       types.PolicyActionReplaceAndDelete,
		Action:             types.ChangeActionModify,
		LogicalResourceId:  aws.String("Queue4A7E3555"),
		PhysicalResourceId: aws.String("https://sqs.eu-west-1.amazonaws.com/111111111111/Queue4A7E3555-P9C8nK3uv8v6.fifo"),
		ResourceType:       aws.String("AWS::SQS::Queue"),
		Replacement:        types.ReplacementTrue,
		Scope:              []types.ResourceAttribute{types.ResourceAttributeProperties},
		Details: []types.ResourceChangeDetail{{
			Target:       &types.ResourceTargetDefinition{Attribute: types.ResourceAttributeProperties, Name: aws.String("FifoQueue"), RequiresRecreation: types.RequiresRecreationAlways},
			Evaluation:   types.EvaluationTypeStatic,
			ChangeSource: types.ChangeSourceDirectModification,
		}},
	}}
}

func updateChange() types.Change {
	return types.Change{Type: types.ChangeTypeResource, ResourceChange: &types.ResourceChange{Action: types.ChangeActionModify, LogicalResourceId: aws.String("Queue4A7E3555"), ResourceType: aws.String("AWS::SQS::Queue"), Replacement: types.ReplacementFalse}}
}

func (e *env) givenChangeSetContainsReplacement(replacement bool) {
	if replacement {
		e.m.OverrideNextChangeSetChanges([]types.Change{replacementChange()})
	} else {
		e.m.OverrideNextChangeSetChanges([]types.Change{updateChange()})
	}
}

func (e *env) givenTemplateIs(template string) {
	v, err := cfntemplate.ParseJSON([]byte(template))
	if err != nil {
		panic(err)
	}
	e.m.EditStack("withouterrors", func(s *awsfake.FakeStack) { s.Template = v.(*cfntemplate.Object) })
}

func TestDeployStackChangeSet(t *testing.T) {
	run(t, "rollback defaults to enabled if deploymentMethod is not hotswap", func(t *testing.T, e *env) {
		e.mustDeploy(t, options{})
		e.wantCalls(t, "ExecuteChangeSet", 1)
		e.wantNoParam(t, "ExecuteChangeSet", "DisableRollback")
	})
	run(t, "do deploy executable change set with 0 changes", func(t *testing.T, e *env) {
		if d := e.mustDeploy(t, options{}); d.NoOp {
			t.Error("NoOp = true, want false")
		}
		e.wantCalls(t, "ExecuteChangeSet", 1)
	})
	run(t, "if existing stack failed to create, it is deleted and recreated", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.Status = "ROLLBACK_COMPLETE" })
		e.mustDeploy(t, options{})
		e.wantCalls(t, "DeleteStack", 1)
		e.wantParam(t, "CreateChangeSet", "ChangeSetType", "CREATE")
	})
	run(t, "deployStack reports no change if describeChangeSet returns an error that indicates no change", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		e.m.OverrideNextChangeSetChanges([]types.Change{})
		if d := e.mustDeploy(t, options{}); !d.NoOp {
			t.Error("NoOp = false, want true")
		}
	})
	run(t, "existing stack in UPDATE_ROLLBACK_COMPLETE state can be updated", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.Status = "UPDATE_ROLLBACK_COMPLETE" })
		e.givenTemplateIs(`{"changed": 123}`)
		e.mustDeploy(t, options{})
		e.wantCalls(t, "DeleteStack", 0)
		e.wantParam(t, "CreateChangeSet", "ChangeSetType", "UPDATE")
	})
	run(t, "deploy not skipped if template changed", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		e.givenTemplateIs(`{"changed": 123}`)
		e.mustDeploy(t, options{})
		e.wantCalls(t, "CreateChangeSet", 1)
		e.wantCalls(t, "ExecuteChangeSet", 1)
	})
	run(t, "use S3 url for stack deployment if present in Stack Artifact", func(t *testing.T, e *env) {
		stack := writeStack(t, "withouterrors", `{}`, `, "stackTemplateAssetObjectUrl": "https://use-me-use-me/"`)
		e.mustDeploy(t, options{stack: stack})
		e.wantParam(t, "CreateChangeSet", "TemplateURL", "https://use-me-use-me/")
		e.wantCalls(t, "ExecuteChangeSet", 1)
	})
	run(t, "use REST API S3 url with substituted placeholders if manifest url starts with s3://", func(t *testing.T, e *env) {
		stack := writeStack(t, "withouterrors", `{}`, `, "stackTemplateAssetObjectUrl": "s3://use-me-use-me-${AWS::AccountId}/object"`)
		e.mustDeploy(t, options{stack: stack})
		e.wantParam(t, "CreateChangeSet", "TemplateURL", "https://s3.bermuda-triangle-1337.amazonaws.com/use-me-use-me-123456789/object")
		e.wantCalls(t, "ExecuteChangeSet", 1)
	})
	run(t, "changeset is created when stack exists in REVIEW_IN_PROGRESS status", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) {
			s.Status = "REVIEW_IN_PROGRESS"
			s.Tags = []types.Tag{tag("Key1", "Value1"), tag("Key2", "Value2")}
		})
		e.mustDeploy(t, options{noExecute: true})
		e.wantParam(t, "CreateChangeSet", "ChangeSetType", "CREATE")
		e.wantParam(t, "CreateChangeSet", "StackName", "withouterrors")
		e.wantCalls(t, "ExecuteChangeSet", 0)
	})
	run(t, "changeset is updated when stack exists in CREATE_COMPLETE status", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.Tags = []types.Tag{tag("Key1", "Value1"), tag("Key2", "Value2")} })
		e.mustDeploy(t, options{noExecute: true})
		e.wantParam(t, "CreateChangeSet", "ChangeSetType", "UPDATE")
		e.wantParam(t, "CreateChangeSet", "StackName", "withouterrors")
		e.wantCalls(t, "ExecuteChangeSet", 0)
	})
	run(t, "passes IncludeNestedStacks to get nested stack error reporting", func(t *testing.T, e *env) {
		stack := writeStack(t, "withnestedstack", `{"Resources": {"NestedStack": {"Type": "AWS::CloudFormation::Stack", "Properties": {"TemplateURL": "https://example.com/template.json"}}}}`, "")
		e.mustDeploy(t, options{stack: stack})
		e.wantParam(t, "CreateChangeSet", "IncludeNestedStacks", "true")
	})
	run(t, "does not pass IncludeNestedStacks for import changesets", func(t *testing.T, e *env) {
		stack := writeStack(t, "withnestedstack", `{"Resources": {"NestedStack": {"Type": "AWS::CloudFormation::Stack", "Properties": {"TemplateURL": "https://example.com/template.json"}}}}`, "")
		e.m.CreateStackSync(awsfake.StackSetup{Name: "withnestedstack"})
		import_ := []types.ResourceToImport{{ResourceType: aws.String("AWS::S3::Bucket"), LogicalResourceId: aws.String("Bucket"), ResourceIdentifier: map[string]string{"BucketName": "my-bucket"}}}
		_, _ = e.deploy(t, options{stack: stack, changeSet: ChangeSetOptions{ResourcesToImport: import_}})
		e.wantNoParam(t, "CreateChangeSet", "IncludeNestedStacks")
		e.wantParam(t, "CreateChangeSet", "ChangeSetType", "IMPORT")
		e.wantParam(t, "CreateChangeSet", "ResourcesToImport.member.1.ResourceIdentifier.entry.1.value", "my-bucket")
	})
}

func TestDeployStackEarlyValidation(t *testing.T) {
	failEarlyValidation := func(e *env) {
		e.m.OverrideNextChangeSetStatus("FAILED", "(AWS::EarlyValidation::SomeError). Blah blah blah.", "UNAVAILABLE")
		e.m.OverrideNextEarlyValidationErrors(awsfake.EarlyValidationError{LogicalID: "MyResource", StatusReason: "Resource already exists", Path: "Resources/MyResource"})
	}
	run(t, "deployStack throws error in case of early validation failures", func(t *testing.T, e *env) {
		failEarlyValidation(e)
		_, err := e.deploy(t, options{})
		wantErrorMatching(t, err, `Early validation failed for change set cdk-deploy-change-set`)
		if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.DeploymentCode != "EarlyValidationFailure" || e.Diagnosis == nil {
			t.Errorf("error = %#v, want an EarlyValidationFailure carrying its diagnosis", err)
		}
	})
	run(t, "deployStack warns when it cannot get the events in case of early validation errors", func(t *testing.T, e *env) {
		failEarlyValidation(e)
		denied := false
		e.f.Handle("DescribeEvents", func(c awsfake.Call) awsfake.Response {
			if !denied {
				denied = true
				return awsfake.Response{Status: http.StatusBadRequest, Body: `<ErrorResponse><Error><Type>Sender</Type><Code>AccessDenied</Code><Message>AccessDenied</Message></Error><RequestId>1</RequestId></ErrorResponse>`}
			}
			return e.m.Serve(c)
		})
		_, err := e.deploy(t, options{})
		wantErrorMatching(t, err, `Early validation failed for change set cdk-deploy-change-set`)
	})
	run(t, "even if ChangeSet error does not match pattern, DescribeEvents is called", func(t *testing.T, e *env) {
		e.m.OverrideNextChangeSetStatus("FAILED", "Something somewhere went wrong, cannot be more specific than that.", "UNAVAILABLE")
		if _, err := e.deploy(t, options{}); err == nil {
			t.Error("deploy succeeded, want it to fail")
		}
		if len(e.calls("DescribeEvents")) == 0 {
			t.Error("DescribeEvents wasn't called")
		}
	})
}

func TestDeployStackNoExecute(t *testing.T) {
	run(t, "not executed and no error if --no-execute is given", func(t *testing.T, e *env) {
		e.mustDeploy(t, options{noExecute: true})
		e.wantCalls(t, "ExecuteChangeSet", 0)
	})
	run(t, "announces the change set as awaiting manual execution if --no-execute is given", func(t *testing.T, e *env) {
		e.mustDeploy(t, options{noExecute: true})
		if !e.hasMessage(iohost.LevelInfo, "waiting in review for manual execution (--no-execute)") {
			t.Errorf("messages = %+v, want the announcement", e.rec.Messages())
		}
	})
	run(t, "does not announce the change set if the caller will execute it afterwards", func(t *testing.T, e *env) {
		cs, err := e.prepare(t, options{})
		if err != nil {
			t.Fatal(err)
		}
		e.wantCalls(t, "ExecuteChangeSet", 0)
		if e.hasMessage(iohost.LevelInfo, "waiting in review for manual execution (--no-execute)") {
			t.Errorf("messages = %+v, want no announcement", e.rec.Messages())
		}
		if err := cs.Cleanup(t.Context()); err != nil {
			t.Error(err)
		}
	})
	run(t, "empty change set is deleted if --execute is given", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		e.givenTemplateIs(defaultTargetTemplate)
		if d := e.mustDeploy(t, options{force: true}); !d.NoOp {
			t.Error("NoOp = false, want true")
		}
		e.wantCalls(t, "CreateChangeSet", 1)
		e.wantCalls(t, "ExecuteChangeSet", 0)
		// The first deletion is of any existing change set of the name, the second of the new empty one.
		e.wantCalls(t, "DeleteChangeSet", 2)
		if !e.hasMessage(iohost.LevelWarn, "You used the --force flag, but CloudFormation reported that the deployment would not make any changes.") {
			t.Errorf("messages = %+v, want the --force warning", e.rec.Messages())
		}
	})
	run(t, "empty change set is not deleted if --no-execute is given", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		e.givenChangeSetExists(awsfake.ChangeSetSetup{Status: "FAILED", StatusReason: "No updates are to be performed"})
		e.mustDeploy(t, options{noExecute: true})
		e.wantCalls(t, "CreateChangeSet", 1)
		e.wantCalls(t, "ExecuteChangeSet", 0)
		// The deletion is of any existing change set of the name.
		e.wantCalls(t, "DeleteChangeSet", 1)
	})
	run(t, "returns changeSet description when execute is false", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		d := e.mustDeploy(t, options{noExecute: true})
		if d.NoOp || d.ChangeSet == nil || d.ChangeSet.Status != types.ChangeSetStatusCreateComplete {
			t.Errorf("result = %+v, want the change set, CREATE_COMPLETE", d)
		}
	})
	run(t, "does not return changeSet when change set is empty", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		e.givenTemplateIs(defaultTargetTemplate)
		d := e.mustDeploy(t, options{noExecute: true})
		if !d.NoOp || d.ChangeSet != nil {
			t.Errorf("result = %+v, want a no-op without the change set", d)
		}
	})
}

func TestDeployStackTerminationProtection(t *testing.T) {
	run(t, "deploy with termination protection enabled", func(t *testing.T, e *env) {
		stack := writeStack(t, "termination-protection", defaultStartTemplate, `, "terminationProtection": true`)
		e.mustDeploy(t, options{stack: stack})
		e.wantParam(t, "UpdateTerminationProtection", "StackName", "termination-protection")
		e.wantParam(t, "UpdateTerminationProtection", "EnableTerminationProtection", "true")
		if !e.hasMessage(iohost.LevelInfo, "termination-protection: termination protection enabled") {
			t.Errorf("messages = %+v, want termination protection reported enabled", e.rec.Messages())
		}
	})
	run(t, "updateTerminationProtection not called when termination protection is undefined", func(t *testing.T, e *env) {
		e.mustDeploy(t, options{})
		e.wantCalls(t, "UpdateTerminationProtection", 0)
	})
	run(t, "updateTerminationProtection called when termination protection is undefined and stack has termination protection", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.TerminationProtection = true })
		e.mustDeploy(t, options{})
		e.wantParam(t, "UpdateTerminationProtection", "StackName", "withouterrors")
		e.wantParam(t, "UpdateTerminationProtection", "EnableTerminationProtection", "false")
	})
	for name, deploy := range map[string]func(*env, *testing.T, options) *Deployed{"change-set": (*env).mustDeploy, "direct": (*env).mustDirect} {
		run(t, "termination protection change is reported when it is the only change (method="+name+")", func(t *testing.T, e *env) {
			e.givenStackExists(func(s *awsfake.StackSetup) { s.TerminationProtection = true })
			e.givenTemplateIs(defaultTargetTemplate)
			d := deploy(e, t, options{})
			e.wantParam(t, "UpdateTerminationProtection", "StackName", "withouterrors")
			e.wantParam(t, "UpdateTerminationProtection", "EnableTerminationProtection", "false")
			if !d.NoOp {
				t.Errorf("result = %+v, want a no-op", d)
			}
			if !e.hasMessage(iohost.LevelInfo, "withouterrors: termination protection disabled") {
				t.Errorf("messages = %+v, want termination protection reported disabled", e.rec.Messages())
			}
		})
	}
	run(t, "termination protection is not reported when it does not change", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		e.givenTemplateIs(defaultTargetTemplate)
		e.mustDeploy(t, options{force: true})
		e.wantCalls(t, "UpdateTerminationProtection", 0)
		if e.hasMessage(iohost.LevelInfo, "termination protection") {
			t.Errorf("messages = %+v, want nothing about termination protection", e.rec.Messages())
		}
	})
}

func TestDeployStackRequest(t *testing.T) {
	run(t, "by default, we do not disable rollback (and also do not pass the flag)", func(t *testing.T, e *env) {
		e.mustDeploy(t, options{})
		e.wantCalls(t, "ExecuteChangeSet", 1)
		e.wantNoParam(t, "ExecuteChangeSet", "DisableRollback")
	})
	run(t, "rollback can be disabled by setting rollback: false", func(t *testing.T, e *env) {
		e.mustDeploy(t, options{rollback: RollbackDisabled})
		e.wantParam(t, "ExecuteChangeSet", "DisableRollback", "true")
	})
	run(t, "import-existing-resources is disabled by default", func(t *testing.T, e *env) {
		e.mustDeploy(t, options{})
		e.wantParam(t, "CreateChangeSet", "ImportExistingResources", "false")
	})
	run(t, "import-existing-resources is added to the CreateChangeSetCommandInput", func(t *testing.T, e *env) {
		e.mustDeploy(t, options{changeSet: ChangeSetOptions{ImportExistingResources: true}})
		e.wantParam(t, "CreateChangeSet", "ImportExistingResources", "true")
	})
	run(t, "revert-drift is disabled by default", func(t *testing.T, e *env) {
		e.mustDeploy(t, options{})
		e.wantNoParam(t, "CreateChangeSet", "DeploymentMode")
	})
	run(t, "revert-drift is added to the CreateChangeSetCommandInput", func(t *testing.T, e *env) {
		e.mustDeploy(t, options{changeSet: ChangeSetOptions{RevertDrift: true}})
		e.wantParam(t, "CreateChangeSet", "DeploymentMode", "REVERT_DRIFT")
		e.wantNoParam(t, "CreateChangeSet", "IncludeNestedStacks")
	})
	run(t, "passes EXPRESS mode in DeploymentConfig when creating a new stack via change-set", func(t *testing.T, e *env) {
		e.mustDeploy(t, options{express: true})
		e.wantParam(t, "CreateChangeSet", "DeploymentConfig.Mode", "EXPRESS")
	})
	run(t, "passes STANDARD mode in DeploymentConfig by default", func(t *testing.T, e *env) {
		e.mustDeploy(t, options{})
		e.wantParam(t, "CreateChangeSet", "DeploymentConfig.Mode", "STANDARD")
		e.wantNoParam(t, "CreateChangeSet", "DeploymentConfig.DisableRollback")
	})
	// Upstream's two tests of this use the direct method, G.2's; the change set is sent the same DeploymentConfig.
	run(t, "express mode with rollback=true passes DisableRollback: false", func(t *testing.T, e *env) {
		e.mustDeploy(t, options{express: true, rollback: RollbackEnabled})
		e.wantParam(t, "CreateChangeSet", "DeploymentConfig.Mode", "EXPRESS")
		e.wantParam(t, "CreateChangeSet", "DeploymentConfig.DisableRollback", "false")
	})
	run(t, "express mode without rollback does not pass DisableRollback", func(t *testing.T, e *env) {
		e.mustDeploy(t, options{express: true})
		e.wantNoParam(t, "CreateChangeSet", "DeploymentConfig.DisableRollback")
		e.wantNoParam(t, "ExecuteChangeSet", "DisableRollback")
	})
	run(t, "the rest of the request", func(t *testing.T, e *env) {
		e.mustDeploy(t, options{notificationARNs: []string{"arn:aws:sns:us-east-1:123456789012:topic"}})
		awsfake.WantParams(t, e.calls("CreateChangeSet")[0], map[string]string{
			"ChangeSetName":             "cdk-deploy-change-set",
			"Capabilities.member.1":     "CAPABILITY_IAM",
			"Capabilities.member.2":     "CAPABILITY_NAMED_IAM",
			"Capabilities.member.3":     "CAPABILITY_AUTO_EXPAND",
			"NotificationARNs.member.1": "arn:aws:sns:us-east-1:123456789012:topic",
			"TemplateBody":              "Description: Default start template in deploy-stack.test.ts\nResources:\n  MyResource:\n    Type: Test::Resource::Type\n    Properties:\n      Bar: Bar\n",
			"IncludeNestedStacks":       "true",
			"ImportExistingResources":   "false",
			"DeploymentConfig.Mode":     "STANDARD",
		})
		create := e.calls("CreateChangeSet")[0].Params
		id := strings.TrimPrefix(create.Get("Description"), "CDK Changeset for execution ")
		if id == create.Get("Description") || create.Get("ClientToken") != "create"+id {
			t.Errorf("Description %q and ClientToken %q, want the same ID in both", create.Get("Description"), create.Get("ClientToken"))
		}
		exec := e.calls("ExecuteChangeSet")[0].Params
		if exec.Get("StackName") != "withouterrors" || !strings.HasPrefix(exec.Get("ChangeSetName"), "arn:") || exec.Get("ClientRequestToken") != "exec"+id {
			t.Errorf("ExecuteChangeSet = %v, want the stack by name and the change set by ARN", exec)
		}
	})
}

func TestDeployStackRollbackAndReplacement(t *testing.T) {
	for _, tc := range []struct {
		status      string
		rollback    Rollback
		replacement bool
		want        string
	}{
		// From a failed state, deploying without rollback is possible as long as nothing is replaced.
		{"UPDATE_FAILED", RollbackDisabled, false, "*deploy.Deployed"},
		{"UPDATE_FAILED", RollbackDisabled, true, "*deploy.NeedsRollbackFirst"},
		// Any combination of UPDATE_FAILED and rollback always requires a rollback first.
		{"UPDATE_FAILED", RollbackEnabled, true, "*deploy.NeedsRollbackFirst"},
		{"UPDATE_FAILED", RollbackEnabled, false, "*deploy.NeedsRollbackFirst"},
		// From a stable state, any deployment with a replacement requires a regular deployment (--rollback).
		{"UPDATE_COMPLETE", RollbackDisabled, true, "*deploy.ReplacementRequiresRollback"},
	} {
		name := fmt.Sprintf("no-rollback and replacement is disadvised: %s rollback=%t replacement=%t", tc.status, tc.rollback == RollbackEnabled, tc.replacement)
		run(t, name, func(t *testing.T, e *env) {
			e.givenStackExists(func(s *awsfake.StackSetup) { s.Status = tc.status })
			e.givenTemplateIs(defaultTargetTemplate)
			e.givenChangeSetContainsReplacement(tc.replacement)
			res, err := e.deploy(t, options{rollback: tc.rollback, force: true})
			if got := typeName(res); err != nil || got != tc.want {
				t.Errorf("rollback %d, replacement %t: deploy() = %s, %v; want %s", tc.rollback, tc.replacement, got, err, tc.want)
			}
		})
	}

	// CloudFormation's RollbackStack isn't supported for stacks last deployed in express mode, so an express deployment never asks for a rollback first.
	// A replacement is refused before anything is executed, because CloudFormation rejects it on a stack with rollback disabled; express with rollback enabled opts back in.
	for _, tc := range []struct {
		name        string
		status      string
		rollback    Rollback
		replacement bool
		want        string
	}{
		{"express mode and replacement from a stable state: express, no explicit rollback", "UPDATE_COMPLETE", RollbackDefault, true, "*deploy.ReplacementRequiresRollback"},
		{"express mode and replacement from a stable state: express with rollback=true", "UPDATE_COMPLETE", RollbackEnabled, true, "*deploy.Deployed"},
		{"failed express stack does not route to rollback: express, no explicit rollback, no-replacement", "UPDATE_FAILED", RollbackDefault, false, "*deploy.Deployed"},
		{"failed express stack does not route to rollback: express, no explicit rollback, replacement", "UPDATE_FAILED", RollbackDefault, true, "*deploy.ReplacementRequiresRollback"},
		{"failed express stack does not route to rollback: express with rollback=true, no-replacement", "UPDATE_FAILED", RollbackEnabled, false, "*deploy.Deployed"},
		{"failed express stack does not route to rollback: express with rollback=true, replacement", "UPDATE_FAILED", RollbackEnabled, true, "*deploy.Deployed"},
	} {
		run(t, tc.name, func(t *testing.T, e *env) {
			e.givenStackExists(func(s *awsfake.StackSetup) { s.Status = tc.status })
			e.givenTemplateIs(defaultTargetTemplate)
			e.givenChangeSetContainsReplacement(tc.replacement)
			res, err := e.deploy(t, options{express: true, rollback: tc.rollback, force: true})
			if got := typeName(res); err != nil || got != tc.want {
				t.Errorf("deploy() = %s, %v; want %s", got, err, tc.want)
			}
		})
	}
	run(t, "express mode with a replacement submits nothing for execution", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.Status = "UPDATE_COMPLETE" })
		e.givenTemplateIs(defaultTargetTemplate)
		e.givenChangeSetContainsReplacement(true)
		res, err := e.deploy(t, options{express: true, force: true})
		if _, ok := res.(*ReplacementRequiresRollback); !ok || err != nil {
			t.Errorf("deploy() = %#v, %v; want *ReplacementRequiresRollback", res, err)
		}
		e.wantCalls(t, "ExecuteChangeSet", 0)
	})

	// A stack an express deployment left UPDATE_FAILED refuses a change set that would roll back or replaces a resource, whatever mode is asked for.
	for _, tc := range []struct {
		name        string
		status      string
		mode        types.DeploymentConfigMode // the stack's last deployment's
		express     bool
		rollback    Rollback
		replacement bool
		want        string // "refused", "deploys", "not-refused", or the result's type
	}{
		{"1: UF, stack E, req E, rollback unset, replacement -> ExpressStackFailPaused", "UPDATE_FAILED", "EXPRESS", true, RollbackDefault, true, "refused"},
		{"2: UF, stack E, req E, rollback on -> ExpressStackFailPaused", "UPDATE_FAILED", "EXPRESS", true, RollbackEnabled, false, "refused"},
		{"3: UF, stack E, req E, rollback off -> deploys", "UPDATE_FAILED", "EXPRESS", true, RollbackDisabled, false, "deploys"},
		{"4: UF, stack E, req E, rollback unset -> deploys", "UPDATE_FAILED", "EXPRESS", true, RollbackDefault, false, "deploys"},
		// Upstream's row 5 is rollback null, which is unset here too.
		{"6: UF, stack E, req S, rollback unset -> ExpressStackFailPaused", "UPDATE_FAILED", "EXPRESS", false, RollbackDefault, false, "refused"},
		{"7: UC, stack E, req E, rollback on, replacement -> deploys", "UPDATE_COMPLETE", "EXPRESS", true, RollbackEnabled, true, "deploys"},
		{"8: URF, stack E, req E, rollback on -> not ExpressStackFailPaused", "UPDATE_ROLLBACK_FAILED", "EXPRESS", true, RollbackEnabled, false, "not-refused"},
		{"9: CF, stack E, req E, rollback on -> not ExpressStackFailPaused", "CREATE_FAILED", "EXPRESS", true, RollbackEnabled, false, "not-refused"},
		{"10: UF, stack -, req S, rollback unset -> previous result failpaused-need-rollback-first", "UPDATE_FAILED", "", false, RollbackDefault, false, "*deploy.NeedsRollbackFirst"},
		{"11: UF, stack S, req E, rollback on -> not ExpressStackFailPaused", "UPDATE_FAILED", "STANDARD", true, RollbackEnabled, false, "not-refused"},
		{"12: UC, stack S, req S, rollback unset, replacement -> deploys", "UPDATE_COMPLETE", "STANDARD", false, RollbackDefault, true, "deploys"},
	} {
		run(t, tc.name, func(t *testing.T, e *env) {
			e.givenStackExists(func(s *awsfake.StackSetup) {
				s.Status = tc.status
				if tc.mode != "" {
					s.DeploymentConfig = &types.DeploymentConfig{Mode: tc.mode}
				}
			})
			e.givenTemplateIs(defaultTargetTemplate)
			e.givenChangeSetContainsReplacement(tc.replacement)
			res, err := e.deploy(t, options{express: tc.express, rollback: tc.rollback, force: true})
			wantExpressStackFailPaused(t, e, tc.want, tc.replacement, res, err)
		})
	}
}

// wantExpressStackFailPaused checks a deployment's outcome against want, as upstream's ExpressStackFailPaused tables do: "refused" is ExpressStackFailPaused, with the advice for a replacement or not, and nothing executed; "deploys" is the stack deployed; "not-refused" is anything else; and otherwise want is the result's type.
func wantExpressStackFailPaused(t *testing.T, e *env, want string, replacement bool, res Result, err error) {
	t.Helper()
	ce, _ := errors.AsType[*cdkerr.Error](err)
	refused := ce != nil && ce.Code == "ExpressStackFailPaused"
	switch want {
	case "refused":
		advice := "cdk deploy --express --no-rollback"
		if replacement {
			advice = "--method=direct --no-rollback"
		}
		if !refused || ce.Kind != cdkerr.KindToolkit || !strings.Contains(ce.Msg, advice) {
			t.Errorf("deploy() = %s, %v; want ExpressStackFailPaused advising %s", typeName(res), err, advice)
		}
		e.wantCalls(t, "ExecuteChangeSet", 0)
	case "deploys":
		if _, ok := res.(*Deployed); !ok || err != nil {
			t.Errorf("deploy() = %s, %v; want *Deployed", typeName(res), err)
		}
		e.wantCalls(t, "ExecuteChangeSet", 1)
	case "not-refused":
		if refused {
			t.Errorf("deploy() = %v, want no ExpressStackFailPaused", err)
		}
	default:
		if got := typeName(res); err != nil || got != want {
			t.Errorf("deploy() = %s, %v; want %s", got, err, want)
		}
	}
}

func typeName(r Result) string {
	switch r.(type) {
	case *Deployed:
		return "*deploy.Deployed"
	case *NeedsRollbackFirst:
		return "*deploy.NeedsRollbackFirst"
	case *ReplacementRequiresRollback:
		return "*deploy.ReplacementRequiresRollback"
	}
	return "<nil>"
}

func TestDeployStackImportFailure(t *testing.T) {
	const autoImport = "CloudFormation is attempting to import some resources because they already exist in your account. The resources must have the DeletionPolicy attribute set to 'Retain' or 'RetainExceptOnCreate' in the template for successful import. The affected resources are "
	run(t, "enhances error message with construct paths when changeset fails", func(t *testing.T, e *env) {
		stack := writeStack(t, "import-error-stack", `{"Resources": {
			"DashboardsMyRoleABC123": {"Type": "AWS::IAM::Role", "Metadata": {"aws:cdk:path": "import-error-stack/Dashboards/MyRole/Resource"}},
			"AnotherResourceABC123": {"Type": "AWS::S3::Bucket", "Metadata": {"aws:cdk:path": "import-error-stack/MyService/AnotherResource/Resource"}}}}`, "")
		e.givenStackExists(nil)
		e.m.OverrideNextChangeSetStatus("FAILED", autoImport+"DashboardsMyRoleABC123 ({RoleName=CloudWatchDashboards}), AnotherResourceABC123 ({BucketName=my-bucket})", "UNAVAILABLE")
		_, err := e.deploy(t, options{stack: stack, changeSet: ChangeSetOptions{ImportExistingResources: true}})
		const want = "Failed to create change set cdk-deploy-change-set:\n" +
			"import-error-stack/Dashboards/MyRole/Resource  (DashboardsMyRoleABC123)\n" +
			"  Automatic import of existing resource DashboardsMyRoleABC123 ({RoleName=CloudWatchDashboards}) needs a DeletionPolicy of\n" +
			"  'Retain' or 'RetainExceptOnCreate'. Set the removal policy to 'RemovalPolicy.RETAIN' or\n" +
			"  'RemovalPolicy.RETAIN_ON_UPDATE_OR_DELETE' (See\n" +
			"  https://docs.aws.amazon.com/cdk/v2/guide/resources.html#resources-removal)\n" +
			"\n" +
			"import-error-stack/MyService/AnotherResource/Resource  (AnotherResourceABC123)\n" +
			"  Automatic import of existing resource AnotherResourceABC123 ({BucketName=my-bucket}) needs a DeletionPolicy of 'Retain'\n" +
			"  or 'RetainExceptOnCreate'. Set the removal policy to 'RemovalPolicy.RETAIN' or\n" +
			"  'RemovalPolicy.RETAIN_ON_UPDATE_OR_DELETE' (See\n" +
			"  https://docs.aws.amazon.com/cdk/v2/guide/resources.html#resources-removal)"
		if err == nil || err.Error() != want {
			t.Errorf("error =\n%v\nwant\n%s", err, want)
		}
	})
	run(t, "falls back to logical ID when no construct path metadata exists", func(t *testing.T, e *env) {
		stack := writeStack(t, "import-error-no-metadata", `{"Resources": {"MyRoleF4B2B07F": {"Type": "AWS::IAM::Role"}}}`, "")
		e.m.CreateStackSync(awsfake.StackSetup{Name: "import-error-no-metadata", TemplateBody: defaultStartTemplate})
		e.m.OverrideNextChangeSetStatus("FAILED", autoImport+"MyRoleF4B2B07F ({RoleName=MyRole})", "UNAVAILABLE")
		_, err := e.deploy(t, options{stack: stack, changeSet: ChangeSetOptions{ImportExistingResources: true}})
		wantErrorMatching(t, err, `import.*MyRoleF4B2B07F`)
	})
}

func TestDeployStackExecuteExisting(t *testing.T) {
	run(t, "execute-change-set describes and executes an existing change set", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		e.givenChangeSetExists(awsfake.ChangeSetSetup{Name: "MyChangeSet", Status: "CREATE_COMPLETE"})
		e.mustDeploy(t, options{execute: "MyChangeSet"})
		e.wantCalls(t, "ExecuteChangeSet", 1)
		e.wantCalls(t, "CreateChangeSet", 0)
	})
	run(t, "execute-change-set throws if change set is not ready", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		e.givenChangeSetExists(awsfake.ChangeSetSetup{Name: "MyChangeSet", Status: "CREATE_IN_PROGRESS", StatusReason: "doing stuff"})
		_, err := e.deploy(t, options{execute: "MyChangeSet"})
		wantErrorMatching(t, err, `still being created`)
	})
	run(t, "execute-change-set throws if change set failed", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		e.givenChangeSetExists(awsfake.ChangeSetSetup{Name: "MyChangeSet", Status: "FAILED", StatusReason: "some reason"})
		_, err := e.deploy(t, options{execute: "MyChangeSet"})
		wantErrorMatching(t, err, `Failed to create change set`)
	})
	run(t, "executes an existing change set without creating a new one", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		e.givenChangeSetExists(awsfake.ChangeSetSetup{Name: "my-change-set", Status: "CREATE_COMPLETE", Changes: []types.Change{{Type: types.ChangeTypeResource}}})
		e.mustDeploy(t, options{execute: "my-change-set"})
		e.wantCalls(t, "CreateChangeSet", 0)
		e.wantCalls(t, "ExecuteChangeSet", 1)
	})
	run(t, "reports the diagnosis when change set failed to create", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		e.givenChangeSetExists(awsfake.ChangeSetSetup{Name: "my-change-set", Status: "FAILED", StatusReason: "Something went wrong"})
		_, err := e.deploy(t, options{execute: "my-change-set"})
		wantErrorMatching(t, err, `Failed to create change set my-change-set[\s\S]*Something went wrong`)
	})
	run(t, "throws when change set is in CREATE_PENDING status", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		e.givenChangeSetExists(awsfake.ChangeSetSetup{Name: "my-change-set", Status: "CREATE_PENDING"})
		_, err := e.deploy(t, options{execute: "my-change-set"})
		wantErrorMatching(t, err, `still being created.*CREATE_PENDING`)
	})
	run(t, "throws without reason when status reason is absent", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		e.givenChangeSetExists(awsfake.ChangeSetSetup{Name: "my-change-set", Status: "DELETE_COMPLETE"})
		_, err := e.deploy(t, options{execute: "my-change-set"})
		wantErrorMatching(t, err, `cannot be executed \(DELETE_COMPLETE\)$`)
	})
	run(t, "returns replacement-requires-rollback when change set has replacement and rollback is disabled", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		e.givenChangeSetExists(awsfake.ChangeSetSetup{Name: "my-change-set", Status: "CREATE_COMPLETE", Changes: []types.Change{replacementChange()}})
		res, err := e.deploy(t, options{execute: "my-change-set", rollback: RollbackDisabled})
		if _, ok := res.(*ReplacementRequiresRollback); !ok || err != nil {
			t.Errorf("deploy() = %#v, %v; want *ReplacementRequiresRollback", res, err)
		}
		e.wantCalls(t, "ExecuteChangeSet", 0)
		// The change set isn't this deployment's, so it stays.
		e.wantCalls(t, "DeleteChangeSet", 0)
	})
	for _, tc := range []struct {
		name        string
		disable     bool // the change set's recorded DisableRollback
		rollback    Rollback
		replacement bool
		want        string
	}{
		{"13: recorded DisableRollback false, caller rollback off -> ExpressStackFailPaused", false, RollbackDisabled, false, "refused"},
		{"14: recorded DisableRollback true, caller rollback on, no replacement -> deploys", true, RollbackEnabled, false, "deploys"},
		{"15: recorded DisableRollback true, replacement -> ExpressStackFailPaused", true, RollbackDefault, true, "refused"},
	} {
		run(t, "existing express change set on a stuck express stack: "+tc.name, func(t *testing.T, e *env) {
			e.givenStackExists(func(s *awsfake.StackSetup) {
				s.Status = "UPDATE_FAILED"
				s.DeploymentConfig = &types.DeploymentConfig{Mode: types.DeploymentConfigModeExpress}
			})
			change := updateChange()
			if tc.replacement {
				change = replacementChange()
			}
			e.givenChangeSetExists(awsfake.ChangeSetSetup{Name: "my-change-set", Status: "CREATE_COMPLETE", Changes: []types.Change{change}, DeploymentConfig: &types.DeploymentConfig{Mode: types.DeploymentConfigModeExpress, DisableRollback: aws.Bool(tc.disable)}})
			res, err := e.deploy(t, options{execute: "my-change-set", rollback: tc.rollback})
			wantExpressStackFailPaused(t, e, tc.want, tc.replacement, res, err)
		})
	}
	run(t, "17: UC, stack S, existing standard change set with a replacement, req E, rollback unset -> deploys", func(t *testing.T, e *env) {
		// CloudFormation rolls this back, so the replacement guard must not fire.
		e.givenStackExists(func(s *awsfake.StackSetup) {
			s.DeploymentConfig = &types.DeploymentConfig{Mode: types.DeploymentConfigModeStandard}
		})
		e.givenChangeSetExists(awsfake.ChangeSetSetup{Name: "my-change-set", Status: "CREATE_COMPLETE", Changes: []types.Change{replacementChange()}, DeploymentConfig: &types.DeploymentConfig{Mode: types.DeploymentConfigModeStandard, DisableRollback: aws.Bool(false)}})
		e.mustDeploy(t, options{execute: "my-change-set", express: true})
		e.wantCalls(t, "ExecuteChangeSet", 1)
	})
	run(t, "is never skipped by canSkipDeploy", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		e.givenChangeSetExists(awsfake.ChangeSetSetup{Name: "my-change-set", Status: "CREATE_COMPLETE", Changes: []types.Change{{Type: types.ChangeTypeResource}}})
		e.mustDeploy(t, options{execute: "my-change-set"})
		e.wantCalls(t, "ExecuteChangeSet", 1)
	})
}

// failingStack is upstream's FAILING_STACK, whose resource the model fails.
func failingStack(t *testing.T) *cloudassembly.Stack {
	return writeStack(t, "freshstack", `{"Resources": {"Bad": {"Type": "Test::Fake::Resource", "Properties": {"Fail": true}}}}`, "")
}

func TestDeployStackErrorSurfacing(t *testing.T) {
	// The change-set cases of deploy-stack-error-surfacing.test.ts; the direct ones are G.2's.
	wantDiagnosed := func(t *testing.T, err error, pattern string) {
		t.Helper()
		wantErrorMatching(t, err, pattern)
		if err != nil && strings.Contains(err.Error(), "does not hold a stack") {
			t.Errorf("error = %v, want no internal NoStack error", err)
		}
		if !errors.Is(err, cdkerr.ErrDeployment) {
			t.Errorf("error = %#v, want a deployment error", err)
		}
	}
	run(t, "a failing change-set deployment of a new stack reports the CloudFormation failure rather than an internal NoStack error", func(t *testing.T, e *env) {
		_, err := e.deploy(t, options{stack: failingStack(t)})
		wantDiagnosed(t, err, `freshstack/Bad|ROLLBACK_COMPLETE`)
	})
	run(t, "a failing change-set deployment of a new stack reports the CloudFormation failure when rollback is disabled", func(t *testing.T, e *env) {
		_, err := e.deploy(t, options{stack: failingStack(t), rollback: RollbackDisabled})
		wantDiagnosed(t, err, `freshstack/Bad|CREATE_FAILED`)
	})
	run(t, "a failing update of an existing stack still reports the CloudFormation failure", func(t *testing.T, e *env) {
		e.m.CreateStackSync(awsfake.StackSetup{Name: "freshstack"})
		_, err := e.deploy(t, options{stack: failingStack(t)})
		wantDiagnosed(t, err, `freshstack/Bad|UPDATE_ROLLBACK_COMPLETE`)
	})
	run(t, "a failed lookup while diagnosing leaves the deployment error intact", func(t *testing.T, e *env) {
		// Describing the stack fails once the deployment has failed, so the diagnosis can't read it.
		settled := false
		e.f.Handle("DescribeStacks", func(c awsfake.Call) awsfake.Response {
			if settled {
				return awsfake.Response{Status: http.StatusBadRequest, Body: `<ErrorResponse><Error><Type>Sender</Type><Code>Throttling</Code><Message>Rate exceeded</Message></Error><RequestId>1</RequestId></ErrorResponse>`}
			}
			r := e.m.Serve(c)
			settled = strings.Contains(r.Body, "<StackStatus>ROLLBACK_COMPLETE</StackStatus>")
			return r
		})
		_, err := e.deploy(t, options{stack: failingStack(t)})
		wantErrorMatching(t, err, `ROLLBACK_COMPLETE`)
		if err != nil && strings.Contains(err.Error(), "Rate exceeded") {
			t.Errorf("error = %v, want the deployment's, not the lookup's", err)
		}
		if !errors.Is(err, cdkerr.ErrDeployment) {
			t.Errorf("error = %#v, want a deployment error", err)
		}
		if !e.hasMessage(iohost.LevelDebug, "Rate exceeded") {
			t.Errorf("messages = %+v, want the lookup's failure in a debug message", e.rec.Messages())
		}
	})
}

func TestDeployStackEventPollFailures(t *testing.T) {
	// The change-set case of deploy-stack-event-poll-failures.test.ts.
	run(t, "a successful change-set deployment is not failed by a throttled stack event poll", func(t *testing.T, e *env) {
		e.f.OnError("DescribeStackEvents", http.StatusBadRequest, `<ErrorResponse><Error><Type>Sender</Type><Code>Throttling</Code><Message>Rate exceeded</Message></Error><RequestId>1</RequestId></ErrorResponse>`)
		e.mustDeploy(t, options{})
		if !e.hasMessage(iohost.LevelWarn, "the event log may be incomplete") {
			t.Errorf("messages = %+v, want the warning", e.rec.Messages())
		}
	})
}

func TestDeployStackPollingInterval(t *testing.T) {
	// The deployStack cases of deploy-stack-polling-interval.test.ts, which upstream tests on the direct method with the monitor and waiter mocked; here, by when the stack's events and status are read after the change set is executed.
	pollTimes := func(e *env) (executed *time.Time, events, stacks *[]time.Duration) {
		executed, events, stacks = new(time.Time), new([]time.Duration), new([]time.Duration)
		e.f.Handle("ExecuteChangeSet", func(c awsfake.Call) awsfake.Response {
			*executed = time.Now()
			return e.m.Serve(c)
		})
		e.f.Handle("DescribeStackEvents", func(c awsfake.Call) awsfake.Response {
			if !executed.IsZero() {
				*events = append(*events, time.Since(*executed))
			}
			return e.m.Serve(c)
		})
		e.f.Handle("DescribeStacks", func(c awsfake.Call) awsfake.Response {
			if !executed.IsZero() {
				*stacks = append(*stacks, time.Since(*executed))
			}
			return e.m.Serve(c)
		})
		return executed, events, stacks
	}
	run(t, "passes stackEventPollingInterval to the monitor and as the stabilization interval", func(t *testing.T, e *env) {
		_, events, stacks := pollTimes(e)
		e.mustDeploy(t, options{pollingInterval: 10 * time.Second})
		// The status is read at once, in progress, then 10 s later, complete; the monitor's first poll is at 10 s too.
		if len(*stacks) < 2 || (*stacks)[1]-(*stacks)[0] != 10*time.Second {
			t.Errorf("status read at %v after execution, want reads 10s apart", *stacks)
		}
		if len(*events) == 0 || (*events)[0] < 10*time.Second {
			t.Errorf("events read at %v after execution, want the first at 10s or later", *events)
		}
	})
	run(t, "monitor defaults to 2 second polling, and stabilization to 5, when stackEventPollingInterval is not set", func(t *testing.T, e *env) {
		_, events, stacks := pollTimes(e)
		e.mustDeploy(t, options{})
		if len(*stacks) < 2 || (*stacks)[1]-(*stacks)[0] != 5*time.Second {
			t.Errorf("status read at %v after execution, want reads 5s apart", *stacks)
		}
		if len(*events) == 0 || (*events)[0] != 2*time.Second {
			t.Errorf("events read at %v after execution, want the first at 2s", *events)
		}
	})
}

// Tests of the fixes, and of what the steps add to upstream's.

func TestLookup(t *testing.T) {
	run(t, "a stack whose creation failed is deleted before its parameters are resolved", func(t *testing.T, e *env) {
		// With deployed values kept, the default, a parameter resolved against the failed stack would be sent as UsePreviousValue in a CREATE change set, which CloudFormation rejects.
		stack := writeStack(t, "withouterrors", `{"Parameters": {"P": {"Type": "String", "Default": "d"}}, "Resources": {"R": {"Type": "Test::Resource::Type"}}}`, "")
		e.givenStackExists(func(s *awsfake.StackSetup) {
			s.Status = "ROLLBACK_COMPLETE"
			s.Parameters = []types.Parameter{{ParameterKey: aws.String("P"), ParameterValue: aws.String("old")}}
		})
		e.mustDeploy(t, options{stack: stack})
		e.wantParam(t, "CreateChangeSet", "ChangeSetType", "CREATE")
		for k := range e.calls("CreateChangeSet")[0].Params {
			if strings.HasPrefix(k, "Parameters.") {
				t.Errorf("CreateChangeSet sent %s, want no parameters", k)
			}
		}
	})
	run(t, "a stack being deleted is waited for, then created", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		if _, err := e.cfn.DeleteStack(t.Context(), &cloudformation.DeleteStackInput{StackName: aws.String("withouterrors")}); err != nil {
			t.Fatal(err)
		}
		e.mustDeploy(t, options{})
		e.wantParam(t, "CreateChangeSet", "ChangeSetType", "CREATE")
		if s, ok := e.m.Stack("withouterrors"); !ok || s.Status != "CREATE_COMPLETE" {
			t.Errorf("stack = %+v, want it created", s)
		}
	})
	run(t, "a failed stack that isn't deleted", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.Status = "ROLLBACK_COMPLETE" })
		e.f.On("DeleteStack", awsfake.QueryResponse("DeleteStack", &cloudformation.DeleteStackOutput{}))
		_, err := Lookup(t.Context(), e.cfn, e.io, "withouterrors", 0)
		if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.DeploymentCode != "FailedStackCleanupFailed" {
			t.Errorf("Lookup() error = %#v, want FailedStackCleanupFailed", err)
		}
	})
}

func TestLegacyAssets(t *testing.T) {
	run(t, "a stack with legacy asset metadata is refused before anything is sent", func(t *testing.T, e *env) {
		// CDK v1 apps describe assets in metadata; publishing them isn't ported (EE-3).
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "old.template.json"), []byte(defaultTargetTemplate), 0o644); err != nil {
			t.Fatal(err)
		}
		manifest := `{"version": "54.0.0", "artifacts": {"old": {"type": "aws:cloudformation:stack", "environment": "aws://123456789/bermuda-triangle-1337", "properties": {"templateFile": "old.template.json"},
			"metadata": {"/old": [{"type": "aws:cdk:asset", "data": {"packaging": "file", "id": "abc", "path": "asset.abc", "sourceHash": "abc", "s3BucketParameter": "B", "s3KeyParameter": "K", "artifactHashParameter": "H"}}]}}}}`
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		a, err := cloudassembly.Load(dir, cloudassembly.LoadOptions{})
		if err != nil {
			t.Fatal(err)
		}
		_, err = e.prepare(t, options{stack: a.Stacks()[0]})
		if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Code != "LegacyAssetsNotSupported" {
			t.Errorf("prepare() error = %#v, want LegacyAssetsNotSupported", err)
		}
		e.wantCalls(t, "CreateChangeSet", 0)
	})
}

func TestRollbackEnabled(t *testing.T) {
	// The diagnoser is told an express deployment with the default doesn't roll back, where upstream tells it it does (G.1-D4).
	for _, tc := range []struct {
		r       Rollback
		express bool
		want    bool
	}{
		{RollbackDefault, false, true},
		{RollbackDefault, true, false},
		{RollbackEnabled, true, true},
		{RollbackDisabled, false, false},
	} {
		if got := tc.r.enabled(tc.express); got != tc.want {
			t.Errorf("Rollback(%d).enabled(%t) = %t, want %t", tc.r, tc.express, got, tc.want)
		}
	}
}

func TestChangeSetNameReuse(t *testing.T) {
	run(t, "a change set of the name that failed to delete fails the deployment", func(t *testing.T, e *env) {
		// Upstream counts it as gone, then fails to create a change set of the same name (G.1-D5).
		e.givenStackExists(nil)
		e.givenChangeSetExists(awsfake.ChangeSetSetup{Name: DefaultChangeSetName, Status: "DELETE_FAILED", StatusReason: "nested stack is in use"})
		e.f.On("DeleteChangeSet", awsfake.QueryResponse("DeleteChangeSet", &cloudformation.DeleteChangeSetOutput{}))
		_, err := e.deploy(t, options{})
		if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.DeploymentCode != "ChangeSetDeleteFailed" || !strings.Contains(e.Msg, "nested stack is in use") {
			t.Errorf("deploy() error = %#v, want ChangeSetDeleteFailed with the reason", err)
		}
		e.wantCalls(t, "CreateChangeSet", 0)
	})
	run(t, "the change set that was prepared is the one executed", func(t *testing.T, e *env) {
		// Another deployment of the stack, while this one waits for approval, replaces its change set; executing by ARN doesn't execute the replacement (G.1-D6).
		e.givenStackExists(nil)
		first, err := e.prepare(t, options{})
		if err != nil {
			t.Fatal(err)
		}
		second, err := e.prepare(t, options{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := first.Execute(t.Context()); err == nil {
			t.Error("Execute() of the replaced change set succeeded, want ChangeSetNotFound")
		}
		if s, _ := e.m.Stack("withouterrors"); len(s.ChangeSets) != 1 || s.ChangeSets[0].ID != second.ARN() {
			t.Errorf("change sets = %+v, want the second, unexecuted", s.ChangeSets)
		}
	})
}

func TestTerminationProtectionAtExecution(t *testing.T) {
	stack := func(t *testing.T) *cloudassembly.Stack {
		return writeStack(t, "termination-protection", defaultStartTemplate, `, "terminationProtection": true`)
	}
	run(t, "a declined new stack with termination protection is cleaned up", func(t *testing.T, e *env) {
		// Upstream protects the REVIEW_IN_PROGRESS stack when it creates the change set, and cleaning it up then fails (G.1-D7).
		cs, err := e.prepare(t, options{stack: stack(t)})
		if err != nil {
			t.Fatal(err)
		}
		e.wantCalls(t, "UpdateTerminationProtection", 0)
		if err := cs.Cleanup(t.Context()); err != nil {
			t.Fatalf("Cleanup() = %v", err)
		}
		if s, ok := e.m.Stack("termination-protection"); ok {
			t.Errorf("stack = %+v, want it deleted", s)
		}
	})
	run(t, "--no-execute leaves termination protection alone", func(t *testing.T, e *env) {
		e.mustDeploy(t, options{stack: stack(t), noExecute: true})
		e.wantCalls(t, "UpdateTerminationProtection", 0)
	})
	run(t, "a change set without changes still sets termination protection when executed", func(t *testing.T, e *env) {
		e.m.CreateStackSync(awsfake.StackSetup{Name: "termination-protection", TemplateBody: defaultStartTemplate})
		if d := e.mustDeploy(t, options{stack: stack(t)}); !d.NoOp {
			t.Error("NoOp = false, want true")
		}
		e.wantParam(t, "UpdateTerminationProtection", "EnableTerminationProtection", "true")
	})
}

func TestCleanup(t *testing.T) {
	run(t, "a change set that fails is deleted, with the stack it created", func(t *testing.T, e *env) {
		e.m.OverrideNextChangeSetStatus("FAILED", "Something went wrong", "UNAVAILABLE")
		if _, err := e.prepare(t, options{}); err == nil {
			t.Fatal("prepare succeeded, want it to fail")
		}
		if s, ok := e.m.Stack("withouterrors"); ok {
			t.Errorf("stack = %+v, want it deleted", s)
		}
	})
	run(t, "a stack holding someone else's change set stays", func(t *testing.T, e *env) {
		cs, err := e.prepare(t, options{})
		if err != nil {
			t.Fatal(err)
		}
		e.givenChangeSetExists(awsfake.ChangeSetSetup{Name: "theirs", Type: "CREATE", Status: "CREATE_COMPLETE"})
		if err := cs.Cleanup(t.Context()); err != nil {
			t.Fatal(err)
		}
		s, ok := e.m.Stack("withouterrors")
		if !ok || s.Status != "REVIEW_IN_PROGRESS" || len(s.ChangeSets) != 1 || s.ChangeSets[0].Name != "theirs" {
			t.Errorf("stack = %+v, want it kept with the other change set", s)
		}
	})
	run(t, "an existing stack stays", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		cs, err := e.prepare(t, options{})
		if err != nil {
			t.Fatal(err)
		}
		if err := cs.Cleanup(t.Context()); err != nil {
			t.Fatal(err)
		}
		if s, ok := e.m.Stack("withouterrors"); !ok || s.Status != "CREATE_COMPLETE" || len(s.ChangeSets) != 0 {
			t.Errorf("stack = %+v, want it kept, without change sets", s)
		}
		e.wantCalls(t, "DeleteStack", 0)
	})
	run(t, "after execution, and a second time, it does nothing", func(t *testing.T, e *env) {
		cs, err := e.prepare(t, options{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cs.Execute(t.Context()); err != nil {
			t.Fatal(err)
		}
		before := len(e.calls("DeleteChangeSet"))
		if err := cs.Cleanup(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := len(e.calls("DeleteChangeSet")); got != before {
			t.Errorf("Cleanup() after Execute called DeleteChangeSet")
		}
	})
}

func TestCancellation(t *testing.T) {
	run(t, "a cancelled wait for the change set still cleans up", func(t *testing.T, e *env) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := e.prepare(t, options{ctx: ctx})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("prepare() error = %v, want the context's", err)
		}
		if s, ok := e.m.Stack("withouterrors"); ok {
			t.Errorf("stack = %+v, want the change set and its stack deleted", s)
		}
	})
	run(t, "a cancelled wait for the deployment returns the context's error", func(t *testing.T, e *env) {
		cs, err := e.prepare(t, options{})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		// Delay the deployment beyond the deadline: the stack's status reads in progress until then.
		e.f.Handle("DescribeStacks", func(c awsfake.Call) awsfake.Response {
			r := e.m.Serve(c)
			if ctx.Err() == nil {
				r.Body = strings.Replace(r.Body, "<StackStatus>CREATE_COMPLETE</StackStatus>", "<StackStatus>CREATE_IN_PROGRESS</StackStatus>", 1)
			}
			return r
		})
		_, err = cs.Execute(ctx)
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, cdkerr.ErrDeployment) {
			t.Errorf("Execute() error = %v, want the context's", err)
		}
		// G.10-D1: the deployment goes on, so the error says where the stack was.
		if err == nil || !strings.Contains(err.Error(), "stopped waiting for stack withouterrors, last seen CREATE_IN_PROGRESS") {
			t.Errorf("Execute() error = %v, want it to say the stack was last seen CREATE_IN_PROGRESS", err)
		}
		wantNoCallsAfter(t, e.f)
	})
	run(t, "a cancelled wait for the change set leaves nothing happening after return", func(t *testing.T, e *env) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := e.prepare(t, options{ctx: ctx}); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "waiting for change set") {
			t.Errorf("prepare() error = %v, want the context's, naming the change set", err)
		}
		wantNoCallsAfter(t, e.f)
	})
	run(t, "a host failing a message after the change set is created cleans it up", func(t *testing.T, e *env) {
		// Gap 6 of G.10's audit: a host that honours its context fails messages once it is cancelled.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		e.io = iohelper.New(&cancelHost{Host: e.rec, want: "Initiated creation of changeset", cancel: cancel, fail: true}, iohost.ActionDeploy)
		if _, err := e.prepare(t, options{ctx: ctx}); !errors.Is(err, context.Canceled) {
			t.Errorf("prepare() error = %v, want the context's", err)
		}
		if s, ok := e.m.Stack("withouterrors"); ok {
			t.Errorf("stack = %+v, want the change set and its stack deleted", s)
		}
		wantNoCallsAfter(t, e.f)
	})
	run(t, "a host failing a message after the change set is created keeps it with NoExecute", func(t *testing.T, e *env) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		e.io = iohelper.New(&cancelHost{Host: e.rec, want: "Initiated creation of changeset", cancel: cancel, fail: true}, iohost.ActionDeploy)
		if _, err := e.prepare(t, options{ctx: ctx, noExecute: true}); !errors.Is(err, context.Canceled) {
			t.Errorf("prepare() error = %v, want the context's", err)
		}
		if s, ok := e.m.Stack("withouterrors"); !ok || len(s.ChangeSets) != 1 {
			t.Errorf("stack = %+v, want it holding the change set NoExecute keeps", s)
		}
	})
	run(t, "a change set creation cancelled mid-flight is still cleaned up", func(t *testing.T, e *env) {
		// G.10-D4: sent whole, so Prepare has the change set's ARN to clean up with.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		e.f.Handle("CreateChangeSet", func(c awsfake.Call) awsfake.Response {
			cancel()
			return e.m.Serve(c)
		})
		if _, err := e.prepare(t, options{ctx: ctx}); !errors.Is(err, context.Canceled) {
			t.Errorf("prepare() error = %v, want the context's", err)
		}
		if s, ok := e.m.Stack("withouterrors"); ok {
			t.Errorf("stack = %+v, want the change set and its stack deleted", s)
		}
		wantNoCallsAfter(t, e.f)
	})
	run(t, "an execution cancelled mid-flight counts as started", func(t *testing.T, e *env) {
		// G.10-D4: the caller knows the change set was executed, so Cleanup leaves it alone.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		cs, err := e.prepare(t, options{ctx: ctx})
		if err != nil {
			t.Fatal(err)
		}
		e.f.Handle("ExecuteChangeSet", func(c awsfake.Call) awsfake.Response {
			cancel()
			return e.m.Serve(c)
		})
		if _, err := cs.Execute(ctx); !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "stopped waiting for stack withouterrors") {
			t.Errorf("Execute() error = %v, want the context's, from the wait", err)
		}
		if err := cs.Cleanup(ctx); err != nil || len(e.calls("DeleteChangeSet")) != 0 {
			t.Errorf("Cleanup() = %v, with %d calls to DeleteChangeSet; want nothing done for an executed change set", err, len(e.calls("DeleteChangeSet")))
		}
		wantNoCallsAfter(t, e.f)
	})
	run(t, "a cancellation while termination protection is set still executes the change set", func(t *testing.T, e *env) {
		// G.10-D4: the protection and the execution are one unit, or a new stack's shell would be protected and Cleanup couldn't delete it.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stack := writeStack(t, "withouterrors", defaultStartTemplate, `, "terminationProtection": true`)
		cs, err := e.prepare(t, options{ctx: ctx, stack: stack})
		if err != nil {
			t.Fatal(err)
		}
		e.f.Handle("UpdateTerminationProtection", func(c awsfake.Call) awsfake.Response {
			cancel()
			return e.m.Serve(c)
		})
		if _, err := cs.Execute(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("Execute() error = %v, want the context's", err)
		}
		if n := len(e.calls("ExecuteChangeSet")); n != 1 {
			t.Errorf("%d calls to ExecuteChangeSet, want the execution sent with the protection", n)
		}
	})
	run(t, "a change set still being computed when cancelled is left, with a warning", func(t *testing.T, e *env) {
		// G.10-D5: CloudFormation refuses to delete it, so it stays on the stack.
		e.m.OverrideNextChangeSetStatus("CREATE_IN_PROGRESS", "", "UNAVAILABLE")
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if _, err := e.prepare(t, options{ctx: ctx}); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("prepare() error = %v, want the context's", err)
		}
		found := false
		for _, m := range e.rec.Messages() {
			if m.Level == iohost.LevelWarn && strings.Contains(m.Text, "so it is left on stack withouterrors; delete it, or it goes when a change set is next executed on the stack") {
				found = true
			}
		}
		if !found {
			t.Errorf("messages = %+v, want the warning that the change set is left", e.rec.Messages())
		}
		wantNoCallsAfter(t, e.f)
	})
	run(t, "a failed stack's deletion in Lookup cancelled mid-flight is waited for no longer", func(t *testing.T, e *env) {
		// G.10-D4: the deletion is sent whole, so the error is the wait's, naming the stack.
		e.givenStackExists(func(s *awsfake.StackSetup) { s.Status = "ROLLBACK_COMPLETE" })
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		e.f.Handle("DeleteStack", func(c awsfake.Call) awsfake.Response {
			cancel()
			return e.m.Serve(c)
		})
		_, err := Lookup(ctx, e.cfn, e.io, "withouterrors", 0)
		if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "stopped waiting for stack withouterrors") {
			t.Errorf("Lookup() error = %v, want the context's, from the wait", err)
		}
	})
	run(t, "a cancelled stack deletion in Lookup returns the context's error", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.Status = "DELETE_IN_PROGRESS" })
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := Lookup(ctx, e.cfn, e.io, "withouterrors", 0)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Lookup() error = %v, want the context's", err)
		}
	})
}

// cancelHost is a host that cancels a context when it is sent a message containing want, and with fail, fails that message and every later one with the context's error, as a host that honours its context does.
type cancelHost struct {
	iohost.Host
	want   string
	cancel context.CancelFunc
	fail   bool
}

func (h *cancelHost) Notify(ctx context.Context, msg iohost.Message) error {
	if strings.Contains(msg.Text, h.want) {
		h.cancel()
	}
	if h.fail && ctx.Err() != nil {
		return ctx.Err()
	}
	return h.Host.Notify(ctx, msg)
}

// wantNoCallsAfter fails the test if any call reaches the fake after the step returned, in a synctest bubble: a goroutine left polling or cleaning up would make one (G.10-D6).
func wantNoCallsAfter(t *testing.T, f *awsfake.Server) {
	t.Helper()
	n := len(f.Calls())
	time.Sleep(time.Hour)
	if got := len(f.Calls()); got != n {
		t.Errorf("%d calls after the step returned", got-n)
	}
}

// fakeToolkit is a bootstrapped environment's staging bucket.
type fakeToolkit struct{}

func (fakeToolkit) Found() bool                 { return true }
func (fakeToolkit) BucketName() (string, error) { return "bootstrap-bucket", nil }
func (fakeToolkit) BucketURL() (string, error) {
	return "https://bootstrap-bucket.s3.amazonaws.com", nil
}

// fakePublisher is an asset manifest whose assets count as published once added.
type fakePublisher struct{ keys []string }

func (p *fakePublisher) AddFileAsset(_ string, _ cloudassembly.FileSource, d cloudassembly.FileDestination) {
	p.keys = append(p.keys, d.ObjectKey)
}

func TestLargeTemplate(t *testing.T) {
	// The caller builds the body with F.3's BodyParameter and publishes an uploaded template before Prepare (G.1-D2), here through F.3's interfaces with a fake publisher; deploying one for real is K.3's.
	run(t, "a template too large to send inline is passed by its URL in the staging bucket", func(t *testing.T, e *env) {
		stack := writeStack(t, "withouterrors", `{"Resources": {"R": {"Type": "Test::Resource::Type", "Metadata": {"Padding": "`+strings.Repeat("x", 60*1024)+`"}}}}`, "")
		target, err := e.target(t, t.Context(), options{}, stack)
		if err != nil {
			t.Fatal(err)
		}
		var published fakePublisher
		body, err := cfnstack.BodyParameter(t.Context(), e.io, stack, testEnvironment, &published, func(context.Context) (cfnstack.ToolkitInfo, error) { return fakeToolkit{}, nil }, nil)
		if err != nil || len(published.keys) != 1 {
			t.Fatalf("BodyParameter() = %+v, %v, with %d assets; want one uploaded", body, err, len(published.keys))
		}
		cs, err := Prepare(t.Context(), PrepareOptions{Target: target, StackInputs: StackInputs{Template: body, Tags: []types.Tag{}}})
		if err != nil {
			t.Fatal(err)
		}
		e.wantParam(t, "CreateChangeSet", "TemplateURL", "https://bootstrap-bucket.s3.amazonaws.com/"+published.keys[0])
		e.wantNoParam(t, "CreateChangeSet", "TemplateBody")
		if _, err := cs.Execute(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
}
