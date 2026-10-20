// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The hostMessageFromDiagnosis tests from upstream's diagnosis-formatting.test.ts, as tests of the three messages' texts and payloads; upstream has no test of the diagnose action, so the rest are the port's (M.9-D8).

// diagnosisProblem returns a resource problem as upstream's tests' tracedError makes one, changed by edit.
func diagnosisProblem(edit func(*cdkerr.ResourceProblem)) cdkerr.ResourceProblem {
	p := cdkerr.ResourceProblem{StackARN: "arn:aws:cloudformation:us-east-1:123456789012:stack/MyStack/guid", TopLevelStackHierarchicalID: "MyStack", LogicalID: "MyBucket", ResourceType: "AWS::S3::Bucket", Message: "Access Denied"}
	if edit != nil {
		edit(&p)
	}
	return p
}

func problemDiagnosis(source cdkerr.ProblemSource, problems ...cdkerr.ResourceProblem) iohost.StackDiagnosis {
	return iohost.StackDiagnosis{Kind: iohost.DiagnosisProblem, Problem: &cdkerr.Diagnosis{Source: source, Problems: problems}}
}

func deploymentProblem(status, reason string, problems ...cdkerr.ResourceProblem) iohost.StackDiagnosis {
	return problemDiagnosis(cdkerr.ProblemSource{Kind: cdkerr.ProblemSourceDeployment, StackStatus: status, StatusReason: reason}, problems...)
}

func TestDiagnosisMessage(t *testing.T) {
	tests := []struct {
		name   string
		result iohost.StackDiagnosis
		code   string
		level  iohost.Level
		want   string
	}{
		{
			name:   "no-problem",
			result: iohost.StackDiagnosis{Kind: iohost.DiagnosisNoProblem},
			code:   "CDK_TOOLKIT_I9500",
			level:  iohost.LevelInfo,
			want:   "✅ Stack MyStack: no issues found.",
		},
		{
			name:   "error-diagnosing",
			result: iohost.StackDiagnosis{Kind: iohost.DiagnosisError, Message: "Something went wrong"},
			code:   "CDK_TOOLKIT_W9501",
			level:  iohost.LevelWarn,
			want:   "⚠️ Could not diagnose stack MyStack: Something went wrong",
		},
		{
			name: "deployment failure with resource errors",
			result: deploymentProblem("UPDATE_FAILED", "Resource update failed",
				diagnosisProblem(nil),
				diagnosisProblem(func(p *cdkerr.ResourceProblem) {
					p.LogicalID, p.Message, p.ResourceType = "MyFunc", "Handler error: timeout", "AWS::Lambda::Function"
				}),
			),
			code:  "CDK_TOOLKIT_E9500",
			level: iohost.LevelError,
			want:  "❌ Stack MyStack:\nResource updates failed:\nMyStack/MyBucket  (AWS::S3::Bucket MyBucket)\n  Access Denied\n\nMyStack/MyFunc  (AWS::Lambda::Function MyFunc)\n  Handler error: timeout",
		},
		{
			name: "deployment failure with additional diagnostic context",
			result: deploymentProblem("CREATE_FAILED", "Resource creation failed", diagnosisProblem(func(p *cdkerr.ResourceProblem) {
				p.LogicalID, p.ResourceType, p.Message = "Service", "AWS::ECS::Service", "Error occurred during operation 'ECS Deployment Circuit Breaker was triggered'."
				p.AdditionalContext = []cdkerr.DiagnosticContext{
					{Source: "ECS Stopped Tasks", Messages: []string{"Task stopped: CannotPullContainerError: image not found", "(2 other failed task(s) not shown)"}, Link: "https://us-east-1.console.aws.amazon.com/ecs/v2/clusters/c/services/s/tasks", LinkLabel: "Tasks"},
					{Source: "CloudWatch Logs", Messages: []string{"No CloudWatch Logs found."}},
				}
			})),
			code:  "CDK_TOOLKIT_E9500",
			level: iohost.LevelError,
			want:  "❌ Stack MyStack:\nResource updates failed:\nMyStack/Service  (AWS::ECS::Service Service)\n  Error occurred during operation 'ECS Deployment Circuit Breaker was triggered'.\n\n   Task stopped: CannotPullContainerError: image not found\n   (2 other failed task(s) not shown)\n   Tasks: https://us-east-1.console.aws.amazon.com/ecs/v2/clusters/c/services/s/tasks\n\n   No CloudWatch Logs found.",
		},
		{
			name:   "deployment failure without resource errors",
			result: deploymentProblem("UPDATE_FAILED", "Resource update failed"),
			code:   "CDK_TOOLKIT_E9500",
			level:  iohost.LevelError,
			want:   "❌ Stack MyStack:\nResource updates failed (UPDATE_FAILED): Resource update failed",
		},
		{
			name: "change set failure with resource errors",
			result: problemDiagnosis(cdkerr.ProblemSource{Kind: cdkerr.ProblemSourceChangeSet, ChangeSetName: "cdk-deploy-cs", ChangeSetStatus: "FAILED", StatusReason: "Template error"}, diagnosisProblem(func(p *cdkerr.ResourceProblem) {
				p.Message = "Invalid property"
			})),
			code:  "CDK_TOOLKIT_E9500",
			level: iohost.LevelError,
			want:  "❌ Stack MyStack:\nFailed to create change set cdk-deploy-cs:\nMyStack/MyBucket  (AWS::S3::Bucket MyBucket)\n  Invalid property",
		},
		{
			name: "change set failure with multiple errors for the same resource",
			result: problemDiagnosis(cdkerr.ProblemSource{Kind: cdkerr.ProblemSourceEarlyValidation, ChangeSetName: "my-cs"},
				cdkerr.ResourceProblem{ErrorCode: "PROPERTY_VALIDATION_VALIDATION_ERROR", LogicalID: "BadPolicy", Message: "Required property [PolicyDocument] not found (at /Resources/BadPolicy/Properties)", ResourceType: "AWS::IAM::Policy", TopLevelStackHierarchicalID: "TestStack"},
				cdkerr.ResourceProblem{ErrorCode: "PROPERTY_VALIDATION_VALIDATION_ERROR", LogicalID: "BadPolicy", Message: "Required property [PolicyName] not found (at /Resources/BadPolicy/Properties)", ResourceType: "AWS::IAM::Policy", TopLevelStackHierarchicalID: "TestStack"},
			),
			code:  "CDK_TOOLKIT_E9500",
			level: iohost.LevelError,
			want:  "❌ Stack MyStack:\nEarly validation failed for change set my-cs:\nTestStack/BadPolicy  (AWS::IAM::Policy BadPolicy)\n  Required property [PolicyDocument] not found (at /Resources/BadPolicy/Properties)\n  Required property [PolicyName] not found (at /Resources/BadPolicy/Properties)",
		},
		{
			name:   "change set failure without resource errors",
			result: problemDiagnosis(cdkerr.ProblemSource{Kind: cdkerr.ProblemSourceChangeSet, ChangeSetName: "cdk-deploy-cs", ChangeSetStatus: "FAILED", StatusReason: "Template format error"}),
			code:   "CDK_TOOLKIT_E9500",
			level:  iohost.LevelError,
			want:   "❌ Stack MyStack:\nFailed to create change set cdk-deploy-cs: Template format error",
		},
		{
			name: "early validation failure with resource errors",
			result: problemDiagnosis(cdkerr.ProblemSource{Kind: cdkerr.ProblemSourceEarlyValidation, ChangeSetName: "cdk-deploy-cs"}, diagnosisProblem(func(p *cdkerr.ResourceProblem) {
				p.Message = "Resource already exists (at /Resources/MyBucket)"
			})),
			code:  "CDK_TOOLKIT_E9500",
			level: iohost.LevelError,
			want:  "❌ Stack MyStack:\nEarly validation failed for change set cdk-deploy-cs:\nMyStack/MyBucket  (AWS::S3::Bucket MyBucket)\n  Resource already exists (at /Resources/MyBucket)",
		},
		{
			name: "resource error with source trace",
			result: deploymentProblem("UPDATE_FAILED", "failed", diagnosisProblem(func(p *cdkerr.ResourceProblem) {
				p.SourceTrace = &cdkerr.SourceTrace{ConstructPath: "MyStack/MyBucket/Resource", CreationStackTrace: []string{"at new Bucket (lib/bucket.ts:42)", "at new MyStack (lib/stack.ts:10)"}}
			})),
			code:  "CDK_TOOLKIT_E9500",
			level: iohost.LevelError,
			want:  "❌ Stack MyStack:\nResource updates failed:\nMyStack/MyBucket/Resource  (AWS::S3::Bucket MyBucket)\n  Access Denied\nSource Location: at new Bucket (lib/bucket.ts:42)\n                 at new MyStack (lib/stack.ts:10)",
		},
		{
			name: "resource error in nested stack without source trace",
			result: deploymentProblem("UPDATE_FAILED", "failed", diagnosisProblem(func(p *cdkerr.ResourceProblem) {
				p.ParentStackLogicalIDs = []string{"NestedStackA"}
			})),
			code:  "CDK_TOOLKIT_E9500",
			level: iohost.LevelError,
			want:  "❌ Stack MyStack:\nResource updates failed:\nMyStack/Nested stack NestedStackA/MyBucket  (AWS::S3::Bucket MyBucket)\n  Access Denied",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stack := iohost.DiagnosedStack{StackName: "MyStack", HierarchicalID: "MyStack", Result: tt.result}
			msg := diagnosisMessage(stack)
			if msg.Code != tt.code || msg.Level != tt.level {
				t.Errorf("message is %s at %s, want %s at %s", msg.Code, msg.Level, tt.code, tt.level)
			}
			if msg.Text != tt.want {
				t.Errorf("text = %q, want %q", msg.Text, tt.want)
			}
			if !reflect.DeepEqual(msg.Data, stack) {
				t.Errorf("payload = %#v, want %#v", msg.Data, stack)
			}
		})
	}
}

// diagnoseEnv is a toolkit whose AWS access goes through the fake, as fakeToolkit's, with a model of CloudFormation and a client of it in region eu-west-3.
type diagnoseEnv struct {
	tk  *Toolkit
	rec *toolkittest.Recorder
	f   *awsfake.Server
	m   *awsfake.CloudFormation
	cfn *cloudformation.Client
}

// newDiagnoseEnv returns a diagnoseEnv whose ListHookResults lists no hooks, since the model doesn't answer it.
func newDiagnoseEnv(t *testing.T) *diagnoseEnv {
	t.Helper()
	tk, rec, f := fakeToolkit(t)
	f.On("ListHookResults", awsfake.QueryResponse("ListHookResults", &cloudformation.ListHookResultsOutput{}))
	return &diagnoseEnv{tk: tk, rec: rec, f: f, m: awsfake.NewCloudFormation(f, awsfake.CloudFormationOptions{}), cfn: cloudformation.NewFromConfig(f.ConfigFor("eu-west-3"))}
}

// bucketTemplate is a template with one bucket, which fails to deploy in the model, and which the source tracer traces to its construct path.
const bucketTemplate = `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"Fail": true}, "Metadata": {"aws:cdk:path": "%s/Bucket/Resource"}}}}`

// diagnoseSource returns a source of the assembly diagnoseAssembly writes.
func diagnoseSource(t *testing.T, names []string, otherAccount ...string) Source {
	t.Helper()
	return FromAssemblyDirectory(diagnoseAssembly(t, names, otherAccount...), AssemblyDirectoryOptions{})
}

// diagnoseAssembly writes an assembly holding stacks of the given names, in that order, each an artifact whose ID is its name, with a bucketTemplate, in environment aws://<account>/eu-west-3, where account is 11111, the fake's default credentials' account, unless the name is in otherAccount, and returns its directory.
func diagnoseAssembly(t *testing.T, names []string, otherAccount ...string) string {
	t.Helper()
	dir := t.TempDir()
	var artifacts []string
	for _, name := range names {
		writeTestFile(t, filepath.Join(dir, name+".template.json"), fmt.Sprintf(bucketTemplate, name))
		account := "11111"
		if slices.Contains(otherAccount, name) {
			account = "99999"
		}
		artifacts = append(artifacts, fmt.Sprintf(`%q: {"type": "aws:cloudformation:stack", "environment": "aws://%s/eu-west-3", "properties": {"templateFile": "%s.template.json"}}`, name, account, name))
	}
	writeTestFile(t, filepath.Join(dir, "manifest.json"), `{"version": "54.0.0", "artifacts": {`+strings.Join(artifacts, ", ")+`}}`)
	return dir
}

// healthy sets up stacks of the given names, deployed.
func (e *diagnoseEnv) healthy(names ...string) {
	for _, name := range names {
		e.m.CreateStackSync(awsfake.StackSetup{Name: name})
	}
}

// resultSummary returns each stack's name and kind, as "Name kind".
func resultSummary(res *DiagnoseResult) []string {
	if res == nil {
		return nil
	}
	var out []string
	for _, s := range res.Stacks {
		out = append(out, s.StackName+" "+string(s.Result.Kind))
	}
	return out
}

// diagnosisTexts returns the text of each diagnosis message, in the order they were sent.
func diagnosisTexts(rec *toolkittest.Recorder) []string {
	var out []string
	for _, m := range rec.Messages() {
		if strings.HasSuffix(m.Code, "9500") || m.Code == "CDK_TOOLKIT_W9501" {
			out = append(out, m.Text)
		}
	}
	return out
}

func TestDiagnoseFailedSandboxStacks(t *testing.T) {
	e := newDiagnoseEnv(t)
	synctest.Test(t, func(t *testing.T) {
		// A stack whose deployment failed, left CREATE_FAILED with rollback disabled.
		for _, name := range []string{"Failed", "Hooked"} {
			if _, err := e.cfn.CreateStack(t.Context(), &cloudformation.CreateStackInput{StackName: aws.String(name), TemplateBody: aws.String(fmt.Sprintf(bucketTemplate, name)), DisableRollback: aws.Bool(true)}); err != nil {
				t.Fatal(err)
			}
		}
		// A stack whose last change set failed early validation.
		e.healthy("Early")
		e.m.OverrideNextEarlyValidationErrors(awsfake.EarlyValidationError{LogicalID: "Bucket", ResourceType: "AWS::S3::Bucket", StatusReason: "Resource already exists", Path: "/Resources/Bucket"})
		if _, err := e.cfn.CreateChangeSet(t.Context(), &cloudformation.CreateChangeSetInput{StackName: aws.String("Early"), ChangeSetName: aws.String("cdk-deploy-change-set"), TemplateBody: aws.String(fmt.Sprintf(bucketTemplate, "Early"))}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		// A stack whose resource a hook failed, whose details the diagnosis fetches.
		e.m.EditStack("Hooked", func(st *awsfake.FakeStack) {
			i := slices.IndexFunc(st.Events, func(ev types.StackEvent) bool {
				return aws.ToString(ev.LogicalResourceId) == "Bucket" && ev.ResourceStatus == types.ResourceStatusCreateFailed
			})
			st.Events[i].ResourceStatusReason = aws.String("The following hook(s) failed: [Private::Guard::TestHook]")
			hook := st.Events[i]
			hook.EventId, hook.ResourceStatus, hook.ResourceStatusReason = aws.String("hook-event"), "", nil
			hook.Timestamp = aws.Time(hook.Timestamp.Add(-time.Millisecond))
			hook.HookType, hook.HookStatus, hook.HookStatusReason = aws.String("Private::Guard::TestHook"), types.HookStatusHookCompleteFailed, aws.String("Bucket is not compliant")
			st.Events = slices.Insert(st.Events, i+1, hook)
		})
		e.healthy("Healthy")
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Busy", Status: "UPDATE_IN_PROGRESS"})

		dir := diagnoseAssembly(t, []string{"Failed", "Hooked", "Early", "Healthy", "Missing", "Busy"})
		res, err := e.tk.Diagnose(t.Context(), FromAssemblyDirectory(dir, AssemblyDirectoryOptions{}), DiagnoseOptions{Concurrency: 2})
		if err != nil {
			t.Fatal(err)
		}
		wantNoLocks(t, dir)
		want := []string{"Failed problem", "Hooked problem", "Early problem", "Healthy no-problem", "Missing error-diagnosing", "Busy error-diagnosing"}
		if got := resultSummary(res); !slices.Equal(got, want) {
			t.Errorf("result = %q, want %q", got, want)
		}
		wantTexts := map[string]string{
			// The model gives a failed resource's event no reason, so the problem has no message.
			"Failed":  "❌ Stack Failed:\nResource updates failed:\nFailed/Bucket/Resource  (AWS::S3::Bucket Bucket)",
			"Hooked":  "❌ Stack Hooked:\nResource updates failed:\nHooked/Bucket/Resource  (AWS::S3::Bucket Bucket)\n  The following hook(s) failed: [Private::Guard::TestHook]\n\n   Hook 'Private::Guard::TestHook' failed: Bucket is not compliant",
			"Early":   "❌ Stack Early:\nEarly validation failed for change set cdk-deploy-change-set:\nEarly/Bucket/Resource  (AWS::S3::Bucket Bucket)\n  Resource already exists (at /Resources/Bucket)",
			"Healthy": "✅ Stack Healthy: no issues found.",
			"Missing": "⚠️ Could not diagnose stack Missing: Stack with id Missing does not exist",
			"Busy":    "⚠️ Could not diagnose stack Busy: Stack with name Busy is currently being updated (UPDATE_IN_PROGRESS). Try again when it's finished.",
		}
		texts := diagnosisTexts(e.rec)
		if len(texts) != len(wantTexts) {
			t.Errorf("diagnosis messages = %q, want one per stack", texts)
		}
		for _, s := range res.Stacks {
			if want := wantTexts[s.StackName]; !slices.Contains(texts, want) {
				t.Errorf("no message %q among %q", want, texts)
			}
		}
		for _, m := range e.rec.Messages() {
			if strings.HasSuffix(m.Code, "9500") || m.Code == "CDK_TOOLKIT_W9501" {
				if m.Action != iohost.ActionDiagnose {
					t.Errorf("%s has action %q, want diagnose", m.Code, m.Action)
				}
				ds, _ := m.Data.(iohost.DiagnosedStack)
				if i := slices.IndexFunc(res.Stacks, func(s iohost.DiagnosedStack) bool { return s.StackName == ds.StackName }); i < 0 || !reflect.DeepEqual(res.Stacks[i], ds) {
					t.Errorf("payload %#v isn't the result's entry", m.Data)
				}
			}
		}
		if p := res.Stacks[0].Result.Problem; p == nil || p.Source.StackStatus != "CREATE_FAILED" || p.Problems[0].TopLevelStackHierarchicalID != "Failed" {
			t.Errorf("Failed's problem = %+v, want one found in its CREATE_FAILED deployment, located in Failed", p)
		}
		for _, s := range res.Stacks {
			if s.HierarchicalID != s.StackName {
				t.Errorf("%s's hierarchical ID = %q, want its artifact ID", s.StackName, s.HierarchicalID)
			}
		}
	})
}

// failDescribeEvents makes DescribeEvents denied.
func (e *diagnoseEnv) failDescribeEvents() {
	e.f.OnError("DescribeEvents", http.StatusBadRequest, "<ErrorResponse><Error><Type>Sender</Type><Code>AccessDenied</Code><Message>not authorized</Message></Error><RequestId>1</RequestId></ErrorResponse>")
}

// A toolkit with no ToolkitStackName reads CDKToolkit's version, as upstream's diagnose does without its toolkitStackName option.
func TestDiagnoseReadsTheDefaultToolkitStack(t *testing.T) {
	testDiagnoseReadsToolkitStack(t, "", "21")
}

// A toolkit made with ToolkitStackName reads that stack's version, as deploy, rollback, bootstrap and destroy do (M.9-D3).
// Upstream's diagnose would read CDKToolkit's 21 here, since it ignores the toolkit's toolkitStackName and falls back to DEFAULT_TOOLKIT_STACK_NAME when the action's own option isn't given.
func TestDiagnoseReadsTheToolkitsToolkitStack(t *testing.T) {
	testDiagnoseReadsToolkitStack(t, "MyToolkit", "35")
}

// testDiagnoseReadsToolkitStack diagnoses, with a toolkit made with toolkitStackName as its ToolkitStackName, a stack whose change set failed, with DescribeEvents denied, beside CDKToolkit at version 21 and MyToolkit at version 35, and checks that the warning names the version want.
func testDiagnoseReadsToolkitStack(t *testing.T, toolkitStackName, want string) {
	t.Helper()
	e := newDiagnoseEnv(t)
	cfg := e.f.ConfigFor("eu-west-3")
	tk, err := New(Options{Host: e.rec, AWS: AWSOptions{Config: &cfg}, ToolkitStackName: toolkitStackName})
	if err != nil {
		t.Fatal(err)
	}
	e.tk = tk
	e.m.CreateStackSync(awsfake.StackSetup{Name: "CDKToolkit", Outputs: []types.Output{{OutputKey: aws.String("BootstrapVersion"), OutputValue: aws.String("21")}}})
	e.m.CreateStackSync(awsfake.StackSetup{Name: "MyToolkit", Outputs: []types.Output{{OutputKey: aws.String("BootstrapVersion"), OutputValue: aws.String("35")}}})
	e.healthy("Changed")
	e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "Changed", Name: "cdk-deploy-change-set", Status: "FAILED", StatusReason: "Template error"})
	e.failDescribeEvents()

	res, err := e.tk.Diagnose(t.Context(), diagnoseSource(t, []string{"Changed"}), DiagnoseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := resultSummary(res); !slices.Equal(got, []string{"Changed problem"}) {
		t.Errorf("result = %q", got)
	}
	warning := "Could not retrieve additional details about change set creation errors (AccessDenied: not authorized). Make sure you have permissions to call the DescribeEvents API, or re-bootstrap your environment by running 'cdk bootstrap' to update the Bootstrap CDK Toolkit stack. Bootstrap toolkit stack version 30 or later is needed; current version: " + want + "."
	var warnings []string
	for _, m := range e.rec.Messages() {
		if m.Level == iohost.LevelWarn {
			warnings = append(warnings, m.Text)
		}
	}
	if !slices.Equal(warnings, []string{warning}) {
		t.Errorf("warnings = %q, want %q", warnings, warning)
	}
}

func TestDiagnoseCancelledReadingTheToolkitStack(t *testing.T) {
	e := newDiagnoseEnv(t)
	e.healthy("Changed")
	e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "Changed", Name: "cdk-deploy-change-set", Status: "FAILED", StatusReason: "Template error"})
	e.failDescribeEvents()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e.f.Handle("DescribeStacks", func(c awsfake.Call) awsfake.Response {
		if strings.Contains(c.Body, "CDKToolkit") {
			cancel()
			return awsfake.Response{Status: http.StatusBadRequest, Body: "<ErrorResponse><Error><Type>Sender</Type><Code>Throttling</Code><Message>slow down</Message></Error><RequestId>1</RequestId></ErrorResponse>"}
		}
		return e.m.Serve(c)
	})
	res, err := e.tk.Diagnose(ctx, diagnoseSource(t, []string{"Changed"}), DiagnoseOptions{})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	if got := resultSummary(res); len(got) != 0 {
		t.Errorf("result = %q, want none", got)
	}
	if got := diagnosisTexts(e.rec); len(got) != 0 {
		t.Errorf("diagnosis messages = %q, want none", got)
	}
}

func TestDiagnoseUsesTheLookupRole(t *testing.T) {
	e := newDiagnoseEnv(t)
	e.f.RegisterRole("11111", "arn:aws:iam::11111:role/lookup")
	e.f.On("GetParameter", `{"Parameter": {"Name": "/cdk-bootstrap/hnb659fds/version", "Type": "String", "Value": "21"}}`)
	e.healthy("Stack")
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "Stack.template.json"), `{"Resources": {}}`)
	writeTestFile(t, filepath.Join(dir, "manifest.json"), `{"version": "54.0.0", "artifacts": {"Stack": {"type": "aws:cloudformation:stack", "environment": "aws://11111/eu-west-3", "properties": {"templateFile": "Stack.template.json", "lookupRole": {"arn": "arn:aws:iam::11111:role/lookup", "requiresBootstrapStackVersion": 8, "bootstrapStackVersionSsmParameter": "/cdk-bootstrap/hnb659fds/version"}}}}}`)

	if _, err := e.tk.Diagnose(t.Context(), FromAssemblyDirectory(dir, AssemblyDirectoryOptions{}), DiagnoseOptions{}); err != nil {
		t.Fatal(err)
	}
	// The lookup role's bootstrap version is checked, with the registry's SSM read.
	if n := len(e.f.CallsTo("GetParameter")); n != 1 {
		t.Errorf("read the bootstrap version %d times, want once", n)
	}
	if r := e.f.AssumedRoles(); len(r) != 1 || r[0].RoleARN != "arn:aws:iam::11111:role/lookup" {
		t.Errorf("assumed roles = %+v, want the lookup role", r)
	}
	for _, c := range e.f.CallsTo("DescribeStacks") {
		if auth := c.Header.Get("Authorization"); !strings.Contains(auth, "Credential=ASIA") {
			t.Errorf("DescribeStacks was signed with %q, want the lookup role's credentials", auth)
		}
	}
	if len(e.f.CallsTo("DescribeStacks")) == 0 {
		t.Error("the stack wasn't described")
	}
}

func TestDiagnoseConcurrency(t *testing.T) {
	tests := []struct {
		concurrency int
		want        int
	}{
		{0, 10},
		{3, 3},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprint(tt.concurrency), func(t *testing.T) {
			e := newDiagnoseEnv(t)
			var names []string
			for i := range 12 {
				names = append(names, fmt.Sprintf("Stack%02d", i))
			}
			e.healthy(names...)
			var mu sync.Mutex
			running, most := 0, 0
			e.f.Handle("DescribeStacks", func(c awsfake.Call) awsfake.Response {
				mu.Lock()
				running++
				most = max(most, running)
				mu.Unlock()
				time.Sleep(time.Second)
				mu.Lock()
				running--
				mu.Unlock()
				return e.m.Serve(c)
			})
			synctest.Test(t, func(t *testing.T) {
				res, err := e.tk.Diagnose(t.Context(), diagnoseSource(t, names), DiagnoseOptions{Concurrency: tt.concurrency})
				if err != nil {
					t.Fatal(err)
				}
				if len(res.Stacks) != len(names) {
					t.Errorf("diagnosed %d stacks, want %d", len(res.Stacks), len(names))
				}
			})
			if most != tt.want {
				t.Errorf("at most %d stacks were diagnosed at once, want %d", most, tt.want)
			}
		})
	}
}

func TestDiagnoseNegativeConcurrency(t *testing.T) {
	e := newDiagnoseEnv(t)
	_, err := e.tk.Diagnose(t.Context(), diagnoseSource(t, []string{"Stack"}), DiagnoseOptions{Concurrency: -1})
	if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Kind != cdkerr.KindToolkit || ce.Msg != "the diagnose concurrency must not be negative, got -1" {
		t.Errorf("error = %v, want a toolkit error refusing the concurrency", err)
	}
	if m := e.rec.Messages(); len(m) != 0 {
		t.Errorf("messages = %+v, want none, not even synthesis's", m)
	}
}

func TestDiagnoseStopsAtAFailedStack(t *testing.T) {
	e := newDiagnoseEnv(t)
	e.healthy("First", "Third")
	res, err := e.tk.Diagnose(t.Context(), diagnoseSource(t, []string{"First", "Second", "Third"}, "Second"), DiagnoseOptions{Concurrency: 1})
	if ae, ok := errors.AsType[*cdkerr.Error](err); !ok || ae.Kind != cdkerr.KindAuthentication || !strings.Contains(err.Error(), "99999") {
		t.Errorf("error = %v, want the authentication error of Second's account", err)
	}
	if got := resultSummary(res); !slices.Equal(got, []string{"First no-problem"}) {
		t.Errorf("result = %q, want First alone", got)
	}
	for _, c := range e.f.CallsTo("DescribeStacks") {
		if strings.Contains(c.Body, "Third") {
			t.Error("Third was diagnosed after Second failed")
		}
	}
}

func TestDiagnoseFirstStackFails(t *testing.T) {
	e := newDiagnoseEnv(t)
	e.healthy("First")
	res, err := e.tk.Diagnose(t.Context(), diagnoseSource(t, []string{"Second", "First"}, "Second"), DiagnoseOptions{Concurrency: 1})
	if err == nil {
		t.Error("Diagnose() succeeded with a stack whose environment can't be accessed")
	}
	if res == nil || res.Stacks == nil || len(res.Stacks) != 0 {
		t.Errorf("result = %+v, want an empty list of stacks", res)
	}
}

func TestDiagnoseSelection(t *testing.T) {
	e := newDiagnoseEnv(t)
	e.healthy("First", "Second")
	res, err := e.tk.Diagnose(t.Context(), diagnoseSource(t, []string{"First", "Second"}), DiagnoseOptions{Stacks: cloudassembly.Selector{Strategy: cloudassembly.StrategyPatternMustMatch, Patterns: []string{"Second"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := resultSummary(res); !slices.Equal(got, []string{"Second no-problem"}) {
		t.Errorf("result = %q, want Second alone", got)
	}
	if _, err := e.tk.Diagnose(t.Context(), diagnoseSource(t, []string{"First"}), DiagnoseOptions{Stacks: cloudassembly.Selector{Strategy: cloudassembly.StrategyPatternMustMatch, Patterns: []string{"Nope"}}}); err == nil {
		t.Error("Diagnose() succeeded with a pattern that matches no stack")
	}
}

// failingHost records messages, but fails to take those with code.
type failingHost struct {
	toolkittest.Recorder
	code string
}

var errHost = errors.New("the host failed")

func (h *failingHost) Notify(ctx context.Context, msg iohost.Message) error {
	if msg.Code == h.code {
		return errHost
	}
	return h.Recorder.Notify(ctx, msg)
}

func TestDiagnoseHostFailure(t *testing.T) {
	e := newDiagnoseEnv(t)
	e.healthy("Stack")
	cfg := e.f.ConfigFor("eu-west-3")
	tk, err := New(Options{Host: &failingHost{code: "CDK_TOOLKIT_I9500"}, AWS: AWSOptions{Config: &cfg}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := tk.Diagnose(t.Context(), diagnoseSource(t, []string{"Stack"}), DiagnoseOptions{})
	if !errors.Is(err, errHost) {
		t.Errorf("error = %v, want the host's", err)
	}
	if got := resultSummary(res); len(got) != 0 {
		t.Errorf("result = %q, want no stack, since its diagnosis wasn't reported", got)
	}
}

func TestDiagnoseKeepsStacksThatFinishAfterAFailure(t *testing.T) {
	e := newDiagnoseEnv(t)
	e.healthy("First", "Third")
	e.f.Handle("DescribeStacks", func(c awsfake.Call) awsfake.Response {
		time.Sleep(time.Second)
		return e.m.Serve(c)
	})
	synctest.Test(t, func(t *testing.T) {
		res, err := e.tk.Diagnose(t.Context(), diagnoseSource(t, []string{"First", "Second", "Third"}, "Second"), DiagnoseOptions{Concurrency: 2})
		if err == nil {
			t.Error("Diagnose() succeeded with a stack whose environment can't be accessed")
		}
		if got := resultSummary(res); !slices.Equal(got, []string{"First no-problem"}) {
			t.Errorf("result = %q, want First, which was started before Second failed", got)
		}
	})
}

func TestDiagnoseCancelled(t *testing.T) {
	e := newDiagnoseEnv(t)
	e.healthy("First", "Second", "Third")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e.f.Handle("DescribeStacks", func(c awsfake.Call) awsfake.Response {
		if strings.Contains(c.Body, "Second") {
			cancel()
		}
		return e.m.Serve(c)
	})
	synctest.Test(t, func(t *testing.T) {
		res, err := e.tk.Diagnose(ctx, diagnoseSource(t, []string{"First", "Second", "Third"}), DiagnoseOptions{Concurrency: 1})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want context.Canceled", err)
		}
		if got := resultSummary(res); !slices.Equal(got, []string{"First no-problem"}) {
			t.Errorf("result = %q, want First alone", got)
		}
		if got := diagnosisTexts(e.rec); !slices.Equal(got, []string{"✅ Stack First: no issues found."}) {
			t.Errorf("diagnosis messages = %q, want First's alone", got)
		}
		for _, c := range e.f.CallsTo("DescribeStacks") {
			if strings.Contains(c.Body, "Third") {
				t.Error("Third was diagnosed after the cancellation")
			}
		}
		calls := len(e.f.CallsTo("DescribeStacks"))
		synctest.Wait()
		if after := len(e.f.CallsTo("DescribeStacks")); after != calls {
			t.Errorf("%d calls after Diagnose returned", after-calls)
		}
	})
}
