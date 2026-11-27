// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package toolkit

import (
	"errors"
	"net/http"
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
)

// The tests that the diagnose and deploy actions give their diagnoses exploration access, through the stack's lookup role.

const (
	exploreLookupRole = "arn:aws:iam::11111:role/lookup"
	loggerToken       = "arn:aws:lambda:eu-west-3:11111:function:logger"
)

// loggerResources is a custom resource whose function is logger, failing in the model when fail is set.
func loggerResources(fail bool) map[string]any {
	props := map[string]any{"ServiceToken": loggerToken}
	if fail {
		props["Fail"] = true
	}
	return map[string]any{"Logger": map[string]any{"Type": "Custom::Logger", "Properties": props}}
}

// answerLoggerLogs answers FilterLogEvents with the function's denied call.
func answerLoggerLogs(f *awsfake.Server) {
	f.On("FilterLogEvents", `{"events": [{"message": "2026-06-19T18:25:11.112Z\treq-1\tERROR\tAccessDenied: not allowed"}]}`)
}

// wantLookupSigned checks that FilterLogEvents was called, signed with the lookup role's credentials.
func wantLookupSigned(t *testing.T, f *awsfake.Server) {
	t.Helper()
	calls := f.CallsTo("FilterLogEvents")
	if len(calls) == 0 {
		t.Fatal("the function's logs weren't read")
	}
	for _, c := range calls {
		if auth := c.Header.Get("Authorization"); !strings.Contains(auth, "Credential=ASIA") {
			t.Errorf("FilterLogEvents was signed with %q, want the lookup role's credentials", auth)
		}
	}
}

func TestDiagnoseExplores(t *testing.T) {
	e := newDiagnoseEnv(t)
	e.f.RegisterRole("11111", exploreLookupRole)
	e.f.On("GetParameter", `{"Parameter": {"Name": "/cdk-bootstrap/hnb659fds/version", "Type": "String", "Value": "21"}}`)
	answerLoggerLogs(e.f)
	synctest.Test(t, func(t *testing.T) {
		if _, err := e.cfn.CreateStack(t.Context(), &cloudformation.CreateStackInput{StackName: aws.String("Stack"), TemplateBody: aws.String(`{"Resources": {"Logger": {"Type": "Custom::Logger", "Properties": {"ServiceToken": "` + loggerToken + `", "Fail": true}}}}`), DisableRollback: aws.Bool(true)}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		dir := t.TempDir()
		writeTestFile(t, filepath.Join(dir, "Stack.template.json"), `{"Resources": {}}`)
		writeTestFile(t, filepath.Join(dir, "manifest.json"), `{"version": "54.0.0", "artifacts": {"Stack": {"type": "aws:cloudformation:stack", "environment": "aws://11111/eu-west-3", "properties": {"templateFile": "Stack.template.json", "lookupRole": {"arn": "`+exploreLookupRole+`", "requiresBootstrapStackVersion": 8, "bootstrapStackVersionSsmParameter": "/cdk-bootstrap/hnb659fds/version"}}}}}`)
		if _, err := e.tk.Diagnose(t.Context(), FromAssemblyDirectory(dir, AssemblyDirectoryOptions{}), DiagnoseOptions{}); err != nil {
			t.Fatal(err)
		}
	})
	texts := diagnosisTexts(e.rec)
	if len(texts) != 1 || !strings.Contains(texts[0], "Logs from /aws/lambda/logger:") || !strings.Contains(texts[0], "ERROR AccessDenied: not allowed") {
		t.Errorf("diagnosis messages = %q, want the function's logs", texts)
	}
	wantLookupSigned(t, e.f)
}

// failLogger answers DescribeStackEvents with Logger's failure, as CloudFormation reports a resource that fails a change set's execution, which the model doesn't.
func failLogger(f *awsfake.Server) {
	f.Handle("DescribeStackEvents", func(c awsfake.Call) awsfake.Response {
		event := types.StackEvent{StackId: aws.String(c.Params.Get("StackName")), StackName: aws.String("Failing"), EventId: aws.String("failed"), LogicalResourceId: aws.String("Logger"), ResourceType: aws.String("Custom::Logger"), ResourceStatus: types.ResourceStatusCreateFailed, ResourceStatusReason: aws.String("Received response status [FAILED] from custom resource"), Timestamp: aws.Time(time.Now())}
		return awsfake.Response{Status: http.StatusOK, Body: awsfake.QueryResponse("DescribeStackEvents", &cloudformation.DescribeStackEventsOutput{StackEvents: []types.StackEvent{event}})}
	})
}

func TestDeployExplores(t *testing.T) {
	lookup := map[string]any{"lookupRole": map[string]any{"arn": exploreLookupRole}}
	assumedLookup := func(f *awsfake.Server) bool {
		return slices.ContainsFunc(f.AssumedRoles(), func(r awsfake.AssumedRole) bool { return r.RoleARN == exploreLookupRole })
	}
	t.Run("a failed deployment's diagnosis looks into the failure through the lookup role", func(t *testing.T) {
		e := newDeployEnv(t)
		e.f.RegisterRole("11111", exploreLookupRole)
		answerLoggerLogs(e.f)
		failLogger(e.f)
		dir := writeAssembly(t, handStack{id: "Failing", resources: loggerResources(true), props: lookup})
		_, err := e.deploy(t, inDir(dir), DeployOptions{})
		ce, ok := errors.AsType[*cdkerr.Error](err)
		if !ok || ce.Diagnosis == nil || len(ce.Diagnosis.Problems) == 0 {
			t.Fatalf("Deploy() = %v, want a diagnosed deployment error", err)
		}
		var found bool
		for _, c := range ce.Diagnosis.Problems[0].AdditionalContext {
			found = found || c.Source == "Custom Resource Lambda Logs" && slices.Contains(c.Messages, "ERROR AccessDenied: not allowed")
		}
		if !found {
			t.Errorf("contexts = %+v, want the function's logs", ce.Diagnosis.Problems[0].AdditionalContext)
		}
		wantLookupSigned(t, e.f)
	})
	t.Run("a deployment that succeeds doesn't reach the lookup role", func(t *testing.T) {
		e := newDeployEnv(t)
		e.f.RegisterRole("11111", exploreLookupRole)
		dir := writeAssembly(t, handStack{id: "Fine", resources: handles("Handle"), props: lookup})
		if _, err := e.deploy(t, inDir(dir), DeployOptions{}); err != nil {
			t.Fatal(err)
		}
		if assumedLookup(e.f) {
			t.Errorf("assumed roles = %+v, want no lookup role", e.f.AssumedRoles())
		}
	})
}
