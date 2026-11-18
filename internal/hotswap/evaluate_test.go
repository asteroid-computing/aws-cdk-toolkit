// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package hotswap

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// The tests of upstream's evaluate-cloudformation-template.test.ts, lazy-list-stack-resources.test.ts and lazy-lookup-export.test.ts, on awsfake with real SDK clients.

// evalEnv is a fake with real CloudFormation and Cloud Control clients, for an evaluator.
type evalEnv struct {
	f   *awsfake.Server
	cfn *cloudformation.Client
	cc  *cloudcontrol.Client
}

func runEval(t *testing.T, name string, test func(t *testing.T, e *evalEnv)) {
	t.Run(name, func(t *testing.T) {
		f := awsfake.New(t)
		cfg := f.ConfigFor("ap-south-east-2")
		e := &evalEnv{f: f, cfn: cloudformation.NewFromConfig(cfg), cc: cloudcontrol.NewFromConfig(cfg)}
		synctest.Test(t, func(t *testing.T) { test(t, e) })
	})
}

// evaluatorOf returns upstream's createEvaluateCloudFormationTemplate of template.
func (e *evalEnv) evaluatorOf(t *testing.T, template string, nested map[string]cfnstack.NestedStack) *evaluator {
	t.Helper()
	return newEvaluator(evaluatorOptions{stackName: "test-stack", template: tplOf(t, template), account: "0123456789", region: "ap-south-east-2", partition: "aws", cfn: e.cfn, cc: e.cc, nested: nested})
}

// resources answers ListStackResources with the summaries.
func (e *evalEnv) resources(summaries ...types.StackResourceSummary) {
	e.f.On("ListStackResources", awsfake.QueryResponse("ListStackResources", &cloudformation.ListStackResourcesOutput{StackResourceSummaries: summaries}))
}

// getResource answers Cloud Control's GetResource with the properties.
func (e *evalEnv) getResource(properties string) {
	e.f.On("GetResource", `{"ResourceDescription": {"Properties": `+jsonString(properties)+`}}`)
}

func jsonString(s string) string {
	b, _ := cfntemplate.FormatJSON(s, "")
	return string(b)
}

func tplOf(t *testing.T, s string) *cfntemplate.Object {
	t.Helper()
	v, err := cfntemplate.ParseJSON([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return v.(*cfntemplate.Object)
}

// expr parses an expression written as JSON.
func expr(t *testing.T, s string) any {
	t.Helper()
	v, err := cfntemplate.ParseJSON([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// wantValue checks that ev evaluates the expression to want, written as JSON.
func wantValue(t *testing.T, ev *evaluator, expression, want string) {
	t.Helper()
	got, err := ev.evaluate(t.Context(), expr(t, expression))
	if err != nil {
		t.Fatalf("evaluate(%s) error = %v", expression, err)
	}
	if g := jsonOf(got); g != want {
		t.Errorf("evaluate(%s) = %s, want %s", expression, g, want)
	}
}

// wantEvaluationError checks that evaluating the expression fails with an [*EvaluationError] whose message contains each of contains.
func wantEvaluationError(t *testing.T, ev *evaluator, expression string, contains ...string) {
	t.Helper()
	_, err := ev.evaluate(t.Context(), expr(t, expression))
	e, ok := errors.AsType[*EvaluationError](err)
	if !ok {
		t.Fatalf("evaluate(%s) error = %v, want an evaluation error", expression, err)
	}
	for _, c := range contains {
		if !strings.Contains(e.Msg, c) {
			t.Errorf("evaluate(%s) error = %q, want it to contain %q", expression, e.Msg, c)
		}
	}
}

func TestEvaluateUpstream(t *testing.T) {
	// Simple literal expressions.
	runEval(t, "resolves Fn::Join correctly", func(t *testing.T, e *evalEnv) {
		wantValue(t, e.evaluatorOf(t, `{}`, nil), `{"Fn::Join": [":", ["a", "b", "c"]]}`, `"a:b:c"`)
	})
	runEval(t, "resolves Fn::Split correctly", func(t *testing.T, e *evalEnv) {
		wantValue(t, e.evaluatorOf(t, `{}`, nil), `{"Fn::Split": ["|", "a|b|c"]}`, `["a","b","c"]`)
	})
	runEval(t, "resolves Fn::Select correctly", func(t *testing.T, e *evalEnv) {
		wantValue(t, e.evaluatorOf(t, `{}`, nil), `{"Fn::Select": ["1", ["apples", "grapes", "oranges", "mangoes"]]}`, `"grapes"`)
	})
	runEval(t, "resolves Fn::Sub correctly", func(t *testing.T, e *evalEnv) {
		wantValue(t, e.evaluatorOf(t, `{}`, nil), `{"Fn::Sub": ["Testing Fn::Sub Foo=${Foo} Bar=${Bar}", {"Foo": "testing", "Bar": 1}]}`, `"Testing Fn::Sub Foo=testing Bar=1"`)
	})

	// Fn::GetAtt with Cloud Control API fallback.
	runEval(t, "falls back to CCAPI for unsupported resource type", func(t *testing.T, e *evalEnv) {
		ev := e.evaluatorOf(t, `{"Resources": {"MyCustom": {"Type": "AWS::Custom::Thing", "Properties": {"Foo": {"Fn::GetAtt": ["MyCustom", "Bar"]}}}}}`, nil)
		e.resources(summary("MyCustom", "AWS::Custom::Thing", "phys-id"))
		e.getResource(`{"Bar": "resolved-bar-value"}`)
		wantValue(t, ev, `{"Fn::GetAtt": ["MyCustom", "Bar"]}`, `"resolved-bar-value"`)
	})
	runEval(t, "falls back to CCAPI for unsupported attribute on known resource type", func(t *testing.T, e *evalEnv) {
		ev := e.evaluatorOf(t, `{"Resources": {"MyBucket": {"Type": "AWS::S3::Bucket", "Properties": {"Tag": {"Fn::GetAtt": ["MyBucket", "WebsiteURL"]}}}}}`, nil)
		e.resources(summary("MyBucket", "AWS::S3::Bucket", "my-bucket"))
		e.getResource(`{"WebsiteURL": "http://my-bucket.s3-website.ap-south-east-2.amazonaws.com"}`)
		wantValue(t, ev, `{"Fn::GetAtt": ["MyBucket", "WebsiteURL"]}`, `"http://my-bucket.s3-website.ap-south-east-2.amazonaws.com"`)
	})
	runEval(t, "throws CfnEvaluationException when CCAPI returns no matching attribute", func(t *testing.T, e *evalEnv) {
		ev := e.evaluatorOf(t, `{"Resources": {"MyCustom": {"Type": "AWS::Custom::Thing", "Properties": {}}}}`, nil)
		e.resources(summary("MyCustom", "AWS::Custom::Thing", "phys-id"))
		e.getResource(`{"SomethingElse": "value"}`)
		wantEvaluationError(t, ev, `{"Fn::GetAtt": ["MyCustom", "Missing"]}`, "We don't support the 'Missing' attribute of the 'AWS::Custom::Thing' resource")
	})
	runEval(t, "throws CfnEvaluationException when CCAPI call fails", func(t *testing.T, e *evalEnv) {
		ev := e.evaluatorOf(t, `{"Resources": {"MyCustom": {"Type": "AWS::Custom::Thing", "Properties": {}}}}`, nil)
		e.resources(summary("MyCustom", "AWS::Custom::Thing", "phys-id"))
		e.f.OnError("GetResource", 400, `{"__type": "ResourceNotFoundException", "Message": "Resource not found"}`)
		wantEvaluationError(t, ev, `{"Fn::GetAtt": ["MyCustom", "Bar"]}`, "Could not find 'Bar' attribute of the 'AWS::Custom::Thing' resource becausean error occured while attempting to retrieve the information: 'ResourceNotFoundException:Resource not found'")
	})
	runEval(t, "resolves Fn::GetAtt via CCAPI for attribute on unsupported resource", func(t *testing.T, e *evalEnv) {
		ev := e.evaluatorOf(t, `{"Resources": {"MyCustom": {"Type": "AWS::Custom::Thing", "Properties": {"Output": {"Fn::GetAtt": ["MyCustom", "Output"]}}}}}`, nil)
		e.resources(summary("MyCustom", "AWS::Custom::Thing", "phys-id"))
		e.getResource(`{"Output": "the-output"}`)
		wantValue(t, ev, `{"Fn::GetAtt": ["MyCustom", "Output"]}`, `"the-output"`)
	})
	runEval(t, "still uses hardcoded format when resource type is supported", func(t *testing.T, e *evalEnv) {
		ev := e.evaluatorOf(t, `{"Resources": {"MyFunc": {"Type": "AWS::Lambda::Function", "Properties": {}}}}`, nil)
		e.resources(summary("MyFunc", "AWS::Lambda::Function", "my-func"))
		wantValue(t, ev, `{"Fn::GetAtt": ["MyFunc", "Arn"]}`, `"arn:aws:lambda:ap-south-east-2:0123456789:function:my-func"`)
		if n := len(e.f.CallsTo("GetResource")); n != 0 {
			t.Errorf("GetResource called %d times, want none", n)
		}
	})

	// Intrinsic type guards.
	runEval(t, "Fn::Join throws CfnEvaluationException when args evaluate to non-array", func(t *testing.T, e *evalEnv) {
		wantEvaluationError(t, e.evaluatorOf(t, `{}`, nil), `{"Fn::Join": ["||", {"Type": "List<String>"}]}`, "Fn::Join", `{"Type":"List<String>"}`)
	})
	runEval(t, "Fn::Split throws CfnEvaluationException when args evaluate to non-string", func(t *testing.T, e *evalEnv) {
		wantEvaluationError(t, e.evaluatorOf(t, `{}`, nil), `{"Fn::Split": ["|", ["a", "b"]]}`, "Fn::Split", `["a","b"]`)
	})
	runEval(t, "Fn::Select throws CfnEvaluationException when args evaluate to non-array", func(t *testing.T, e *evalEnv) {
		wantEvaluationError(t, e.evaluatorOf(t, `{}`, nil), `{"Fn::Select": [0, "not-an-array"]}`, "Fn::Select", `"not-an-array"`)
	})

	// Nested stack parameter resolution.
	runEval(t, "resolves nested stack output that joins a List<> parameter using parent parameter values", func(t *testing.T, e *evalEnv) {
		nestedTemplate := tplOf(t, `{"Parameters": {"ListParam": {"Type": "AWS::SSM::Parameter::Value<List<String>>"}}, "Outputs": {"JoinedOutput": {"Value": {"Fn::Join": ["||", {"Ref": "ListParam"}]}}}}`)
		ev := newEvaluator(evaluatorOptions{stackName: "parent-stack", template: tplOf(t, `{"Resources": {"NestedStack": {"Type": "AWS::CloudFormation::Stack", "Properties": {"Parameters": {"ListParam": ["val1", "val2", "val3"]}}}}}`), account: "0123456789", region: "ap-south-east-2", partition: "aws", cfn: e.cfn, cc: e.cc,
			nested: map[string]cfnstack.NestedStack{"NestedStack": {PhysicalName: "parent-stack-NestedStack-123", Deployed: nestedTemplate, Generated: nestedTemplate}}})
		e.resources(summary("NestedStack", "AWS::CloudFormation::Stack", "parent-stack-NestedStack-123"))
		wantValue(t, ev, `{"Fn::GetAtt": ["NestedStack", "Outputs.JoinedOutput"]}`, `"val1||val2||val3"`)
	})
	runEval(t, "lists the resources of a nested stack once across several references to it", func(t *testing.T, e *evalEnv) {
		ev := e.nestedBucketEvaluator(t)
		for range 3 {
			wantValue(t, ev, `{"Fn::GetAtt": ["NestedStack", "Outputs.BucketName"]}`, `"my-bucket"`)
		}
		e.wantListings(t, map[string]int{"parent-stack": 1, "parent-stack-NestedStack-123": 1})
	})

	// Resolving Fn::ImportValue.
	importValue := func(e *evalEnv) {
		e.f.On("ListExports",
			awsfake.QueryResponse("ListExports", &cloudformation.ListExportsOutput{Exports: exports(1, 2, 3), NextToken: aws.String("next-token-1")}),
			awsfake.QueryResponse("ListExports", &cloudformation.ListExportsOutput{Exports: exports(4, 5, 6)}),
		)
	}
	runEval(t, "resolves Fn::ImportValue using lookup", func(t *testing.T, e *evalEnv) {
		importValue(e)
		wantValue(t, e.evaluatorOf(t, `{}`, nil), `{"Fn::ImportValue": "test-name-5"}`, `"test-value-5"`)
	})
	runEval(t, "throws error when Fn::ImportValue cannot be resolved", func(t *testing.T, e *evalEnv) {
		importValue(e)
		wantEvaluationError(t, e.evaluatorOf(t, `{}`, nil), `{"Fn::ImportValue": "blah"}`, "Export 'blah' could not be found for evaluation")
	})
}

// nestedBucketEvaluator returns the evaluator of upstream's test "lists the resources of a nested stack once across several references to it": a parent-stack whose nested stack outputs the physical name of its bucket.
func (e *evalEnv) nestedBucketEvaluator(t *testing.T) *evaluator {
	t.Helper()
	nestedTemplate := tplOf(t, `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket"}}, "Outputs": {"BucketName": {"Value": {"Ref": "Bucket"}}}}`)
	byStack := map[string][]types.StackResourceSummary{
		"parent-stack":                 {summary("NestedStack", "AWS::CloudFormation::Stack", "parent-stack-NestedStack-123")},
		"parent-stack-NestedStack-123": {summary("Bucket", "AWS::S3::Bucket", "my-bucket")},
	}
	e.f.Handle("ListStackResources", func(c awsfake.Call) awsfake.Response {
		return awsfake.Response{Status: 200, Body: awsfake.QueryResponse("ListStackResources", &cloudformation.ListStackResourcesOutput{StackResourceSummaries: byStack[c.Params.Get("StackName")]})}
	})
	return newEvaluator(evaluatorOptions{stackName: "parent-stack", template: tplOf(t, `{"Resources": {"NestedStack": {"Type": "AWS::CloudFormation::Stack", "Properties": {}}}}`), account: "0123456789", region: "ap-south-east-2", partition: "aws", cfn: e.cfn, cc: e.cc,
		nested: map[string]cfnstack.NestedStack{"NestedStack": {PhysicalName: "parent-stack-NestedStack-123", Deployed: nestedTemplate, Generated: nestedTemplate}}})
}

// wantListings checks that ListStackResources was called want[name] times for each stack name, and for no other.
func (e *evalEnv) wantListings(t *testing.T, want map[string]int) {
	t.Helper()
	got := map[string]int{}
	for _, c := range e.f.CallsTo("ListStackResources") {
		got[c.Params.Get("StackName")]++
	}
	if !maps.Equal(got, want) {
		t.Errorf("ListStackResources calls by stack = %v, want %v", got, want)
	}
}

// exports returns upstream's createMockExport of each number.
func exports(nums ...int) []types.Export {
	var out []types.Export
	for _, n := range nums {
		out = append(out, types.Export{ExportingStackId: aws.String(fmt.Sprintf("test-exporting-stack-id-%d", n)), Name: aws.String(fmt.Sprintf("test-name-%d", n)), Value: aws.String(fmt.Sprintf("test-value-%d", n))})
	}
	return out
}

func TestLazyListStackResourcesUpstream(t *testing.T) {
	runEval(t, "correctly caches calls to the CloudFormation API", func(t *testing.T, e *evalEnv) {
		e.resources()
		l := &lazyResources{cfn: e.cfn, stack: "StackName"}
		// Concurrent callers share the one listing.
		var wg sync.WaitGroup
		for range 3 {
			wg.Go(func() { l.list(t.Context()) })
		}
		wg.Wait()
		res, err := l.list(t.Context())
		if err != nil || len(res) != 0 {
			t.Errorf("list() = %v, %v; want none", res, err)
		}
		if n := len(e.f.CallsTo("ListStackResources")); n != 1 {
			t.Errorf("ListStackResources called %d times, want 1", n)
		}
	})
}

func TestLazyLookupExportUpstream(t *testing.T) {
	runEval(t, "skips over any results that omit Name property", func(t *testing.T, e *evalEnv) {
		withoutName := types.Export{Value: aws.String("value-without-name")}
		e.f.On("ListExports", awsfake.QueryResponse("ListExports", &cloudformation.ListExportsOutput{Exports: append(append(exports(1, 2), withoutName), exports(3)...)}))
		l := &lazyExports{cfn: e.cfn}
		got, err := l.lookup(t.Context(), "test-name-3")
		if err != nil || got == nil || aws.ToString(got.Value) != "test-value-3" {
			t.Errorf("lookup() = %+v, %v; want test-value-3", got, err)
		}
	})
	threePages := func(e *evalEnv) *lazyExports {
		e.f.On("ListExports",
			awsfake.QueryResponse("ListExports", &cloudformation.ListExportsOutput{Exports: exports(1, 2, 3), NextToken: aws.String("next-token-1")}),
			awsfake.QueryResponse("ListExports", &cloudformation.ListExportsOutput{Exports: exports(4, 5, 6), NextToken: aws.String("next-token-2")}),
			awsfake.QueryResponse("ListExports", &cloudformation.ListExportsOutput{Exports: exports(7, 8)}),
		)
		return &lazyExports{cfn: e.cfn}
	}
	runEval(t, "returns the matching export", func(t *testing.T, e *evalEnv) {
		got, err := threePages(e).lookup(t.Context(), "test-name-3")
		if err != nil || got == nil || aws.ToString(got.Name) != "test-name-3" || aws.ToString(got.Value) != "test-value-3" {
			t.Errorf("lookup() = %+v, %v", got, err)
		}
	})
	runEval(t, "stops fetching once export is found", func(t *testing.T, e *evalEnv) {
		threePages(e).lookup(t.Context(), "test-name-3")
		if n := len(e.f.CallsTo("ListExports")); n != 1 {
			t.Errorf("ListExports called %d times, want 1", n)
		}
	})
	runEval(t, "paginates", func(t *testing.T, e *evalEnv) {
		threePages(e).lookup(t.Context(), "test-name-7")
		calls := e.f.CallsTo("ListExports")
		if len(calls) != 3 {
			t.Fatalf("ListExports called %d times, want 3", len(calls))
		}
		awsfake.WantParams(t, calls[1], map[string]string{"NextToken": "next-token-1"})
		awsfake.WantParams(t, calls[2], map[string]string{"NextToken": "next-token-2"})
	})
	runEval(t, "caches the calls to CloudFormation API", func(t *testing.T, e *evalEnv) {
		l := threePages(e)
		for range 3 {
			l.lookup(t.Context(), "test-name-3")
		}
		if n := len(e.f.CallsTo("ListExports")); n != 1 {
			t.Errorf("ListExports called %d times, want 1", n)
		}
	})
	runEval(t, "returns undefined if the export does not exist", func(t *testing.T, e *evalEnv) {
		if got, err := threePages(e).lookup(t.Context(), "test-name-unknown"); got != nil || err != nil {
			t.Errorf("lookup() = %+v, %v; want nil", got, err)
		}
	})
}

// Tests of the evaluator's rules that upstream's tests don't reach.

func TestEvaluateRules(t *testing.T) {
	runEval(t, "AWS::URLSuffix is the domain of the region's CloudFormation endpoint", func(t *testing.T, e *evalEnv) {
		ev := e.evaluatorOf(t, `{}`, nil)
		wantValue(t, ev, `{"Ref": "AWS::URLSuffix"}`, `"amazonaws.com"`)
		ev.region = "cn-north-1"
		ev.urlSuffix = ""
		wantValue(t, ev, `{"Ref": "AWS::URLSuffix"}`, `"amazonaws.com.cn"`)
	})
	runEval(t, "pseudo parameters and parameters, whose empty values read as missing", func(t *testing.T, e *evalEnv) {
		ev := newEvaluator(evaluatorOptions{stackName: "s", template: tplOf(t, `{"Parameters": {"Defaulted": {"Default": "d"}, "EmptyDefault": {"Default": ""}}}`), parameters: map[string]any{"Given": "g", "Empty": ""}, account: "1", region: "r", partition: "p", cfn: e.cfn, cc: e.cc})
		e.resources()
		wantValue(t, ev, `{"Fn::Join": ["/", [{"Ref": "AWS::AccountId"}, {"Ref": "AWS::Region"}, {"Ref": "AWS::Partition"}, {"Ref": "Given"}, {"Ref": "Defaulted"}]]}`, `"1/r/p/g/d"`)
		wantEvaluationError(t, ev, `{"Ref": "Empty"}`, "Parameter or resource 'Empty' could not be found for evaluation")
		wantEvaluationError(t, ev, `{"Ref": "EmptyDefault"}`, "Parameter or resource 'EmptyDefault' could not be found for evaluation")
	})
	runEval(t, "an unknown function, Fn::GetAtt's string form and an export without a value fail", func(t *testing.T, e *evalEnv) {
		ev := e.evaluatorOf(t, `{}`, nil)
		e.resources()
		wantEvaluationError(t, ev, `{"Fn::If": ["C", "a", "b"]}`, "CloudFormation function Fn::If is not supported")
		wantEvaluationError(t, ev, `{"Fn::GetAtt": "Res.Attr"}`, "Attribute 'undefined' of resource 'Res.Attr' could not be found for evaluation")
		e.f.On("ListExports", awsfake.QueryResponse("ListExports", &cloudformation.ListExportsOutput{Exports: []types.Export{{Name: aws.String("empty")}}}))
		wantEvaluationError(t, ev, `{"Fn::ImportValue": "empty"}`, "Export 'empty' exists without a value")
	})
	runEval(t, "Fn::Select's index isn't evaluated, and one out of range is nothing", func(t *testing.T, e *evalEnv) {
		ev := e.evaluatorOf(t, `{}`, nil)
		wantValue(t, ev, `{"Fn::Select": [1, ["a", "b"]]}`, `"b"`)
		wantValue(t, ev, `{"Fn::Select": [5, ["a", "b"]]}`, `null`)
		wantValue(t, ev, `{"Fn::Select": [{"Ref": "One"}, ["a", "b"]]}`, `null`)
	})
	runEval(t, "Fn::Sub reads a resource's attribute, and Fn::Join writes null as nothing", func(t *testing.T, e *evalEnv) {
		ev := e.evaluatorOf(t, `{}`, nil)
		e.resources(summary("Table", "AWS::DynamoDB::Table", "t"))
		wantValue(t, ev, `{"Fn::Sub": "${Table}:${Table.Arn}"}`, `"t:arn:aws:dynamodb:ap-south-east-2:0123456789:table/t"`)
		wantValue(t, ev, `{"Fn::Join": ["-", ["a", null, 2, true]]}`, `"a--2-true"`)
	})
	runEval(t, "a failure to list the stack's resources is no evaluation error, and is remembered", func(t *testing.T, e *evalEnv) {
		ev := e.evaluatorOf(t, `{}`, nil)
		e.f.OnError("ListStackResources", 400, `<ErrorResponse><Error><Code>AccessDenied</Code><Message>no</Message></Error></ErrorResponse>`)
		for range 2 {
			_, err := ev.evaluate(t.Context(), expr(t, `{"Ref": "Res"}`))
			if err == nil || IsEvaluationError(err) {
				t.Errorf("evaluate() error = %v, want the API's", err)
			}
		}
		if n := len(e.f.CallsTo("ListStackResources")); n != 1 {
			t.Errorf("ListStackResources called %d times, want 1", n)
		}
	})
	runEval(t, "concurrent references to a nested stack's outputs share one listing of each stack", func(t *testing.T, e *evalEnv) {
		ev := e.nestedBucketEvaluator(t)
		var wg sync.WaitGroup
		for range 5 {
			wg.Go(func() {
				wantValue(t, ev, `{"Fn::GetAtt": ["NestedStack", "Outputs.BucketName"]}`, `"my-bucket"`)
			})
		}
		wg.Wait()
		e.wantListings(t, map[string]int{"parent-stack": 1, "parent-stack-NestedStack-123": 1})
	})
	runEval(t, "create-only properties come from the type's schema once, and none when it can't be read", func(t *testing.T, e *evalEnv) {
		ev := e.evaluatorOf(t, `{}`, nil)
		e.f.On("DescribeType", awsfake.QueryResponse("DescribeType", &cloudformation.DescribeTypeOutput{Schema: aws.String(`{"createOnlyProperties": ["/properties/QueueName", "/properties/Nested/Inner", "/properties/A~1B", "/other/X", 5]}`)}))
		for range 2 {
			if got, err := ev.createOnlyProperties(t.Context(), "AWS::SQS::Queue"); err != nil || fmt.Sprint(got) != "[QueueName Nested A/B]" {
				t.Errorf("createOnlyProperties() = %v, %v", got, err)
			}
		}
		if n := len(e.f.CallsTo("DescribeType")); n != 1 {
			t.Errorf("DescribeType called %d times, want 1", n)
		}
		e.f.OnError("DescribeType", 400, `<ErrorResponse><Error><Code>TypeNotFoundException</Code><Message>no</Message></Error></ErrorResponse>`)
		if got, err := ev.createOnlyProperties(t.Context(), "AWS::No::Type"); err != nil || len(got) != 0 {
			t.Errorf("createOnlyProperties() of an unknown type = %v, %v, want none", got, err)
		}
		// A cancellation isn't a schema that can't be read, so it is returned, and nothing is remembered.
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if got, err := ev.createOnlyProperties(ctx, "AWS::Other::Type"); !errors.Is(err, context.Canceled) {
			t.Errorf("createOnlyProperties() with a cancelled context = %v, %v, want context.Canceled", got, err)
		}
		if _, ok := ev.createOnly["AWS::Other::Type"]; ok {
			t.Error("a cancelled read was remembered")
		}
	})
	runEval(t, "an evaluation error behind an attribute is named Error, as upstream's CfnEvaluationException is", func(t *testing.T, e *evalEnv) {
		ev := e.evaluatorOf(t, `{"Resources": {"Auth": {"Type": "AWS::ApiGateway::Authorizer", "Properties": {"RestApiId": {"Ref": "Missing"}}}}}`, nil)
		e.resources(summary("Auth", "AWS::ApiGateway::Authorizer", "auth-id"))
		wantEvaluationError(t, ev, `{"Fn::GetAtt": ["Auth", "Foo"]}`, "Could not find 'Foo' attribute of the 'AWS::ApiGateway::Authorizer' resource becausean error occured while attempting to retrieve the information: 'Error:Parameter or resource 'Missing' could not be found for evaluation'")
	})
	runEval(t, "a cancellation while reading an attribute escapes as the cancellation", func(t *testing.T, e *evalEnv) {
		ev := e.evaluatorOf(t, `{"Resources": {"MyCustom": {"Type": "AWS::Custom::Thing", "Properties": {}}}}`, nil)
		e.resources(summary("MyCustom", "AWS::Custom::Thing", "phys-id"))
		ctx, cancel := context.WithCancel(t.Context())
		e.f.Handle("GetResource", func(awsfake.Call) awsfake.Response {
			cancel()
			return awsfake.Response{Status: 400, Body: `{"__type": "ResourceNotFoundException", "Message": "Resource not found"}`}
		})
		_, err := ev.evaluate(ctx, expr(t, `{"Fn::GetAtt": ["MyCustom", "Bar"]}`))
		if !errors.Is(err, context.Canceled) || IsEvaluationError(err) {
			t.Errorf("evaluate() error = %v, want the cancellation, not an evaluation error", err)
		}
	})
	t.Run("nested stacks are searched in the order of each template's resources", func(t *testing.T) {
		child := func(name string) map[string]cfnstack.NestedStack {
			return map[string]cfnstack.NestedStack{"X": {PhysicalName: name}}
		}
		withX := tplOf(t, `{"Resources": {"X": {"Type": "AWS::CloudFormation::Stack"}}}`)
		nested := map[string]cfnstack.NestedStack{
			"A": {PhysicalName: "a", Generated: withX, Nested: child("from-a")},
			"B": {PhysicalName: "b", Generated: withX, Nested: child("from-b")},
		}
		root := tplOf(t, `{"Resources": {"B": {"Type": "AWS::CloudFormation::Stack"}, "Other": {"Type": "AWS::SQS::Queue"}, "A": {"Type": "AWS::CloudFormation::Stack"}}}`)
		if n, ok := findNestedStack("X", nested, root); !ok || n.PhysicalName != "from-b" {
			t.Errorf("findNestedStack() = %+v, %t, want B's X, the first in template order", n, ok)
		}
		if n, ok := findNestedStack("A", nested, root); !ok || n.PhysicalName != "a" {
			t.Errorf("findNestedStack(A) = %+v, %t, want A", n, ok)
		}
	})
}
