// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfnstack

import (
	"encoding/xml"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
)

func client(f *awsfake.Server) *cloudformation.Client {
	return cloudformation.NewFromConfig(f.ConfigFor("us-east-1"))
}

// The responses of the CloudFormation query API, as XML.

func describeStacks(members string) string {
	return `<DescribeStacksResponse><DescribeStacksResult><Stacks>` + members + `</Stacks></DescribeStacksResult></DescribeStacksResponse>`
}

func stackMember(name, extra string) string {
	return `<member><StackName>` + name + `</StackName><StackId>arn:aws:cloudformation:us-east-1:123456789012:stack/` + name + `/guid</StackId><StackStatus>CREATE_COMPLETE</StackStatus><CreationTime>2024-01-01T00:00:00Z</CreationTime>` + extra + `</member>`
}

func getTemplate(body string) string {
	var b strings.Builder
	xml.EscapeText(&b, []byte(body))
	return `<GetTemplateResponse><GetTemplateResult><TemplateBody>` + b.String() + `</TemplateBody></GetTemplateResult></GetTemplateResponse>`
}

func listStackResources(next string, resources ...[2]string) string {
	var b strings.Builder
	for _, r := range resources {
		b.WriteString(`<member><LogicalResourceId>` + r[0] + `</LogicalResourceId><PhysicalResourceId>` + r[1] + `</PhysicalResourceId><ResourceType>AWS::CloudFormation::Stack</ResourceType><LastUpdatedTimestamp>2024-01-01T00:00:00Z</LastUpdatedTimestamp><ResourceStatus>CREATE_COMPLETE</ResourceStatus></member>`)
	}
	if next != "" {
		next = `<NextToken>` + next + `</NextToken>`
	}
	return `<ListStackResourcesResponse><ListStackResourcesResult><StackResourceSummaries>` + b.String() + `</StackResourceSummaries>` + next + `</ListStackResourcesResult></ListStackResourcesResponse>`
}

func apiError(code, msg string) string {
	return `<ErrorResponse><Error><Type>Sender</Type><Code>` + code + `</Code><Message>` + msg + `</Message></Error><RequestId>1</RequestId></ErrorResponse>`
}

func doesNotExist(name string) string {
	return apiError("ValidationError", "Stack with id "+name+" does not exist")
}

func nestedARN(name string) string {
	return "arn:aws:cloudformation:us-east-1:123456789012:stack/" + name + "/0f1e2d3c"
}

func formatted(t *testing.T, o *cfntemplate.Object) string {
	t.Helper()
	b, err := cfntemplate.FormatJSON(o, "")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestLookup(t *testing.T) {
	f := awsfake.New(t)
	f.On("DescribeStacks", describeStacks(stackMember("S", `<Outputs><member><OutputKey>Url</OutputKey><OutputValue>https://x</OutputValue></member></Outputs>`+
		`<Parameters><member><ParameterKey>B</ParameterKey><ParameterValue>/ssm/name</ParameterValue><ResolvedValue>resolved</ResolvedValue></member><member><ParameterKey>A</ParameterKey><ParameterValue>a</ParameterValue></member></Parameters>`+
		`<Tags><member><Key>team</Key><Value>x</Value></member></Tags><NotificationARNs><member>arn:aws:sns:us-east-1:123456789012:t</member></NotificationARNs><EnableTerminationProtection>true</EnableTerminationProtection><DeploymentConfig><Mode>EXPRESS</Mode><DisableRollback>true</DisableRollback></DeploymentConfig>`)))
	f.On("GetTemplate", getTemplate("Resources:\n  Topic:\n    Type: AWS::SNS::Topic\n    Properties:\n      TopicName: !Sub '${AWS::StackName}-t'\n"))
	s, err := Lookup(t.Context(), client(f), "S", false)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Exists() || s.Name() != "S" {
		t.Fatalf("Lookup = %+v", s)
	}
	awsfake.WantParams(t, f.CallsTo("DescribeStacks")[0], map[string]string{"StackName": "S"})
	if id, err := s.StackID(); err != nil || id != "arn:aws:cloudformation:us-east-1:123456789012:stack/S/guid" {
		t.Errorf("StackID = %q, %v", id, err)
	}
	if got := s.Outputs(); len(got) != 1 || got["Url"] != "https://x" {
		t.Errorf("Outputs = %v", got)
	}
	if got := s.Parameters(); len(got) != 2 || got["B"] != "resolved" || got["A"] != "a" {
		t.Errorf("Parameters = %v", got)
	}
	if got := s.ParameterNames(); !slices.Equal(got, []string{"B", "A"}) {
		t.Errorf("ParameterNames = %v", got)
	}
	if got := s.Tags(); len(got) != 1 || aws.ToString(got[0].Key) != "team" {
		t.Errorf("Tags = %v", got)
	}
	if got := s.NotificationARNs(); !slices.Equal(got, []string{"arn:aws:sns:us-east-1:123456789012:t"}) {
		t.Errorf("NotificationARNs = %v", got)
	}
	if got := s.TerminationProtection(); got == nil || !*got {
		t.Errorf("TerminationProtection = %v", got)
	}
	if got := s.DeploymentMode(); got != types.DeploymentConfigModeExpress {
		t.Errorf("DeploymentMode = %q, want EXPRESS", got)
	}
	for range 2 {
		tmpl, err := s.Template(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if got, want := formatted(t, tmpl), `{"Resources":{"Topic":{"Type":"AWS::SNS::Topic","Properties":{"TopicName":{"Fn::Sub":"${AWS::StackName}-t"}}}}}`; got != want {
			t.Errorf("Template = %s, want %s", got, want)
		}
	}
	calls := f.CallsTo("GetTemplate")
	if len(calls) != 1 {
		t.Fatalf("GetTemplate called %d times, want once", len(calls))
	}
	awsfake.WantParams(t, calls[0], map[string]string{"StackName": "S", "TemplateStage": "Original"})
}

func TestLookupProcessedTemplate(t *testing.T) {
	f := awsfake.New(t)
	f.On("DescribeStacks", describeStacks(stackMember("S", "")))
	f.On("GetTemplate", getTemplate(""))
	s, err := Lookup(t.Context(), client(f), "S", true)
	if err != nil {
		t.Fatal(err)
	}
	tmpl, err := s.Template(t.Context())
	if err != nil || tmpl.Len() != 0 {
		t.Errorf("Template of an empty body = %v, %v; want an empty template", tmpl, err)
	}
	awsfake.WantParams(t, f.CallsTo("GetTemplate")[0], map[string]string{"TemplateStage": "Processed"})
	if got := s.TerminationProtection(); got != nil {
		t.Errorf("TerminationProtection = %v; want nil when CloudFormation doesn't say", *got)
	}
	if got := s.DeploymentMode(); got != "" {
		t.Errorf("DeploymentMode = %q; want none when CloudFormation doesn't say", got)
	}
}

func TestTemplateOfReviewInProgressStack(t *testing.T) {
	f := awsfake.New(t)
	f.On("DescribeStacks", describeStacks(strings.Replace(stackMember("S", ""), "CREATE_COMPLETE", "REVIEW_IN_PROGRESS", 1)))
	f.On("GetTemplate", getTemplate(`{"Resources": {"R": {"Type": "Test::Resource::Type"}}}`))
	s, err := Lookup(t.Context(), client(f), "S", false)
	if err != nil {
		t.Fatal(err)
	}
	tmpl, err := s.Template(t.Context())
	if err != nil || tmpl.Len() != 0 {
		t.Errorf("Template = %v, %v; want an empty template", tmpl, err)
	}
	if n := len(f.CallsTo("GetTemplate")); n != 0 {
		t.Errorf("%d GetTemplate calls, want none for a stack that has never been deployed", n)
	}
}

func TestLookupMissingStack(t *testing.T) {
	f := awsfake.New(t)
	f.OnError("DescribeStacks", http.StatusBadRequest, doesNotExist("S"))
	s, err := Lookup(t.Context(), client(f), "S", false)
	if err != nil {
		t.Fatal(err)
	}
	if s.Exists() {
		t.Error("a missing stack exists")
	}
	tmpl, err := s.Template(t.Context())
	if err != nil || tmpl.Len() != 0 {
		t.Errorf("Template = %v, %v; want an empty template", tmpl, err)
	}
	if len(s.Outputs()) != 0 || len(s.Parameters()) != 0 || s.ParameterNames() != nil || s.Tags() != nil || s.NotificationARNs() != nil || s.TerminationProtection() != nil || s.DeploymentMode() != "" {
		t.Error("a missing stack has outputs, parameters, tags, notification ARNs, termination protection or a deployment mode")
	}
	_, err = s.StackID()
	if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Code != "StackNotFound" || e.Msg != "No stack named 'S'" {
		t.Errorf("StackID error = %v; want StackNotFound", err)
	}
}

func TestLookupErrors(t *testing.T) {
	for name, body := range map[string]string{
		"another stack's":  doesNotExist("Other"),
		"access denied":    apiError("AccessDenied", "not allowed"),
		"other validation": apiError("ValidationError", "1 validation error detected"),
	} {
		t.Run(name, func(t *testing.T) {
			f := awsfake.New(t)
			f.OnError("DescribeStacks", http.StatusBadRequest, body)
			if s, err := Lookup(t.Context(), client(f), "S", false); err == nil {
				t.Errorf("Lookup = %+v; want an error", s)
			}
		})
	}
	f := awsfake.New(t)
	f.On("DescribeStacks", describeStacks(stackMember("S", "")))
	f.On("GetTemplate", getTemplate("a: [\n"))
	s, err := Lookup(t.Context(), client(f), "S", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Template(t.Context()); err == nil || !strings.Contains(err.Error(), "stack S") {
		t.Errorf("Template of a malformed body: %v; want an error naming the stack", err)
	}
}

// The fixture app's nested-stack assembly: a parent with one nested stack.
func TestLoadWithNestedStacksFixture(t *testing.T) {
	a, err := cloudassembly.Load(fixtures.CloudAssembly(t, "nested-stack"), cloudassembly.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	stack, err := a.StackByID("Parent")
	if err != nil {
		t.Fatal(err)
	}
	const id = "NestedNestedStackNestedNestedStackResourceDEFDAA4D"
	f := awsfake.New(t)
	f.On("DescribeStacks", describeStacks(stackMember("Parent", "")), describeStacks(stackMember("Parent-Nested-1A2B3C", "")))
	f.On("GetTemplate", getTemplate(`{"Resources": {"Old": {"Type": "AWS::SNS::Topic"}}}`), getTemplate("Resources:\n  Queue4A7E3555:\n    Type: AWS::SQS::Queue\n"))
	f.On("ListStackResources", listStackResources("", [2]string{id, nestedARN("Parent-Nested-1A2B3C")}))

	deployed, nested, err := LoadWithNestedStacks(t.Context(), client(f), stack, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := formatted(t, deployed); got != `{"Resources":{"Old":{"Type":"AWS::SNS::Topic"}}}` {
		t.Errorf("deployed root template = %s", got)
	}
	n, ok := nested[id]
	if len(nested) != 1 || !ok {
		t.Fatalf("nested = %v", nested)
	}
	if n.PhysicalName != "Parent-Nested-1A2B3C" || formatted(t, n.Deployed) != `{"Resources":{"Queue4A7E3555":{"Type":"AWS::SQS::Queue"}}}` || len(n.Nested) != 0 {
		t.Errorf("nested stack = %+v", n)
	}
	want, err := cfntemplate.ReadTemplateFile(filepath.Join(stack.Assembly.Dir, "ParentNested1E9B6DEA.nested.template.json"))
	if err != nil {
		t.Fatal(err)
	}
	if formatted(t, n.Generated) != formatted(t, want) {
		t.Error("the generated nested template isn't the assembly's")
	}
	awsfake.WantParams(t, f.CallsTo("ListStackResources")[0], map[string]string{"StackName": "Parent"})
	awsfake.WantParams(t, f.CallsTo("DescribeStacks")[1], map[string]string{"StackName": "Parent-Nested-1A2B3C"})
}

// writeNestedAssembly writes an assembly whose stack Root has, among its resources, three nested stacks: Child, with two of its own, GrandChildStackA and GrandChildStackB; Undeployed; and Plain, which isn't CDK-managed.
func writeNestedAssembly(t *testing.T) *cloudassembly.Stack {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("manifest.json", []byte(`{"version": "54.0.0", "artifacts": {"Root": {"type": "aws:cloudformation:stack", "environment": "aws://123456789012/us-east-1", "properties": {"templateFile": "Root.template.json"}}}}`))
	write("Root.template.json", []byte(`{"Resources": {
 "Plain": {"Type": "AWS::CloudFormation::Stack", "Properties": {"TemplateURL": "https://x"}},
 "Child": {"Type": "AWS::CloudFormation::Stack", "Metadata": {"aws:asset:path": "one-resource-two-stacks-stack.nested.template.json"}},
 "Undeployed": {"Type": "AWS::CloudFormation::Stack", "Metadata": {"aws:asset:path": "one-output-stack.nested.template.json"}}
}}`))
	for _, name := range []string{"one-resource-two-stacks-stack.nested.template.json", "one-resource-stack.nested.template.json", "one-output-stack.nested.template.json"} {
		write(name, fixtures.ReadFile(t, "nested-stack-templates/"+name))
	}
	a, err := cloudassembly.Load(dir, cloudassembly.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return a.Stacks()[0]
}

func TestLoadWithNestedStacks(t *testing.T) {
	stack := writeNestedAssembly(t)
	f := awsfake.New(t)
	// Root and Child exist; GrandChildStackA is listed among Child's resources but no longer exists; GrandChildStackB and Undeployed aren't deployed.
	f.On("DescribeStacks", describeStacks(stackMember("Root", "")), describeStacks(stackMember("Root-Child-ABC", "")))
	f.Then("DescribeStacks", http.StatusBadRequest, doesNotExist("Root-Child-ABC-GrandChildStackA-DEF"))
	f.On("GetTemplate", getTemplate("Resources: {}\n"), getTemplate(`{"Resources": {"GrandChildStackA": {"Type": "AWS::CloudFormation::Stack"}}}`))
	f.On("ListStackResources",
		listStackResources("page2", [2]string{"Plain", nestedARN("Root-Plain-XYZ")}),
		listStackResources("", [2]string{"Child", nestedARN("Root-Child-ABC")}),
		listStackResources("", [2]string{"GrandChildStackA", nestedARN("Root-Child-ABC-GrandChildStackA-DEF")}),
	)

	deployed, nested, err := LoadWithNestedStacks(t.Context(), client(f), stack, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := formatted(t, deployed); got != `{"Resources":{}}` {
		t.Errorf("deployed root template = %s", got)
	}
	if len(nested) != 2 {
		t.Fatalf("nested = %v; want Child and Undeployed", nested)
	}
	child := nested["Child"]
	if child.PhysicalName != "Root-Child-ABC" || formatted(t, child.Deployed) != `{"Resources":{"GrandChildStackA":{"Type":"AWS::CloudFormation::Stack"}}}` || len(child.Nested) != 2 {
		t.Errorf("Child = %+v", child)
	}
	if a := child.Nested["GrandChildStackA"]; a.PhysicalName != "Root-Child-ABC-GrandChildStackA-DEF" || a.Deployed.Len() != 0 || a.Generated.Len() == 0 {
		t.Errorf("GrandChildStackA = %+v", a)
	}
	if b := child.Nested["GrandChildStackB"]; b.PhysicalName != "" || b.Deployed.Len() != 0 || b.Generated.Len() == 0 {
		t.Errorf("GrandChildStackB = %+v", b)
	}
	if u := nested["Undeployed"]; u.PhysicalName != "" || u.Deployed.Len() != 0 || u.Generated.Len() == 0 {
		t.Errorf("Undeployed = %+v", u)
	}

	// Each parent's resources are listed once, across all their pages; only the root's template is the processed one.
	lists := f.CallsTo("ListStackResources")
	if len(lists) != 3 {
		t.Fatalf("ListStackResources called %d times, want 3", len(lists))
	}
	awsfake.WantParams(t, lists[1], map[string]string{"StackName": "Root", "NextToken": "page2"})
	awsfake.WantParams(t, lists[2], map[string]string{"StackName": "Root-Child-ABC"})
	templates := f.CallsTo("GetTemplate")
	awsfake.WantParams(t, templates[0], map[string]string{"StackName": "Root", "TemplateStage": "Processed"})
	awsfake.WantParams(t, templates[1], map[string]string{"StackName": "Root-Child-ABC", "TemplateStage": "Original"})
}

func TestLoadWithNestedStacksMissingParent(t *testing.T) {
	stack := writeNestedAssembly(t)
	f := awsfake.New(t)
	f.OnError("DescribeStacks", http.StatusBadRequest, doesNotExist("Root"))
	f.OnError("ListStackResources", http.StatusBadRequest, doesNotExist("Root"))
	deployed, nested, err := LoadWithNestedStacks(t.Context(), client(f), stack, false)
	if err != nil {
		t.Fatal(err)
	}
	if deployed.Len() != 0 || len(nested) != 2 {
		t.Fatalf("deployed = %v, nested = %v", deployed, nested)
	}
	for id, n := range nested {
		if n.PhysicalName != "" || n.Deployed.Len() != 0 || n.Generated.Len() == 0 {
			t.Errorf("%s = %+v", id, n)
		}
	}
	if got := len(f.CallsTo("ListStackResources")); got != 1 {
		t.Errorf("ListStackResources called %d times, want once", got)
	}
	if got := len(f.CallsTo("GetTemplate")); got != 0 {
		t.Errorf("GetTemplate called %d times, want none", got)
	}
}

func TestLoadWithNestedStacksListError(t *testing.T) {
	stack := writeNestedAssembly(t)
	f := awsfake.New(t)
	f.On("DescribeStacks", describeStacks(stackMember("Root", "")))
	f.On("GetTemplate", getTemplate("{}"))
	f.OnError("ListStackResources", http.StatusBadRequest, apiError("AccessDenied", "not allowed"))
	if _, _, err := LoadWithNestedStacks(t.Context(), client(f), stack, false); err == nil {
		t.Error("LoadWithNestedStacks succeeded; want ListStackResources's error")
	}
}

func TestNameFromARN(t *testing.T) {
	for arn, want := range map[string]string{
		"arn:aws:cloudformation:us-east-1:123456789012:stack/Root-Child-ABC/0f1e2d3c": "Root-Child-ABC",
		"arn:aws:cloudformation:us-east-1:123456789012:stack/a/b/c":                   "a/b",
		"":           "",
		"no-slashes": "no-slashe", // as JavaScript's slice(0, -1) gives
		"a/":         "",
	} {
		if got := nameFromARN(arn); got != want {
			t.Errorf("nameFromARN(%q) = %q, want %q", arn, got, want)
		}
	}
}
