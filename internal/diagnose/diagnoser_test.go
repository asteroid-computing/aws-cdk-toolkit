// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package diagnose_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/diagnose"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/stackevents"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The tests from upstream's stack-diagnoser.test.ts, but for its two CloudTrail tests, which are G.12's, against L.1's CloudFormation model through a real SDK client, then tests of the fixes.

// env is a model of CloudFormation, a client of it, and what the diagnoser reports.
type env struct {
	f      *awsfake.Server
	m      *awsfake.CloudFormation
	cfn    *cloudformation.Client
	rec    *toolkittest.Recorder
	tracer *fakeTracer
}

// newEnv returns an env whose ListHookResults lists no hooks, as upstream's mocks answer a command nobody set with nothing; tests that need hooks set them.
func newEnv(t *testing.T) *env {
	t.Helper()
	f := awsfake.New(t)
	e := &env{f: f, m: awsfake.NewCloudFormation(f, awsfake.CloudFormationOptions{}), cfn: cloudformation.NewFromConfig(f.ConfigFor("us-east-1")), rec: &toolkittest.Recorder{}, tracer: &fakeTracer{}}
	f.On("ListHookResults", awsfake.QueryResponse("ListHookResults", &cloudformation.ListHookResultsOutput{}))
	return e
}

func (e *env) diagnoser(opts ...func(*diagnose.Options)) *diagnose.Diagnoser {
	o := diagnose.Options{CFN: e.cfn, IO: iohelper.New(e.rec, iohost.ActionDiagnose), Tracer: e.tracer, TopLevelStackHierarchicalID: "TestStack"}
	for _, opt := range opts {
		opt(&o)
	}
	return diagnose.New(o)
}

func fetchingHooks(o *diagnose.Options) { o.FetchHookFailureDetails = true }

// fakeTracer records its calls, and returns trace.
type fakeTracer struct {
	resourceCalls []traceCall
	stackCalls    []traceCall
	trace         *cdkerr.SourceTrace
}

type traceCall struct {
	stackARN  string
	parents   []string
	logicalID string
}

func (f *fakeTracer) TraceResource(stackARN string, parents []string, logicalID string) (*cdkerr.SourceTrace, error) {
	f.resourceCalls = append(f.resourceCalls, traceCall{stackARN, slices.Clone(parents), logicalID})
	return f.trace, nil
}

func (f *fakeTracer) TraceStack(stackARN string, parents []string) (*cdkerr.SourceTrace, error) {
	f.stackCalls = append(f.stackCalls, traceCall{stackARN, slices.Clone(parents), ""})
	return f.trace, nil
}

// wantProblem checks that d found a problem detected by kind, and returns it.
func wantProblem(t *testing.T, d diagnose.Diagnosis, kind cdkerr.ProblemSourceKind) *cdkerr.Diagnosis {
	t.Helper()
	if d.Kind != diagnose.Problem {
		t.Fatalf("diagnosis = %+v, want a problem", d)
	}
	if d.Problem.Source.Kind != kind {
		t.Fatalf("problem detected by %s, want %s", d.Problem.Source.Kind, kind)
	}
	return d.Problem
}

func wantNoProblem(t *testing.T, d diagnose.Diagnosis) {
	t.Helper()
	if d.Kind != diagnose.NoProblem {
		t.Errorf("diagnosis = %+v, want no problem", d)
	}
}

// addEvents adds events to a stack, oldest first, so that the stack lists them newest first.
func (e *env) addEvents(name string, events ...types.StackEvent) {
	e.m.EditStack(name, func(st *awsfake.FakeStack) {
		for _, ev := range events {
			if ev.StackId == nil {
				ev.StackId = aws.String(st.ID)
			}
			st.Events = slices.Insert(st.Events, 0, ev)
		}
	})
}

func failedEvent(logicalID, resourceType, reason string) types.StackEvent {
	return types.StackEvent{StackName: aws.String("MyStack"), EventId: aws.String("evt-1"), LogicalResourceId: aws.String(logicalID), ResourceType: aws.String(resourceType), ResourceStatus: types.ResourceStatusCreateFailed, ResourceStatusReason: aws.String(reason), Timestamp: aws.Time(time.Now())}
}

func TestFromFresh(t *testing.T) {
	t.Run("returns no-problem for a stack in a good state with no failed change sets", func(t *testing.T) {
		e := newEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "MyStack", Status: "CREATE_COMPLETE"})
		wantNoProblem(t, e.diagnoser().FromFresh(t.Context(), "MyStack"))
	})
	t.Run("returns error-diagnosing when stack does not exist", func(t *testing.T) {
		e := newEnv(t)
		d := e.diagnoser().FromFresh(t.Context(), "NonExistent")
		if d.Kind != diagnose.ErrorDiagnosing || !strings.Contains(d.Message, "NonExistent") {
			t.Errorf("diagnosis = %+v, want an error diagnosing naming the stack", d)
		}
	})
	t.Run("returns error-diagnosing when stack is in progress", func(t *testing.T) {
		e := newEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "MyStack", Status: "UPDATE_IN_PROGRESS"})
		d := e.diagnoser().FromFresh(t.Context(), "MyStack")
		if d.Kind != diagnose.ErrorDiagnosing || !strings.Contains(d.Message, "currently being updated") {
			t.Errorf("diagnosis = %+v, want an error diagnosing a stack being updated", d)
		}
	})
	t.Run("diagnoses deployment failure from stack events", func(t *testing.T) {
		e := newEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "MyStack", Status: "UPDATE_FAILED"})
		ev := failedEvent("MyBucket", "AWS::S3::Bucket", "Access Denied")
		ev.PhysicalResourceId = aws.String("my-bucket-123")
		e.addEvents("MyStack", ev)
		p := wantProblem(t, e.diagnoser().FromFresh(t.Context(), "MyStack"), cdkerr.ProblemSourceDeployment)
		if len(p.Problems) != 1 || p.Problems[0].LogicalID != "MyBucket" || p.Problems[0].Message != "Access Denied" || p.Problems[0].ResourceType != "AWS::S3::Bucket" {
			t.Errorf("problems = %+v, want MyBucket's failure", p.Problems)
		}
	})
	t.Run("finds the failure on a rolled-back stack, across the rollback and create operations", func(t *testing.T) {
		// A rolled-back deployment spans two operations: the failed create, and the rollback after it, whose events come first and are all successful.
		e := newEnv(t)
		id := e.m.CreateStackSync(awsfake.StackSetup{Name: "MyStack", Status: "ROLLBACK_COMPLETE"})
		at := func(s string) *time.Time { t, _ := time.Parse(time.RFC3339, s); return &t }
		e.addEvents("MyStack",
			types.StackEvent{StackName: aws.String("MyStack"), EventId: aws.String("evt-create-failed"), LogicalResourceId: aws.String("MyResource"), PhysicalResourceId: aws.String("phys-1"), ResourceType: aws.String("Custom::MyThing"), ResourceStatus: types.ResourceStatusCreateFailed, ResourceStatusReason: aws.String("Received response status [FAILED] from custom resource"), OperationId: aws.String("op-create-aaaa"), Timestamp: at("2026-06-25T18:32:12Z")},
			types.StackEvent{StackName: aws.String("MyStack"), EventId: aws.String("evt-delete"), LogicalResourceId: aws.String("MyResource"), PhysicalResourceId: aws.String("phys-1"), ResourceType: aws.String("Custom::MyThing"), ResourceStatus: types.ResourceStatusDeleteComplete, OperationId: aws.String("op-rollback-bbbb"), Timestamp: at("2026-06-25T18:32:16Z")},
			types.StackEvent{StackName: aws.String("MyStack"), EventId: aws.String("evt-rollback-complete"), LogicalResourceId: aws.String("MyStack"), PhysicalResourceId: aws.String(id), ResourceType: aws.String("AWS::CloudFormation::Stack"), ResourceStatus: types.ResourceStatusRollbackComplete, OperationId: aws.String("op-rollback-bbbb"), Timestamp: at("2026-06-25T18:32:31Z")},
		)
		p := wantProblem(t, e.diagnoser().FromFresh(t.Context(), "MyStack"), cdkerr.ProblemSourceDeployment)
		if len(p.Problems) != 1 || p.Problems[0].LogicalID != "MyResource" || p.Problems[0].Message != "Received response status [FAILED] from custom resource" {
			t.Errorf("problems = %+v, want MyResource's failure", p.Problems)
		}
	})
	t.Run("diagnoses change set creation failure", func(t *testing.T) {
		e := newEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "MyStack", Status: "CREATE_COMPLETE"})
		e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "MyStack", Name: "my-cs", Status: "FAILED", StatusReason: "Some template error occurred"})
		p := wantProblem(t, e.diagnoser().FromFresh(t.Context(), "MyStack"), cdkerr.ProblemSourceChangeSet)
		if p.Source.ChangeSetName != "my-cs" || p.Source.StatusReason != "Some template error occurred" {
			t.Errorf("source = %+v, want my-cs and its reason", p.Source)
		}
	})
	t.Run("ignores change sets that failed because of no changes", func(t *testing.T) {
		e := newEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "MyStack", Status: "CREATE_COMPLETE"})
		e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "MyStack", Name: "my-cs", Status: "FAILED", StatusReason: "The submitted information didn't contain changes."})
		wantNoProblem(t, e.diagnoser().FromFresh(t.Context(), "MyStack"))
	})
	t.Run("diagnoses auto-import failure", func(t *testing.T) {
		e := newEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "MyStack", Status: "CREATE_COMPLETE"})
		e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "MyStack", Name: "my-cs", Status: "FAILED", StatusReason: "CloudFormation is attempting to import some resources because they already exist in your account. The resources must have the DeletionPolicy attribute set to 'Retain' or 'RetainExceptOnCreate' in the template for successful import. The affected resources are MyBucket ({BucketName=my-bucket})"})
		p := wantProblem(t, e.diagnoser().FromFresh(t.Context(), "MyStack"), cdkerr.ProblemSourceChangeSet)
		if len(p.Problems) != 1 || p.Problems[0].LogicalID != "MyBucket" || p.Problems[0].ErrorCode != "AutomaticImportNeedsRetain" || !strings.Contains(p.Problems[0].Message, "DeletionPolicy") || !strings.Contains(p.Problems[0].Message, "RemovalPolicy.RETAIN") {
			t.Errorf("problems = %+v, want MyBucket's failed import", p.Problems)
		}
	})
	t.Run("diagnoses nested change set failure", func(t *testing.T) {
		e := newEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "ParentStack", Status: "CREATE_COMPLETE"})
		e.m.CreateStackSync(awsfake.StackSetup{Name: "NestedStack", Status: "CREATE_COMPLETE"})
		nestedID := e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "NestedStack", Name: "nested-cs", Status: "FAILED", StatusReason: "Some nested error"})
		e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "ParentStack", Name: "parent-cs", Status: "FAILED", StatusReason: "Nested change set " + nestedID + " failed", Changes: []types.Change{nestedStackChange(nestedID)}})
		p := wantProblem(t, e.diagnoser().FromFresh(t.Context(), "ParentStack"), cdkerr.ProblemSourceChangeSet)
		if len(p.Problems) != 1 {
			t.Errorf("problems = %+v, want one", p.Problems)
		}
		if len(e.tracer.stackCalls)+len(e.tracer.resourceCalls) == 0 {
			t.Error("the tracer wasn't called")
		}
	})
	t.Run("finds the failed nested change set on a later page, describing without property values", func(t *testing.T) {
		e := newEnv(t)
		// One change a page, so that the parent change set lists the failed nested stack on its second page.
		e.m.Reset(awsfake.CloudFormationOptions{PageSize: 1})
		e.m.CreateStackSync(awsfake.StackSetup{Name: "ParentStack", Status: "CREATE_COMPLETE"})
		e.m.CreateStackSync(awsfake.StackSetup{Name: "NestedStack", Status: "CREATE_COMPLETE"})
		nestedID := e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "NestedStack", Name: "nested-cs", Status: "FAILED", StatusReason: "Some nested error"})
		other := types.Change{Type: types.ChangeTypeResource, ResourceChange: &types.ResourceChange{Action: types.ChangeActionModify, LogicalResourceId: aws.String("Other"), ResourceType: aws.String("AWS::SNS::Topic")}}
		parentID := e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "ParentStack", Name: "parent-cs", Status: "FAILED", StatusReason: "Nested change set " + nestedID + " failed", Changes: []types.Change{other, nestedStackChange(nestedID)}})
		p := wantProblem(t, e.diagnoser().FromFresh(t.Context(), "ParentStack"), cdkerr.ProblemSourceChangeSet)
		if len(p.Problems) != 1 {
			t.Errorf("problems = %+v, want one", p.Problems)
		}
		described := map[string]int{}
		for _, c := range e.f.CallsTo("DescribeChangeSet") {
			described[c.Params.Get("ChangeSetName")]++
			if got := c.Params.Get("IncludePropertyValues"); got != "false" {
				t.Errorf("DescribeChangeSet of %s with IncludePropertyValues %q, want false", c.Params.Get("ChangeSetName"), got)
			}
		}
		// The parent change set's two pages, and the nested one's.
		if described[parentID] != 2 || described[nestedID] == 0 {
			t.Errorf("DescribeChangeSet calls by change set = %v, want two of %s and some of %s", described, parentID, nestedID)
		}
	})
	t.Run("diagnoses early validation failure", func(t *testing.T) {
		e := newEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "MyStack", Status: "CREATE_COMPLETE"})
		e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "MyStack", Name: "my-cs", Status: "FAILED", StatusReason: "AWS::EarlyValidation failed for some resources"})
		e.m.EditChangeSet("MyStack", "my-cs", func(cs *awsfake.FakeChangeSet) {
			cs.EarlyValidationErrors = []awsfake.EarlyValidationError{{LogicalID: "MyBucket", ResourceType: "AWS::S3::Bucket", StatusReason: "Resource already exists", Path: "/Resources/MyBucket", Name: "NAME_CONFLICT_VALIDATION"}}
		})
		p := wantProblem(t, e.diagnoser().FromFresh(t.Context(), "MyStack"), cdkerr.ProblemSourceEarlyValidation)
		if len(p.Problems) != 1 || p.Problems[0].LogicalID != "MyBucket" || !strings.Contains(p.Problems[0].Message, "Resource already exists") {
			t.Errorf("problems = %+v, want MyBucket's validation error", p.Problems)
		}
	})
	t.Run("calls source tracer for each resource error", func(t *testing.T) {
		e := newEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "MyStack", Status: "UPDATE_FAILED"})
		e.addEvents("MyStack", failedEvent("MyBucket", "AWS::S3::Bucket", "Access Denied"))
		e.tracer.trace = &cdkerr.SourceTrace{ConstructPath: "MyStack/MyBucket/Resource"}
		p := wantProblem(t, e.diagnoser().FromFresh(t.Context(), "MyStack"), cdkerr.ProblemSourceDeployment)
		if len(e.tracer.resourceCalls) != 1 || e.tracer.resourceCalls[0].logicalID != "MyBucket" || len(e.tracer.resourceCalls[0].parents) != 0 {
			t.Errorf("tracer calls = %+v, want one for MyBucket", e.tracer.resourceCalls)
		}
		if !reflect.DeepEqual(p.Problems[0].SourceTrace, e.tracer.trace) {
			t.Errorf("source trace = %+v, want %+v", p.Problems[0].SourceTrace, e.tracer.trace)
		}
	})
	t.Run("calls source tracer for non-specific change set errors (stack-level)", func(t *testing.T) {
		e := newEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "MyStack", Status: "CREATE_COMPLETE"})
		e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "MyStack", Name: "my-cs", Status: "FAILED", StatusReason: "Some generic error"})
		e.diagnoser().FromFresh(t.Context(), "MyStack")
		if len(e.tracer.stackCalls) != 1 {
			t.Errorf("stack traces = %+v, want one", e.tracer.stackCalls)
		}
	})
	t.Run("sets topLevelStackHierarchicalId on traced errors", func(t *testing.T) {
		e := newEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "MyStack", Status: "UPDATE_FAILED"})
		e.addEvents("MyStack", failedEvent("MyBucket", "AWS::S3::Bucket", "fail"))
		d := e.diagnoser(func(o *diagnose.Options) { o.TopLevelStackHierarchicalID = "MyApp/MyStack" }).FromFresh(t.Context(), "MyStack")
		if p := wantProblem(t, d, cdkerr.ProblemSourceDeployment); p.Problems[0].TopLevelStackHierarchicalID != "MyApp/MyStack" {
			t.Errorf("top-level stack = %q, want MyApp/MyStack", p.Problems[0].TopLevelStackHierarchicalID)
		}
	})
}

const (
	opCreate   = "op-create-aaaa"
	opRollback = "op-rollback-bbbb"
)

func validationFailure(op, logicalID, reason string) types.OperationEvent {
	return types.OperationEvent{EventId: aws.String("evt-" + logicalID), OperationId: aws.String(op), OperationType: types.OperationTypeCreateStack, EventType: types.EventTypeValidationError, LogicalResourceId: aws.String(logicalID), PhysicalResourceId: aws.String(""), ResourceType: aws.String("AWS::S3::Bucket"), Timestamp: aws.Time(time.Now()), ValidationFailureMode: types.HookFailureModeFail, ValidationName: aws.String("NAME_CONFLICT_VALIDATION"), ValidationStatus: types.ValidationStatusFailed, ValidationStatusReason: aws.String(reason), ValidationPath: aws.String("/Resources/" + logicalID)}
}

// stackEvent is an event of the operation op, second seconds in, about the resource of the stack name, or about the stack itself when its physical ID is the stack's.
func stackEvent(name, logicalID, physicalID string, status types.ResourceStatus, op string, second int) types.StackEvent {
	return types.StackEvent{StackName: aws.String(name), EventId: aws.String(fmt.Sprintf("evt-%s-%d", name, second)), LogicalResourceId: aws.String(logicalID), PhysicalResourceId: aws.String(physicalID), ResourceType: aws.String("AWS::CloudFormation::Stack"), ResourceStatus: status, OperationId: aws.String(op), Timestamp: aws.Time(time.Date(2026, 6, 25, 18, 32, second, 0, time.UTC))}
}

// validationFailed is the event of a stack whose operation op failed validation.
func validationFailed(name, id, op string, second int) types.StackEvent {
	ev := stackEvent(name, name, id, types.ResourceStatusCreateFailed, op, second)
	ev.ResourceStatusReason = aws.String("Validation failed with 2 error(s). Call DescribeEvents to retrieve the full list of issues with resource and property details, resolve each error, then retry the operation.")
	ev.DetailedStatus = types.DetailedStatusValidationFailed
	return ev
}

// givenValidationFailedStack creates MyStack, whose creation failed validation, then rolled back, with the given operation events.
func (e *env) givenValidationFailedStack(events ...types.OperationEvent) {
	id := e.m.CreateStackSync(awsfake.StackSetup{Name: "MyStack", Status: "ROLLBACK_COMPLETE"})
	e.addEvents("MyStack", validationFailed("MyStack", id, opCreate, 12), stackEvent("MyStack", "MyStack", id, types.ResourceStatusRollbackComplete, opRollback, 16))
	e.m.EditStack("MyStack", func(st *awsfake.FakeStack) { st.OperationEvents = events })
}

func (e *env) warnings() []string {
	var out []string
	for _, m := range e.rec.Messages() {
		if m.Level == iohost.LevelWarn {
			out = append(out, m.Text)
		}
	}
	return out
}

func TestFromFreshValidationFailure(t *testing.T) {
	t.Run("reports every validation error of the failed operation, with source tracing", func(t *testing.T) {
		e := newEnv(t)
		// An event a page, so that every page has to be read.
		e.m.Reset(awsfake.CloudFormationOptions{PageSize: 1})
		other := validationFailure(opCreate, "BucketC", "not a validation error")
		other.EventType = types.EventTypeStackEvent
		e.givenValidationFailedStack(
			validationFailure(opCreate, "BucketA", "a already exists."),
			other,
			validationFailure(opCreate, "BucketB", "b already exists."),
			validationFailure("op-earlier-cccc", "OldBucket", "old already exists."),
		)
		e.tracer.trace = &cdkerr.SourceTrace{ConstructPath: "MyStack/Bucket/Resource"}
		p := wantProblem(t, e.diagnoser().FromFresh(t.Context(), "MyStack"), cdkerr.ProblemSourceDeployment)
		if p.Source.StackStatus != "ROLLBACK_COMPLETE" {
			t.Errorf("source = %+v, want the stack's status", p.Source)
		}
		var got []string
		for _, r := range p.Problems {
			got = append(got, r.LogicalID+": "+r.Message+" "+r.ErrorCode+" "+r.SourceTrace.ConstructPath)
		}
		want := []string{
			"BucketA: a already exists. (at /Resources/BucketA) NAME_CONFLICT_VALIDATION_VALIDATION_ERROR MyStack/Bucket/Resource",
			"BucketB: b already exists. (at /Resources/BucketB) NAME_CONFLICT_VALIDATION_VALIDATION_ERROR MyStack/Bucket/Resource",
		}
		if !slices.Equal(got, want) {
			t.Errorf("problems = %q, want %q", got, want)
		}
	})
	t.Run("queries and traces against the nested stack when the nested stack failed validation", func(t *testing.T) {
		const opNested = "op-nested-dddd"
		e := newEnv(t)
		root := e.m.CreateStackSync(awsfake.StackSetup{Name: "RootStack", Status: "ROLLBACK_COMPLETE"})
		nested := e.m.CreateStackSync(awsfake.StackSetup{Name: "NestedChild", Status: "CREATE_FAILED"})
		e.addEvents("RootStack",
			stackEvent("RootStack", "RootStack", root, types.ResourceStatusCreateInProgress, opCreate, 10),
			stackEvent("RootStack", "NestedResource", nested, types.ResourceStatusCreateInProgress, opCreate, 11),
			stackEvent("RootStack", "NestedResource", nested, types.ResourceStatusCreateFailed, opCreate, 13),
			stackEvent("RootStack", "RootStack", root, types.ResourceStatusRollbackComplete, opRollback, 16),
		)
		// The nested stack failed validation in an operation of its own.
		e.addEvents("NestedChild", validationFailed("NestedChild", nested, opNested, 12))
		e.m.EditStack("NestedChild", func(st *awsfake.FakeStack) {
			st.OperationEvents = []types.OperationEvent{validationFailure(opNested, "NestedBucket", "n already exists.")}
		})
		p := wantProblem(t, e.diagnoser().FromFresh(t.Context(), "RootStack"), cdkerr.ProblemSourceDeployment)
		if len(p.Problems) != 1 || p.Problems[0].LogicalID != "NestedBucket" || p.Problems[0].StackARN != nested || !slices.Equal(p.Problems[0].ParentStackLogicalIDs, []string{"NestedResource"}) {
			t.Errorf("problems = %+v, want NestedBucket's, in NestedResource", p.Problems)
		}
		if want := []traceCall{{nested, []string{"NestedResource"}, "NestedBucket"}}; !reflect.DeepEqual(e.tracer.resourceCalls, want) {
			t.Errorf("tracer calls = %+v, want %+v", e.tracer.resourceCalls, want)
		}
	})
	t.Run("reports no problem when DescribeEvents has no validation errors for the operation", func(t *testing.T) {
		e := newEnv(t)
		e.givenValidationFailedStack()
		wantNoProblem(t, e.diagnoser().FromFresh(t.Context(), "MyStack"))
	})
	t.Run("does not call DescribeEvents when the stack has no VALIDATION_FAILED event", func(t *testing.T) {
		e := newEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "MyStack", Status: "ROLLBACK_COMPLETE"})
		wantNoProblem(t, e.diagnoser().FromFresh(t.Context(), "MyStack"))
		if n := len(e.f.CallsTo("DescribeEvents")); n != 0 {
			t.Errorf("DescribeEvents calls = %d, want none", n)
		}
	})
	for _, tc := range []struct {
		name    string
		version func(context.Context) (int, error)
		want    string
	}{
		{"warns and falls back when DescribeEvents is not permitted", nil, "unknown"},
		{"the warning shows the current bootstrap version when it can be looked up", func(context.Context) (int, error) { return 29, nil }, "29"},
		{"the warning says the bootstrap version is unknown when it cannot be looked up", func(context.Context) (int, error) { return 0, errors.New("no toolkit stack") }, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.givenValidationFailedStack(validationFailure(opCreate, "BucketA", "a already exists."))
			e.failWith("DescribeEvents", "AccessDenied", "not authorized to perform: cloudformation:DescribeEvents")
			wantNoProblem(t, e.diagnoser(func(o *diagnose.Options) { o.ToolkitVersion = tc.version }).FromFresh(t.Context(), "MyStack"))
			want := "Could not retrieve additional details about the validation failure (not authorized to perform: cloudformation:DescribeEvents). Make sure you have permissions to call the DescribeEvents API, or re-bootstrap your environment by running 'cdk bootstrap' to update the Bootstrap CDK Toolkit stack. Bootstrap toolkit stack version 30 or later is needed; current version: " + tc.want + "."
			if got := e.warnings(); !slices.Equal(got, []string{want}) {
				t.Errorf("warnings = %q, want %q", got, want)
			}
		})
	}
}

func TestResourcesPerOperationQuota(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		want         bool
	}{
		{"explains a nested change set that exceeds the resources per operation quota", "Limit on the number of resources in a single stack operation exceeded", true},
		{"explains the quota when it is part of a longer status reason", "Embedded stack NestedStack was not successfully updated. Currently in UPDATE_ROLLBACK_IN_PROGRESS with reason: Limit on the number of resources in a single stack operation exceeded", true},
		{"does not add quota context to other nested change set failures", "Some nested error", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.m.CreateStackSync(awsfake.StackSetup{Name: "ParentStack", Status: "UPDATE_COMPLETE"})
			e.m.CreateStackSync(awsfake.StackSetup{Name: "NestedStack", Status: "UPDATE_COMPLETE"})
			nestedID := e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "NestedStack", Name: "nested-cs", Status: "FAILED", StatusReason: tc.reason})
			e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "ParentStack", Name: "parent-cs", Status: "FAILED", StatusReason: "Nested change set " + nestedID + " was not successfully created: Currently in FAILED.", Changes: []types.Change{nestedStackChange(nestedID)}})
			d := e.diagnoser().FromFresh(t.Context(), "ParentStack")
			extra := wantProblem(t, d, cdkerr.ProblemSourceChangeSet).Problems[0].AdditionalContext
			if !tc.want {
				if len(extra) != 0 {
					t.Errorf("context = %+v, want none", extra)
				}
				return
			}
			if len(extra) != 1 || extra[0].Source != "CloudFormation quota" || extra[0].LinkLabel != "Quotas" || extra[0].Link != "https://docs.aws.amazon.com/AWSCloudFormation/latest/UserGuide/cloudformation-limits.html" {
				t.Errorf("context = %+v, want the quota's", extra)
			}
			if err := d.Err(); err == nil || !strings.Contains(err.Error(), "Split the change into several smaller deployments") {
				t.Errorf("Err() = %v, want what to do about the quota", err)
			}
		})
	}
}

func nestedStackChange(changeSetID string) types.Change {
	return types.Change{Type: types.ChangeTypeResource, ResourceChange: &types.ResourceChange{Action: types.ChangeActionModify, LogicalResourceId: aws.String("NestedStackResource"), ResourceType: aws.String("AWS::CloudFormation::Stack"), PhysicalResourceId: aws.String("NestedStack"), ChangeSetId: aws.String(changeSetID)}}
}

func TestChangeSet(t *testing.T) {
	t.Run("returns no-problem for a non-failed change set", func(t *testing.T) {
		e := newEnv(t)
		wantNoProblem(t, e.diagnoser().ChangeSet(t.Context(), diagnose.ChangeSet{Name: "my-cs", StackName: "MyStack", Status: types.ChangeSetStatusCreateComplete}, diagnose.ChangeSetOptions{}))
	})
	t.Run("reports a change set that has not settled yet as not executable", func(t *testing.T) {
		e := newEnv(t)
		d := e.diagnoser().ChangeSet(t.Context(), diagnose.ChangeSet{Name: "my-cs", StackName: "MyStack", Status: types.ChangeSetStatusCreateInProgress}, diagnose.ChangeSetOptions{RequireExecutable: true})
		if p := wantProblem(t, d, cdkerr.ProblemSourceChangeSetNotReady); p.Source.ChangeSetStatus != "CREATE_IN_PROGRESS" {
			t.Errorf("source = %+v, want CREATE_IN_PROGRESS", p.Source)
		}
	})
	t.Run("diagnoses a failed change set", func(t *testing.T) {
		e := newEnv(t)
		d := e.diagnoser().ChangeSet(t.Context(), diagnose.ChangeSet{ID: "arn:aws:cloudformation:us-east-1:123456789012:changeSet/my-cs/123", Name: "my-cs", StackID: "arn:aws:cloudformation:us-east-1:123456789012:stack/MyStack/123", StackName: "MyStack", Status: types.ChangeSetStatusFailed, StatusReason: "Template error: something went wrong"}, diagnose.ChangeSetOptions{})
		wantProblem(t, d, cdkerr.ProblemSourceChangeSet)
	})
	t.Run("multiple problems from DescribeEvents are all returned", func(t *testing.T) {
		e := newEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "MyStack"})
		e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "MyStack", Name: "my-cs", Status: "FAILED", StatusReason: "AWS::EarlyValidation failed"})
		event := func(id, reason string) types.OperationEvent {
			return types.OperationEvent{EventId: aws.String(id), StackId: aws.String("arn:aws:cloudformation:eu-west-1:111111111111:stack/MyStack/9bca3980-37f6-11f1-9b72-0230792d700d"), OperationId: aws.String("345a3ffd-e545-437c-b32f-f71647308416"), OperationType: types.OperationTypeCreateChangeset, EventType: types.EventTypeValidationError, LogicalResourceId: aws.String("BadPolicy"), PhysicalResourceId: aws.String(""), ResourceType: aws.String("AWS::IAM::Policy"), Timestamp: aws.Time(time.Now()), ValidationFailureMode: types.HookFailureModeFail, ValidationName: aws.String("PROPERTY_VALIDATION"), ValidationStatus: types.ValidationStatusFailed, ValidationStatusReason: aws.String(reason), ValidationPath: aws.String("/Resources/BadPolicy/Properties")}
		}
		e.m.EditChangeSet("MyStack", "my-cs", func(cs *awsfake.FakeChangeSet) {
			cs.FailureEvents = []types.OperationEvent{event("4a71cc61-289f-40dc-90ab-933a93bbbf63", "Required property [PolicyDocument] not found"), event("3f399b2a-6fed-4652-a682-9a8a30816f02", "Required property [PolicyName] not found")}
		})
		d := e.diagnoser().ChangeSet(t.Context(), diagnose.ChangeSet{Name: "my-cs", StackName: "MyStack", Status: types.ChangeSetStatusFailed, StatusReason: "AWS::EarlyValidation failed"}, diagnose.ChangeSetOptions{})
		want := &cdkerr.Diagnosis{Source: cdkerr.ProblemSource{Kind: cdkerr.ProblemSourceEarlyValidation, ChangeSetName: "my-cs"}}
		for _, prop := range []string{"PolicyDocument", "PolicyName"} {
			want.Problems = append(want.Problems, cdkerr.ResourceProblem{ErrorCode: "PROPERTY_VALIDATION_VALIDATION_ERROR", LogicalID: "BadPolicy", Message: "Required property [" + prop + "] not found (at /Resources/BadPolicy/Properties)", ResourceType: "AWS::IAM::Policy", TopLevelStackHierarchicalID: "TestStack"})
		}
		if d.Kind != diagnose.Problem || !reflect.DeepEqual(d.Problem, want) {
			t.Errorf("diagnosis = %+v\nwant %+v", d.Problem, want)
		}
	})
}

const (
	csARN        = "arn:aws:cloudformation:us-east-1:123456789012:changeSet/my-cs/00000000-0000-0000-0000-000000000000"
	stackARN     = "arn:aws:cloudformation:us-east-1:123456789012:stack/MyStack/123"
	hookResultID = "00000000-0000-0000-0000-000000000000"
	lambdaReason = "22dict Ingress May Not Allow All IPs to Non-HTTP(s) or Syslog Ports, "
)

func failedByHook() diagnose.ChangeSet {
	return diagnose.ChangeSet{ID: csARN, Name: "my-cs", StackID: stackARN, StackName: "MyStack", Status: types.ChangeSetStatusFailed, StatusReason: "Change set creation failed. The following hook(s) failed: [Example::CFNHook::Full]"}
}

func lambdaHookSummary() types.HookResultSummary {
	return types.HookResultSummary{HookResultId: aws.String(hookResultID), InvocationPoint: types.HookInvocationPointPreProvision, FailureMode: types.HookFailureModeFail, TypeName: aws.String("Example::CFNHook::Full"), Status: types.HookStatusHookCompleteFailed, HookStatusReason: aws.String(lambdaReason), TargetType: types.ListHookResultsTargetTypeChangeSet, TargetId: aws.String(csARN)}
}

func (e *env) hookResults(results ...types.HookResultSummary) {
	e.f.On("ListHookResults", awsfake.QueryResponse("ListHookResults", &cloudformation.ListHookResultsOutput{HookResults: results}))
}

func (e *env) failWith(op, code, msg string) {
	e.f.OnError(op, http.StatusBadRequest, "<ErrorResponse><Error><Type>Sender</Type><Code>"+code+"</Code><Message>"+msg+"</Message></Error><RequestId>1</RequestId></ErrorResponse>")
}

var guardHookResult = &cloudformation.GetHookResultOutput{HookResultId: aws.String(hookResultID), Status: types.HookStatusHookCompleteFailed, Annotations: []types.Annotation{{AnnotationName: aws.String("AWS_S3_Bucket_AccessControl"), Status: types.AnnotationStatusFailed, StatusMessage: aws.String("Check was not compliant."), RemediationMessage: aws.String("AccessControl is deprecated")}}}

func TestChangeSetHookFailures(t *testing.T) {
	t.Run("surfaces the detailed HookStatusReason of a failed Lambda hook (no annotations)", func(t *testing.T) {
		e := newEnv(t)
		e.hookResults(lambdaHookSummary())
		e.f.On("GetHookResult", awsfake.QueryResponse("GetHookResult", &cloudformation.GetHookResultOutput{HookResultId: aws.String(hookResultID), InvocationPoint: types.HookInvocationPointPreProvision, FailureMode: types.HookFailureModeFail, TypeName: aws.String("Example::CFNHook::Full"), OriginalTypeName: aws.String("AWS::Hooks::LambdaHook"), Status: types.HookStatusHookCompleteFailed, HookStatusReason: aws.String(lambdaReason), Target: &types.HookTarget{TargetTypeName: aws.String("CHANGE_SET"), TargetId: aws.String(csARN), Action: types.HookTargetActionCreate}, Annotations: []types.Annotation{}}))
		p := wantProblem(t, e.diagnoser().ChangeSet(t.Context(), failedByHook(), diagnose.ChangeSetOptions{}), cdkerr.ProblemSourceChangeSet)
		calls := e.f.CallsTo("ListHookResults")
		if len(calls) != 1 {
			t.Fatalf("got %d calls to ListHookResults, want 1", len(calls))
		}
		awsfake.WantParams(t, calls[0], map[string]string{"TargetType": "CHANGE_SET", "TargetId": csARN})
		if len(p.Problems) != 1 || p.Problems[0].ErrorCode != "HookFailed" || p.Problems[0].Message != "Hook 'Example::CFNHook::Full' failed: "+strings.TrimSpace(lambdaReason) || p.Problems[0].StackARN != stackARN {
			t.Errorf("problems = %+v, want the hook's failure", p.Problems)
		}
	})
	t.Run("formats annotations of a failed Guard hook", func(t *testing.T) {
		e := newEnv(t)
		summary := lambdaHookSummary()
		summary.TypeName = aws.String("Private::Guard::TestHook")
		e.hookResults(summary)
		e.f.On("GetHookResult", awsfake.QueryResponse("GetHookResult", guardHookResult))
		p := wantProblem(t, e.diagnoser().ChangeSet(t.Context(), failedByHook(), diagnose.ChangeSetOptions{}), cdkerr.ProblemSourceChangeSet)
		for _, want := range []string{"Hook 'Private::Guard::TestHook' failed", "NonCompliant Rules:", "[AWS_S3_Bucket_AccessControl]", "Remediation: AccessControl is deprecated"} {
			if !strings.Contains(p.Problems[0].Message, want) {
				t.Errorf("message = %q, want it to contain %q", p.Problems[0].Message, want)
			}
		}
	})
	t.Run("falls back to the summary HookStatusReason when GetHookResult fails", func(t *testing.T) {
		e := newEnv(t)
		e.hookResults(lambdaHookSummary())
		e.failWith("GetHookResult", "AccessDenied", "not authorized")
		p := wantProblem(t, e.diagnoser().ChangeSet(t.Context(), failedByHook(), diagnose.ChangeSetOptions{}), cdkerr.ProblemSourceChangeSet)
		if len(p.Problems) != 1 || p.Problems[0].ErrorCode != "HookFailed" || p.Problems[0].Message != "Hook 'Example::CFNHook::Full' failed: "+strings.TrimSpace(lambdaReason) {
			t.Errorf("problems = %+v, want the hook's failure from its summary", p.Problems)
		}
	})
	t.Run("ignores failed hooks with failure mode WARN", func(t *testing.T) {
		e := newEnv(t)
		summary := lambdaHookSummary()
		summary.FailureMode = types.HookFailureModeWarn
		e.hookResults(summary)
		p := wantProblem(t, e.diagnoser().ChangeSet(t.Context(), failedByHook(), diagnose.ChangeSetOptions{}), cdkerr.ProblemSourceChangeSet)
		if len(p.Problems) != 1 || !strings.Contains(p.Problems[0].Message, "The following hook(s) failed") || p.Problems[0].ErrorCode == "HookFailed" {
			t.Errorf("problems = %+v, want the change set's reason", p.Problems)
		}
	})
	t.Run("reports a note about missing hook detail after the main error, when ListHookResults fails", func(t *testing.T) {
		e := newEnv(t)
		e.failWith("ListHookResults", "AccessDenied", "User: arn:aws:sts::123456789012:assumed-role/cdk-pipeline-deploy-role/example-runner is not authorized to perform: cloudformation:ListHookResults on resource: "+stackARN)
		p := wantProblem(t, e.diagnoser().ChangeSet(t.Context(), failedByHook(), diagnose.ChangeSetOptions{}), cdkerr.ProblemSourceChangeSet)
		if len(p.Problems) != 1 || !strings.Contains(p.Problems[0].Message, "The following hook(s) failed") {
			t.Fatalf("problems = %+v, want the change set's reason", p.Problems)
		}
		if c := p.Problems[0].AdditionalContext; len(c) != 1 || len(c[0].Messages) != 1 || !strings.Contains(c[0].Messages[0], "Could not fetch extra hook failure detail for change set my-cs") {
			t.Errorf("context = %+v, want a note that hook detail couldn't be fetched", c)
		}
	})
	t.Run("errors from DescribeEvents take precedence over hook results", func(t *testing.T) {
		e := newEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "MyStack"})
		e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "MyStack", Name: "my-cs", Status: "FAILED", StatusReason: "AWS::EarlyValidation failed"})
		e.m.EditChangeSet("MyStack", "my-cs", func(cs *awsfake.FakeChangeSet) {
			cs.FailureEvents = []types.OperationEvent{{EventId: aws.String("evt-1"), StackId: aws.String(stackARN), OperationType: types.OperationTypeCreateChangeset, EventType: types.EventTypeValidationError, LogicalResourceId: aws.String("BadPolicy"), ResourceType: aws.String("AWS::IAM::Policy"), Timestamp: aws.Time(time.Now()), ValidationFailureMode: types.HookFailureModeFail, ValidationName: aws.String("PROPERTY_VALIDATION"), ValidationStatus: types.ValidationStatusFailed, ValidationStatusReason: aws.String("Required property [PolicyDocument] not found"), ValidationPath: aws.String("/Resources/BadPolicy/Properties")}}
		})
		e.hookResults(lambdaHookSummary())
		d := e.diagnoser().ChangeSet(t.Context(), diagnose.ChangeSet{Name: "my-cs", StackName: "MyStack", Status: types.ChangeSetStatusFailed, StatusReason: "AWS::EarlyValidation failed"}, diagnose.ChangeSetOptions{})
		if p := wantProblem(t, d, cdkerr.ProblemSourceEarlyValidation); len(p.Problems) != 1 || p.Problems[0].LogicalID != "BadPolicy" {
			t.Errorf("problems = %+v, want BadPolicy's", p.Problems)
		}
		if n := len(e.f.CallsTo("ListHookResults")); n != 0 {
			t.Errorf("got %d calls to ListHookResults, want none", n)
		}
	})
}

// hookFailedBucket is a resource error with the hook failure that caused it, as the monitor collects them.
func hookFailedBucket(hookReason string) []stackevents.ResourceError {
	return []stackevents.ResourceError{{
		StackARN:     "arn:stack",
		LogicalID:    "MyBucket",
		ResourceType: "AWS::S3::Bucket",
		Message:      "The following hook(s) failed: [Private::Guard::TestHook]",
		HookFailures: []stackevents.HookFailure{{HookType: "Private::Guard::TestHook", HookInvocationID: "hook-invocation-1", HookStatusReason: hookReason}},
	}}
}

var updateFailed = types.Stack{StackName: aws.String("MyStack"), StackStatus: types.StackStatusUpdateFailed, CreationTime: aws.Time(time.Now())}

func TestFromErrors(t *testing.T) {
	t.Run("returns no-problem for empty errors", func(t *testing.T) {
		e := newEnv(t)
		wantNoProblem(t, e.diagnoser().FromErrors(t.Context(), nil, updateFailed, diagnose.ErrorsOptions{AllowFallback: true}))
	})
	t.Run("returns problem with traced errors", func(t *testing.T) {
		e := newEnv(t)
		e.tracer.trace = &cdkerr.SourceTrace{ConstructPath: "MyStack/MyFunc/Resource"}
		stack := updateFailed
		stack.StackStatusReason = aws.String("Resource update failed")
		errs := []stackevents.ResourceError{{StackARN: "arn:stack", LogicalID: "MyFunc", ResourceType: "AWS::Lambda::Function", Message: "Handler error"}}
		p := wantProblem(t, e.diagnoser().FromErrors(t.Context(), errs, stack, diagnose.ErrorsOptions{AllowFallback: true}), cdkerr.ProblemSourceDeployment)
		if !reflect.DeepEqual(p.Problems[0].SourceTrace, e.tracer.trace) {
			t.Errorf("source trace = %+v, want %+v", p.Problems[0].SourceTrace, e.tracer.trace)
		}
	})
	t.Run("enriches a resource error with fetched hook failure details", func(t *testing.T) {
		e := newEnv(t)
		e.f.On("GetHookResult", awsfake.QueryResponse("GetHookResult", guardHookResult))
		p := wantProblem(t, e.diagnoser(fetchingHooks).FromErrors(t.Context(), hookFailedBucket("terse reason"), updateFailed, diagnose.ErrorsOptions{AllowFallback: true}), cdkerr.ProblemSourceDeployment)
		calls := e.f.CallsTo("GetHookResult")
		if len(calls) != 1 {
			t.Fatalf("got %d calls to GetHookResult, want 1", len(calls))
		}
		awsfake.WantParams(t, calls[0], map[string]string{"HookResultId": "hook-invocation-1"})
		c := p.Problems[0].AdditionalContext
		if len(c) != 1 || c[0].Source != "CloudFormation Hook (Private::Guard::TestHook)" || !strings.Contains(c[0].Messages[0], "Hook 'Private::Guard::TestHook' failed") || !slices.Contains(c[0].Messages, "[AWS_S3_Bucket_AccessControl]") {
			t.Errorf("context = %+v, want the Guard hook's rules", c)
		}
	})
	t.Run("does not fetch hook details when fetchHookFailureDetails is off (deploy)", func(t *testing.T) {
		e := newEnv(t)
		p := wantProblem(t, e.diagnoser().FromErrors(t.Context(), hookFailedBucket("terse reason"), updateFailed, diagnose.ErrorsOptions{AllowFallback: true}), cdkerr.ProblemSourceDeployment)
		if n := len(e.f.CallsTo("GetHookResult")); n != 0 {
			t.Errorf("got %d calls to GetHookResult, want none", n)
		}
		if p.Problems[0].AdditionalContext != nil {
			t.Errorf("context = %+v, want none", p.Problems[0].AdditionalContext)
		}
	})
	t.Run("falls back to the hook status reason when GetHookResult returns no details", func(t *testing.T) {
		e := newEnv(t)
		e.failWith("GetHookResult", "AccessDenied", "not authorized")
		p := wantProblem(t, e.diagnoser(fetchingHooks).FromErrors(t.Context(), hookFailedBucket("the terse fallback reason"), updateFailed, diagnose.ErrorsOptions{AllowFallback: true}), cdkerr.ProblemSourceDeployment)
		if c := p.Problems[0].AdditionalContext; len(c) != 1 || !slices.Equal(c[0].Messages, []string{"Hook 'Private::Guard::TestHook' failed: the terse fallback reason"}) {
			t.Errorf("context = %+v, want the hook event's reason", c)
		}
	})
}

// Tests of the fixes G.9-D4 made, and of what the port adds.
func TestDiagnoserFixes(t *testing.T) {
	t.Run("a change set with no changes doesn't hide one that failed", func(t *testing.T) {
		e := newEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "MyStack"})
		e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "MyStack", Name: "empty-cs", Status: "FAILED", StatusReason: "The submitted information didn't contain changes."})
		e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "MyStack", Name: "bad-cs", Status: "FAILED", StatusReason: "Template error"})
		if p := wantProblem(t, e.diagnoser().FromFresh(t.Context(), "MyStack"), cdkerr.ProblemSourceChangeSet); p.Source.ChangeSetName != "bad-cs" {
			t.Errorf("diagnosed %s, want bad-cs", p.Source.ChangeSetName)
		}
	})
	t.Run("every page of change sets is read", func(t *testing.T) {
		e := newEnv(t)
		e.m.Reset(awsfake.CloudFormationOptions{PageSize: 1})
		e.m.CreateStackSync(awsfake.StackSetup{Name: "MyStack"})
		e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "MyStack", Name: "good-cs", Status: "CREATE_COMPLETE"})
		e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "MyStack", Name: "bad-cs", Status: "FAILED", StatusReason: "Template error"})
		if p := wantProblem(t, e.diagnoser().FromFresh(t.Context(), "MyStack"), cdkerr.ProblemSourceChangeSet); p.Source.ChangeSetName != "bad-cs" {
			t.Errorf("diagnosed %s, want bad-cs", p.Source.ChangeSetName)
		}
	})
	t.Run("every page of hook results is read", func(t *testing.T) {
		e := newEnv(t)
		second := lambdaHookSummary()
		second.TypeName = aws.String("Example::CFNHook::Second")
		second.HookResultId = nil
		e.f.On("ListHookResults",
			awsfake.QueryResponse("ListHookResults", &cloudformation.ListHookResultsOutput{HookResults: []types.HookResultSummary{{TypeName: aws.String("Passed"), Status: types.HookStatusHookCompleteSucceeded}}, NextToken: aws.String("page-2")}),
			awsfake.QueryResponse("ListHookResults", &cloudformation.ListHookResultsOutput{HookResults: []types.HookResultSummary{second}}),
		)
		p := wantProblem(t, e.diagnoser().ChangeSet(t.Context(), failedByHook(), diagnose.ChangeSetOptions{}), cdkerr.ProblemSourceChangeSet)
		if len(p.Problems) != 1 || !strings.HasPrefix(p.Problems[0].Message, "Hook 'Example::CFNHook::Second' failed") {
			t.Errorf("problems = %+v, want the second page's hook", p.Problems)
		}
		if calls := e.f.CallsTo("ListHookResults"); len(calls) != 2 || calls[1].Params.Get("NextToken") != "page-2" {
			t.Errorf("ListHookResults calls = %+v, want two pages", calls)
		}
	})
	t.Run("a nested stack's own problem keeps its path", func(t *testing.T) {
		// Upstream's tracer shortens the list of nested stacks it is given, which the problem shares.
		e := newEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "ParentStack"})
		e.m.CreateStackSync(awsfake.StackSetup{Name: "NestedStack"})
		nestedID := e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "NestedStack", Name: "nested-cs", Status: "FAILED", StatusReason: "Some nested error"})
		e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "ParentStack", Name: "parent-cs", Status: "FAILED", StatusReason: "Nested change set " + nestedID + " failed", Changes: []types.Change{nestedStackChange(nestedID)}})
		stack := writeStack(t, `{"Resources": {"NestedStackResource": {"Type": "AWS::CloudFormation::Stack"}}}`, `{}`)
		d := diagnose.New(diagnose.Options{CFN: e.cfn, IO: iohelper.New(e.rec, iohost.ActionDiagnose), Tracer: diagnose.NewStackTracer(stack), TopLevelStackHierarchicalID: "TestStack"}).FromFresh(t.Context(), "ParentStack")
		p := wantProblem(t, d, cdkerr.ProblemSourceChangeSet)
		if len(p.Problems) != 1 || !slices.Equal(p.Problems[0].ParentStackLogicalIDs, []string{"NestedStackResource"}) {
			t.Fatalf("problems = %+v, want the nested stack's, in NestedStackResource", p.Problems)
		}
		if want := "Failed to create change set nested-cs:\nTestStack/Nested stack NestedStackResource  (AWS::CloudFormation::Stack)\n  Some nested error"; diagnose.Format(p) != want {
			t.Errorf("Format() = %q, want %q", diagnose.Format(p), want)
		}
	})
	t.Run("the error of a failed deployment carries its diagnosis", func(t *testing.T) {
		e := newEnv(t)
		errs := []stackevents.ResourceError{{StackARN: "arn:stack", LogicalID: "MyBucket", ResourceType: "AWS::S3::Bucket", Message: "Access Denied", ErrorCode: "S3Bucket:AccessDenied"}}
		d := e.diagnoser().FromErrors(t.Context(), errs, updateFailed, diagnose.ErrorsOptions{})
		ce, ok := errors.AsType[*cdkerr.Error](d.Err())
		if !ok || ce.Kind != cdkerr.KindDeployment || ce.DeploymentCode != "S3Bucket:AccessDenied" || ce.Diagnosis != d.Problem {
			t.Fatalf("Err() = %#v, want a deployment error carrying the diagnosis", d.Err())
		}
		if want := "Resource updates failed:\nTestStack/MyBucket  (AWS::S3::Bucket MyBucket)\n  Access Denied"; ce.Error() != want {
			t.Errorf("Error() = %q, want %q", ce.Error(), want)
		}
	})
	t.Run("a cancelled diagnosis wraps the context's error", func(t *testing.T) {
		e := newEnv(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		d := e.diagnoser().FromFresh(ctx, "MyStack")
		if d.Kind != diagnose.ErrorDiagnosing || !errors.Is(d.Err(), context.Canceled) {
			t.Errorf("diagnosis = %+v, want an error diagnosing that wraps context.Canceled", d)
		}
		if ce, ok := errors.AsType[*cdkerr.Error](d.Err()); !ok || ce.DeploymentCode != "ErrorDiagnosisFailed" {
			t.Errorf("Err() = %#v, want code ErrorDiagnosisFailed", d.Err())
		}
	})
	t.Run("the DescribeEvents warning names the bootstrap version", func(t *testing.T) {
		e := newEnv(t)
		e.failWith("DescribeEvents", "AccessDenied", "not authorized")
		d := e.diagnoser(func(o *diagnose.Options) { o.ToolkitVersion = func(context.Context) (int, error) { return 21, nil } }).ChangeSet(t.Context(), failedByHook(), diagnose.ChangeSetOptions{})
		wantProblem(t, d, cdkerr.ProblemSourceChangeSet)
		var warnings []string
		for _, m := range e.rec.Messages() {
			if m.Level == iohost.LevelWarn {
				warnings = append(warnings, m.Text)
			}
		}
		want := "Could not retrieve additional details about change set creation errors (AccessDenied: not authorized). Make sure you have permissions to call the DescribeEvents API, or re-bootstrap your environment by running 'cdk bootstrap' to update the Bootstrap CDK Toolkit stack. Bootstrap toolkit stack version 30 or later is needed; current version: 21."
		if !slices.Equal(warnings, []string{want}) {
			t.Errorf("warnings = %q, want %q", warnings, want)
		}
	})
}

// writeStack writes an assembly with one stack, MyStack, with the given template and artifact metadata, and returns the stack.
func writeStack(t *testing.T, template, metadata string, files ...string) *cloudassembly.Stack {
	t.Helper()
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("MyStack.template.json", template)
	write("manifest.json", `{"version": "54.0.0", "artifacts": {"MyStack": {"type": "aws:cloudformation:stack", "environment": "aws://123456789012/us-east-1", "properties": {"templateFile": "MyStack.template.json"}, "metadata": `+metadata+`}}}`)
	for i := 0; i+1 < len(files); i += 2 {
		write(files[i], files[i+1])
	}
	a, err := cloudassembly.Load(dir, cloudassembly.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return a.Stacks()[0]
}
