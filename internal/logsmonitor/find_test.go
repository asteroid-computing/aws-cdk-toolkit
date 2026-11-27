// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package logsmonitor

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

const (
	stackName  = "withouterrors"
	account    = "11111"
	region     = "us-east-1"
	lookupRole = "arn:aws:iam::11111:role/cdk-hnb659fds-lookup-role-11111-us-east-1"
)

// versionsFunc is a fake of awsauth.BootstrapVersions.
type versionsFunc func() (int, error)

func (f versionsFunc) VersionFromSSMParameter(context.Context, awsauth.Target, string) (int, error) {
	return f()
}

// finder is a fake of AWS in which account 11111's lookup role can be assumed, with the access through it.
type finder struct {
	f      *awsfake.Server
	rec    *toolkittest.Recorder
	io     *iohelper.Helper
	access *awsauth.Access
}

func newFinder(t *testing.T, versions awsauth.BootstrapVersions) *finder {
	t.Helper()
	f := awsfake.New(t)
	f.RegisterUser(account, "AKIDEXAMPLE", "")
	f.RegisterRole(account, lookupRole)
	cfg := f.ConfigFor(region)
	rec := &toolkittest.Recorder{}
	io := iohelper.New(rec, iohost.ActionDeploy)
	p, err := awsauth.NewProvider(t.Context(), io, awsauth.Options{Config: &cfg})
	if err != nil {
		t.Fatal(err)
	}
	return &finder{f: f, rec: rec, io: io, access: awsauth.NewAccess(p, io, versions)}
}

// resources makes ListStackResources list the summaries, a page each.
func (x *finder) resources(pages ...[]types.StackResourceSummary) {
	var bodies []string
	for i, p := range pages {
		out := &cloudformation.ListStackResourcesOutput{StackResourceSummaries: p}
		if i < len(pages)-1 {
			out.NextToken = aws.String("page" + string(rune('2'+i)))
		}
		bodies = append(bodies, awsfake.QueryResponse("ListStackResources", out))
	}
	if len(bodies) == 0 {
		bodies = []string{awsfake.QueryResponse("ListStackResources", &cloudformation.ListStackResourcesOutput{})}
	}
	x.f.On("ListStackResources", bodies...)
}

// summary is upstream's stackSummaryOf.
func summary(logicalID, resourceType, physicalID string) types.StackResourceSummary {
	return types.StackResourceSummary{LogicalResourceId: aws.String(logicalID), PhysicalResourceId: optional(physicalID), ResourceType: aws.String(resourceType), ResourceStatus: types.ResourceStatusCreateComplete, LastUpdatedTimestamp: aws.Time(time.Now())}
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// testStack returns stack withouterrors, in account 11111, with the template and the lookup role, in an assembly of its own.
func testStack(t *testing.T, template map[string]any) *cloudassembly.Stack {
	t.Helper()
	dir := t.TempDir()
	b, err := json.Marshal(template)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stack.template.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	return &cloudassembly.Stack{
		ArtifactInfo: cloudassembly.ArtifactInfo{Assembly: &cloudassembly.Assembly{Dir: dir}, ID: stackName},
		StackName:    stackName,
		DisplayName:  stackName,
		Environment:  cloudassembly.MakeEnvironment(account, region),
		TemplateFile: "stack.template.json",
		LookupRole:   &cloudassembly.BootstrapRole{ARN: lookupRole},
	}
}

// resourcesOf returns a template with the resources.
func resourcesOf(resources map[string]any) map[string]any {
	return map[string]any{"Resources": resources}
}

func (x *finder) find(t *testing.T, s *cloudassembly.Stack) []string {
	t.Helper()
	found, err := FindLogGroups(t.Context(), x.io, x.access, s)
	if err != nil {
		t.Fatal(err)
	}
	if found.Environment != s.Environment || found.Logs == nil {
		t.Errorf("found %+v, want the stack's environment and a client", found)
	}
	for _, c := range x.f.CallsTo("ListStackResources") {
		awsfake.WantParams(t, c, map[string]string{"StackName": stackName})
	}
	return found.Groups
}

func wantGroups(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("log groups = %q, want %q", got, want)
	}
}

func TestFindLambdaLogGroup(t *testing.T) {
	x := newFinder(t, nil)
	s := testStack(t, resourcesOf(map[string]any{"Func": map[string]any{"Type": "AWS::Lambda::Function", "Properties": map[string]any{"FunctionName": "my-function"}}}))
	x.resources([]types.StackResourceSummary{summary("Func", "AWS::Lambda::Function", "my-function")})
	wantGroups(t, x.find(t, s), "/aws/lambda/my-function")
}

func TestFindLambdaLoggingConfig(t *testing.T) {
	x := newFinder(t, nil)
	s := testStack(t, resourcesOf(map[string]any{"Func": map[string]any{"Type": "AWS::Lambda::Function", "Properties": map[string]any{
		"FunctionName":  "my-function",
		"LoggingConfig": map[string]any{"LogGroup": "/this/custom/my-custom-log-group"},
	}}}))
	x.resources([]types.StackResourceSummary{summary("Func", "AWS::Lambda::Function", "my-function")})
	wantGroups(t, x.find(t, s), "/this/custom/my-custom-log-group")
}

func TestFindLambdaLoggingConfigRef(t *testing.T) {
	x := newFinder(t, nil)
	s := testStack(t, resourcesOf(map[string]any{
		"MyCustomLogGroupLogicalId": map[string]any{"Type": "AWS::Logs::LogGroup", "Properties": map[string]any{"LogGroupName": "/this/custom/my-custom-log-group"}},
		"Func": map[string]any{"Type": "AWS::Lambda::Function", "Properties": map[string]any{
			"FunctionName":  "my-function",
			"LoggingConfig": map[string]any{"LogGroup": map[string]any{"Ref": "MyCustomLogGroupLogicalId"}},
		}},
	}))
	x.resources([]types.StackResourceSummary{summary("Func", "AWS::Lambda::Function", "my-function")})
	wantGroups(t, x.find(t, s), "/this/custom/my-custom-log-group")
}

func TestFindLambdaWithoutPhysicalName(t *testing.T) {
	x := newFinder(t, nil)
	s := testStack(t, resourcesOf(map[string]any{"Func": map[string]any{"Type": "AWS::Lambda::Function"}}))
	x.resources([]types.StackResourceSummary{summary("Func", "AWS::Lambda::Function", "my-function")})
	wantGroups(t, x.find(t, s), "/aws/lambda/my-function")
}

func TestFindEmptyTemplate(t *testing.T) {
	x := newFinder(t, nil)
	s := testStack(t, map[string]any{})
	x.resources()
	wantGroups(t, x.find(t, s))
}

func TestFindECSTaskDefinitionLogGroup(t *testing.T) {
	x := newFinder(t, nil)
	s := testStack(t, resourcesOf(map[string]any{
		"LogGroup": map[string]any{"Type": "AWS::Logs::LogGroup", "Properties": map[string]any{"LogGroupName": "log_group"}},
		"Def": map[string]any{"Type": "AWS::ECS::TaskDefinition", "Properties": map[string]any{
			"Family": "app",
			"ContainerDefinitions": []any{map[string]any{"LogConfiguration": map[string]any{
				"LogDriver": "awslogs",
				"Options":   map[string]any{"awslogs-group": map[string]any{"Ref": "LogGroup"}},
			}}},
		}},
	}))
	x.resources([]types.StackResourceSummary{summary("LogGroup", "AWS::Logs::LogGroup", "log_group")})
	wantGroups(t, x.find(t, s), "log_group")
}

func TestFindStateMachineLogGroup(t *testing.T) {
	x := newFinder(t, nil)
	s := testStack(t, resourcesOf(map[string]any{
		"LogGroup": map[string]any{"Type": "AWS::Logs::LogGroup", "Properties": map[string]any{"LogGroupName": "log_group"}},
		"Def": map[string]any{"Type": "AWS::StepFunctions::StateMachine", "Properties": map[string]any{
			"LoggingConfiguration": map[string]any{"Destinations": []any{map[string]any{"CloudWatchLogsLogGroup": map[string]any{"LogGroupArn": map[string]any{"Fn::GetAtt": []any{"LogGroup", "Arn"}}}}}},
		}},
	}))
	x.resources([]types.StackResourceSummary{summary("LogGroup", "AWS::Logs::LogGroup", "log_group")})
	wantGroups(t, x.find(t, s), "log_group")
}

func TestFindExcludedLogGroups(t *testing.T) {
	x := newFinder(t, nil)
	s := testStack(t, resourcesOf(map[string]any{
		"LogGroup":  map[string]any{"Type": "AWS::Logs::LogGroup", "Properties": map[string]any{"LogGroupName": "log_group"}},
		"LogGroup2": map[string]any{"Type": "AWS::Logs::LogGroup", "Properties": map[string]any{"LogGroupName": "log_group2"}},
		"Def": map[string]any{"Type": "AWS::CodeBuild::Project", "Properties": map[string]any{
			"PojectName": "project",
			"LogsConfig": map[string]any{"CloudWatchLogs": map[string]any{"GroupName": map[string]any{"Ref": "LogGroup"}}},
		}},
		"FlowLog":  map[string]any{"Type": "AWS::EC2::FlowLog", "Properties": map[string]any{"LogDestination": map[string]any{"Ref": "LogGroup"}}},
		"FlowLog2": map[string]any{"Type": "AWS::EC2::FlowLog", "Properties": map[string]any{"LogDestination": map[string]any{"Fn::GetAtt": []any{"LogGroup2", "Arn"}}}},
	}))
	x.resources([]types.StackResourceSummary{
		summary("LogGroup", "AWS::Logs::LogGroup", "log_group"),
		summary("LogGroup2", "AWS::Logs::LogGroup", "log_group2"),
		summary("FlowLog", "AWS::EC2::FlowLog", "flow_log"),
		summary("FlowLog2", "AWS::EC2::FlowLog", "flow_log2"),
		summary("Def", "AWS::CodeBuild:Project", "project"),
	})
	wantGroups(t, x.find(t, s))
}

func TestFindUnassociatedLogGroups(t *testing.T) {
	x := newFinder(t, nil)
	s := testStack(t, resourcesOf(map[string]any{"LogGroup": map[string]any{"Type": "AWS::Logs::LogGroup", "Properties": map[string]any{"LogGroupName": "log_group"}}}))
	x.resources([]types.StackResourceSummary{summary("LogGroup", "AWS::Logs::LogGroup", "log_group")})
	wantGroups(t, x.find(t, s), "log_group")
}

func TestFindLogGroupsWithoutPhysicalNames(t *testing.T) {
	x := newFinder(t, nil)
	s := testStack(t, resourcesOf(map[string]any{"LogGroup": map[string]any{"Type": "AWS::Logs::LogGroup"}}))
	x.resources([]types.StackResourceSummary{summary("LogGroup", "AWS::Logs::LogGroup", "log_group")})
	wantGroups(t, x.find(t, s), "log_group")
}

func TestFindEveryPage(t *testing.T) {
	x := newFinder(t, nil)
	s := testStack(t, resourcesOf(map[string]any{}))
	x.resources(
		[]types.StackResourceSummary{summary("A", "AWS::Logs::LogGroup", "a")},
		[]types.StackResourceSummary{summary("B", "AWS::Lambda::Function", "b")},
		[]types.StackResourceSummary{summary("C", "AWS::Logs::LogGroup", "c"), summary("Queue", "AWS::SQS::Queue", "q")},
	)
	wantGroups(t, x.find(t, s), "a", "/aws/lambda/b", "c")
	calls := x.f.CallsTo("ListStackResources")
	if len(calls) != 3 || calls[1].Params.Get("NextToken") != "page2" || calls[2].Params.Get("NextToken") != "page3" {
		t.Errorf("ListStackResources calls = %+v, want three, following the next token", calls)
	}
}

func TestFindLambdaLoggingConfigEdgeCases(t *testing.T) {
	for _, tt := range []struct {
		name     string
		logGroup any
		want     []string
	}{
		{"Ref to a name that isn't a string", map[string]any{"Ref": "Joined"}, nil},
		{"Ref to a resource without a name", map[string]any{"Ref": "Unnamed"}, nil},
		{"Ref to no resource", map[string]any{"Ref": "Missing"}, nil},
		{"Ref that isn't a string", map[string]any{"Ref": map[string]any{"Fn::Sub": "Joined"}}, nil},
		{"object without Ref", map[string]any{"Fn::ImportValue": "Shared"}, []string{"/aws/lambda/my-function"}},
		{"empty Ref", map[string]any{"Ref": ""}, []string{"/aws/lambda/my-function"}},
		{"empty string", "", []string{"/aws/lambda/my-function"}},
		{"array", []any{"/a/group"}, []string{"/aws/lambda/my-function"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			x := newFinder(t, nil)
			s := testStack(t, resourcesOf(map[string]any{
				"Joined":  map[string]any{"Type": "AWS::Logs::LogGroup", "Properties": map[string]any{"LogGroupName": map[string]any{"Fn::Join": []any{"", []any{"/a/", "b"}}}}},
				"Unnamed": map[string]any{"Type": "AWS::Logs::LogGroup"},
				"Func":    map[string]any{"Type": "AWS::Lambda::Function", "Properties": map[string]any{"LoggingConfig": map[string]any{"LogGroup": tt.logGroup}}},
			}))
			x.resources([]types.StackResourceSummary{summary("Func", "AWS::Lambda::Function", "my-function")})
			wantGroups(t, x.find(t, s), tt.want...)
		})
	}
}

func TestFindLambdaWithoutPhysicalID(t *testing.T) {
	x := newFinder(t, nil)
	s := testStack(t, resourcesOf(map[string]any{"Func": map[string]any{"Type": "AWS::Lambda::Function"}}))
	x.resources([]types.StackResourceSummary{summary("Func", "AWS::Lambda::Function", "")})
	wantGroups(t, x.find(t, s), "/aws/lambda/")
}

func TestFindIgnoredReferrerAnywhere(t *testing.T) {
	x := newFinder(t, nil)
	// A reference anywhere in the resource counts, not only in its properties.
	s := testStack(t, resourcesOf(map[string]any{
		"LogGroup": map[string]any{"Type": "AWS::Logs::LogGroup"},
		"Trail":    map[string]any{"Type": "AWS::CloudTrail::Trail", "DependsOn": []any{"LogGroup"}},
		"Other":    map[string]any{"Type": "AWS::Logs::LogGroup"},
		"Topic":    map[string]any{"Type": "AWS::SNS::Topic", "Properties": map[string]any{"Name": "Other"}},
	}))
	x.resources([]types.StackResourceSummary{summary("LogGroup", "AWS::Logs::LogGroup", "log_group"), summary("Other", "AWS::Logs::LogGroup", "other")})
	wantGroups(t, x.find(t, s), "other")
}

func TestFindNoSTSCall(t *testing.T) {
	x := newFinder(t, nil)
	s := testStack(t, resourcesOf(map[string]any{}))
	x.resources([]types.StackResourceSummary{summary("A", "AWS::Logs::LogGroup", "a")})
	// The access caches the lookup role, so the finder's own calls are what follow.
	if _, err := x.access.ForLookup(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	before := len(x.f.Calls())
	x.find(t, s)
	var ops []string
	for _, c := range x.f.Calls()[before:] {
		ops = append(ops, c.Op)
	}
	if !slices.Equal(ops, []string{"ListStackResources"}) {
		t.Errorf("the finder called %q, want ListStackResources alone", ops)
	}
}

func TestFindLookupRoleFallback(t *testing.T) {
	x := newFinder(t, versionsFunc(func() (int, error) { return 1, nil }))
	s := testStack(t, resourcesOf(map[string]any{}))
	s.LookupRole.BootstrapStackVersionSSMParameter = "/cdk-bootstrap/hnb659fds/version"
	s.LookupRole.RequiresBootstrapStackVersion = 8
	x.resources([]types.StackResourceSummary{summary("A", "AWS::Logs::LogGroup", "a")})
	wantGroups(t, x.find(t, s), "a")

	want := "Failed to access SDK environment: Bootstrap stack version '8' is required, found version '1'. To get rid of this error, please upgrade to bootstrap version >= 8"
	if got := lines(x.rec, ""); !slices.Contains(got, want) {
		t.Errorf("messages without a code = %q, want %q", got, want)
	}
	// The resources are listed with the base credentials, not the role's.
	calls := x.f.CallsTo("ListStackResources")
	if len(calls) != 1 || !slices.ContainsFunc(calls[0].Header.Values("Authorization"), func(v string) bool { return strings.Contains(v, "Credential=AKIDEXAMPLE/") }) {
		t.Errorf("ListStackResources calls = %+v, want one with the base credentials", calls)
	}
}

func TestFindCancelled(t *testing.T) {
	x := newFinder(t, nil)
	s := testStack(t, resourcesOf(map[string]any{}))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := FindLogGroups(ctx, x.io, x.access, s); err == nil {
		t.Fatal("FindLogGroups succeeded, want the lookup's failure")
	}
	if got := x.f.CallsTo("ListStackResources"); len(got) != 0 {
		t.Errorf("ListStackResources calls = %+v, want none once the context is done", got)
	}
	if got := lines(x.rec, ""); slices.ContainsFunc(got, func(l string) bool { return strings.Contains(l, "Failed to access SDK environment") }) {
		t.Errorf("messages without a code = %q, want no fallback", got)
	}
}

func TestAddStack(t *testing.T) {
	x := newFinder(t, nil)
	s := testStack(t, resourcesOf(map[string]any{}))
	x.resources([]types.StackResourceSummary{summary("A", "AWS::Logs::LogGroup", "a"), summary("F", "AWS::Lambda::Function", "f")})
	m := New(x.io, time.UnixMilli(t100))
	if err := m.AddStack(t.Context(), x.access, s); err != nil {
		t.Fatal(err)
	}
	if got, want := lines(x.rec, iohost.ToolkitI5031.ID), []string{"The following log groups are added: a,/aws/lambda/f"}; !slices.Equal(got, want) {
		t.Errorf("I5031 = %q, want %q", got, want)
	}
	m.mu.Lock()
	ev := m.controlEvent()
	m.mu.Unlock()
	if !slices.Equal(ev.LogGroupNames, []string{"a", "/aws/lambda/f"}) {
		t.Errorf("monitored log groups = %q, want a and /aws/lambda/f", ev.LogGroupNames)
	}
}

func TestAddStackFailure(t *testing.T) {
	x := newFinder(t, nil)
	s := testStack(t, resourcesOf(map[string]any{}))
	x.f.OnError("ListStackResources", http.StatusForbidden, `<ErrorResponse><Error><Type>Sender</Type><Code>AccessDenied</Code><Message>not allowed</Message></Error></ErrorResponse>`)
	m := New(x.io, time.UnixMilli(t100))
	if err := m.AddStack(t.Context(), x.access, s); err != nil {
		t.Fatalf("AddStack = %v, want the failure sent, not returned", err)
	}
	if got, want := lines(x.rec, iohost.ToolkitE5035.ID), []string{"Error occurred while finding the log groups of withouterrors: AccessDenied: not allowed"}; !slices.Equal(got, want) {
		t.Errorf("E5035 = %q, want %q", got, want)
	}
	if got := lines(x.rec, iohost.ToolkitI5031.ID); len(got) != 0 {
		t.Errorf("I5031 = %q, want none", got)
	}
	if len(m.envs) != 0 {
		t.Errorf("monitored %+v, want nothing added", m.envs)
	}
}

func TestAddStackCancelled(t *testing.T) {
	x := newFinder(t, nil)
	s := testStack(t, resourcesOf(map[string]any{}))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	m := New(x.io, time.UnixMilli(t100))
	if err := m.AddStack(ctx, x.access, s); err != context.Canceled {
		t.Errorf("AddStack = %v, want the context's error", err)
	}
	if got := lines(x.rec, iohost.ToolkitE5035.ID); len(got) != 0 {
		t.Errorf("E5035 = %q, want none once the context is done", got)
	}
}
