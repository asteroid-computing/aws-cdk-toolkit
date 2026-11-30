// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package diagnose

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
)

// The custom-resource tests from upstream's resource-investigation.test.ts, then tests of the paged log reads.

const crStackARN = "arn:aws:cloudformation:us-east-1:123456789012:stack/MyStack/abc"

func customResourceError() resourceError {
	return resourceError{
		StackARN:     crStackARN,
		LogicalID:    "MyCustomResource",
		ResourceType: "Custom::MyThing",
		Message:      "See the details in CloudWatch Log Stream: 2026/06/15/[$LATEST]streamabc",
	}
}

// templateBody answers GetTemplate with the template body.
func templateBody(f *awsfake.Server, body string) {
	f.On("GetTemplate", awsfake.QueryResponse("GetTemplate", &cloudformation.GetTemplateOutput{TemplateBody: aws.String(body)}))
}

// templateWith is a template whose MyCustomResource has the ServiceToken, as JSON.
func templateWith(serviceToken string) string {
	return `{"Resources": {"MyCustomResource": {"Type": "Custom::MyThing", "Properties": {"ServiceToken": ` + serviceToken + `}}}}`
}

const literalToken = `"arn:aws:lambda:us-east-1:123456789012:function:my-cr-fn"`

// stackResources answers DescribeStackResources with a resource of each logical ID asked for: logicalID, type and physical ID.
func stackResources(f *awsfake.Server, resources ...[3]string) {
	f.Handle("DescribeStackResources", func(c awsfake.Call) awsfake.Response {
		var out []types.StackResource
		for _, r := range resources {
			if c.Params.Get("LogicalResourceId") == r[0] {
				s := types.StackResource{LogicalResourceId: aws.String(r[0]), PhysicalResourceId: aws.String(r[2]), ResourceStatus: types.ResourceStatusCreateComplete, Timestamp: aws.Time(time.Unix(0, 0))}
				if r[1] != "" {
					s.ResourceType = aws.String(r[1])
				}
				out = append(out, s)
			}
		}
		return awsfake.Response{Status: 200, Body: awsfake.QueryResponse("DescribeStackResources", &cloudformation.DescribeStackResourcesOutput{StackResources: out})}
	})
}

// logGroups answers FilterLogEvents with the messages of each log group, and no events for any other.
func logGroups(t *testing.T, f *awsfake.Server, byGroup map[string][]string) {
	logsHandler(t, f, func(p map[string]any) any {
		group, _ := p["logGroupName"].(string)
		return events("", byGroup[group]...)
	})
}

func TestCustomResourceTemplateLogGroup(t *testing.T) {
	f, x, _ := newInvestigator(t)
	templateBody(f, `{"Resources": {
		"MyCustomResource": {"Type": "Custom::MyThing", "Properties": {"ServiceToken": {"Fn::GetAtt": ["ProviderFn", "Arn"]}}},
		"ProviderFn": {"Type": "AWS::Lambda::Function", "Properties": {"LoggingConfig": {"LogGroup": "/custom/grp"}}}
	}}`)
	stackResources(f, [3]string{"ProviderFn", "", "arn:aws:lambda:us-east-1:123456789012:function:provider-fn"})
	logGroups(t, f, map[string][]string{"/custom/grp": {"configured group line"}})
	got, err := x.resource(t.Context(), customResourceError(), false)
	if err != nil {
		t.Fatal(err)
	}
	if calls := f.CallsTo("GetFunctionConfiguration"); len(calls) != 0 {
		t.Errorf("GetFunctionConfiguration called %d times, want none, the template having the log group", len(calls))
	}
	wantMessages(t, source(got, "Custom Resource Lambda Logs"), "Logs from /custom/grp:", "configured group line")
}

func TestCustomResourceTemplateLogGroupRef(t *testing.T) {
	f, x, _ := newInvestigator(t)
	templateBody(f, `{"Resources": {
		"MyCustomResource": {"Type": "Custom::MyThing", "Properties": {"ServiceToken": {"Fn::GetAtt": ["ProviderFn", "Arn"]}}},
		"ProviderFn": {"Type": "AWS::Lambda::Function", "Properties": {"LoggingConfig": {"LogGroup": {"Ref": "FnLogs"}}}},
		"FnLogs": {"Type": "AWS::Logs::LogGroup", "Properties": {"LogGroupName": "/explicit/group/name"}}
	}}`)
	stackResources(f, [3]string{"ProviderFn", "", "arn:aws:lambda:us-east-1:123456789012:function:provider-fn"})
	logGroups(t, f, map[string][]string{"/explicit/group/name": {"x"}})
	got, err := x.resource(t.Context(), customResourceError(), false)
	if err != nil {
		t.Fatal(err)
	}
	if calls := f.CallsTo("GetFunctionConfiguration"); len(calls) != 0 {
		t.Errorf("GetFunctionConfiguration called %d times, want none", len(calls))
	}
	if c := source(got, "Custom Resource Lambda Logs"); c == nil || c.Messages[0] != "Logs from /explicit/group/name:" {
		t.Errorf("contexts = %+v, want the explicit group's", got)
	}
}

func TestCustomResourceGeneratedLogGroupName(t *testing.T) {
	f, x, _ := newInvestigator(t)
	templateBody(f, `{"Resources": {
		"MyCustomResource": {"Type": "Custom::MyThing", "Properties": {"ServiceToken": {"Fn::GetAtt": ["ProviderFn", "Arn"]}}},
		"ProviderFn": {"Type": "AWS::Lambda::Function", "Properties": {"LoggingConfig": {"LogGroup": {"Ref": "FnLogs"}}}},
		"FnLogs": {"Type": "AWS::Logs::LogGroup", "Properties": {"RetentionInDays": 7}}
	}}`)
	stackResources(f, [3]string{"ProviderFn", "", "arn:aws:lambda:us-east-1:123456789012:function:provider-fn"}, [3]string{"FnLogs", "", "MyStack-FnLogs-GENERATED123"})
	logGroups(t, f, map[string][]string{"MyStack-FnLogs-GENERATED123": {"advanced logging line"}})
	got, err := x.resource(t.Context(), customResourceError(), false)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range f.CallsTo("DescribeStackResources") {
		awsfake.WantParams(t, c, map[string]string{"StackName": crStackARN})
	}
	if calls := f.CallsTo("GetFunctionConfiguration"); len(calls) != 0 {
		t.Errorf("GetFunctionConfiguration called %d times, want none", len(calls))
	}
	wantMessages(t, source(got, "Custom Resource Lambda Logs"), "Logs from MyStack-FnLogs-GENERATED123:", "advanced logging line")
}

func TestCustomResourceLiteralServiceToken(t *testing.T) {
	f, x, _ := newInvestigator(t)
	templateBody(f, templateWith(literalToken))
	f.On("FilterLogEvents", jsonBody(events("", `Traceback: KeyError "Foo"`)))
	got, err := x.resource(t.Context(), customResourceError(), false)
	if err != nil {
		t.Fatal(err)
	}
	wantJSONParams(t, f.CallsTo("FilterLogEvents")[0], map[string]any{"logGroupName": "/aws/lambda/my-cr-fn", "logStreamNames": []any{"2026/06/15/[$LATEST]streamabc"}})
	awsfake.WantParams(t, f.CallsTo("GetTemplate")[0], map[string]string{"StackName": crStackARN, "TemplateStage": "Original"})
	if calls := f.CallsTo("GetFunctionConfiguration"); len(calls) != 0 {
		t.Errorf("GetFunctionConfiguration called %d times, want none, the convention group having events", len(calls))
	}
	c := source(got, "Custom Resource Lambda Logs")
	wantMessages(t, c, "Logs from /aws/lambda/my-cr-fn:", `Traceback: KeyError "Foo"`)
	if c.LinkLabel != "Logs" || !strings.Contains(c.Link, "logsV2:log-groups") {
		t.Errorf("link = %q %q, want the log group's", c.LinkLabel, c.Link)
	}
}

func TestCustomResourceGetAttServiceToken(t *testing.T) {
	f, x, _ := newInvestigator(t)
	templateBody(f, templateWith(`{"Fn::GetAtt": ["ProviderFn", "Arn"]}`))
	stackResources(f, [3]string{"ProviderFn", "", "arn:aws:lambda:us-east-1:123456789012:function:provider-fn"})
	f.On("FilterLogEvents", jsonBody(events("", "log line")))
	got, err := x.resource(t.Context(), customResourceError(), false)
	if err != nil {
		t.Fatal(err)
	}
	awsfake.WantParams(t, f.CallsTo("DescribeStackResources")[0], map[string]string{"StackName": crStackARN, "LogicalResourceId": "ProviderFn"})
	wantJSONParams(t, f.CallsTo("FilterLogEvents")[0], map[string]any{"logGroupName": "/aws/lambda/provider-fn"})
	if source(got, "Custom Resource Lambda Logs") == nil {
		t.Errorf("contexts = %+v, want the function's logs", got)
	}
}

func TestCustomResourceRefServiceToken(t *testing.T) {
	f, x, _ := newInvestigator(t)
	templateBody(f, templateWith(`{"Ref": "ProviderFn"}`))
	stackResources(f, [3]string{"ProviderFn", "", "arn:aws:lambda:us-east-1:123456789012:function:ref-fn"})
	f.On("FilterLogEvents", jsonBody(events("", "x")))
	if _, err := x.resource(t.Context(), customResourceError(), false); err != nil {
		t.Fatal(err)
	}
	awsfake.WantParams(t, f.CallsTo("DescribeStackResources")[0], map[string]string{"StackName": crStackARN, "LogicalResourceId": "ProviderFn"})
}

func TestCustomResourceConfiguredLogGroup(t *testing.T) {
	f, x, _ := newInvestigator(t)
	templateBody(f, templateWith(literalToken))
	logGroups(t, f, map[string][]string{"/custom/log/group": {"custom group line"}})
	f.On("GetFunctionConfiguration", `{"LoggingConfig": {"LogGroup": "/custom/log/group"}}`)
	got, err := x.resource(t.Context(), customResourceError(), false)
	if err != nil {
		t.Fatal(err)
	}
	awsfake.WantParams(t, f.CallsTo("GetFunctionConfiguration")[0], map[string]string{"FunctionName": "my-cr-fn"})
	c := source(got, "Custom Resource Lambda Logs")
	wantMessages(t, c, "Logs from /custom/log/group:", "custom group line")
	if !strings.Contains(c.Link, "$252Fcustom") {
		t.Errorf("link = %q, want the configured group's, encoded twice", c.Link)
	}
}

func TestCustomResourceLogWindow(t *testing.T) {
	f, x, _ := newInvestigator(t)
	templateBody(f, templateWith(literalToken))
	f.On("FilterLogEvents", jsonBody(events("", "rollback failure")))
	failed := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	e := customResourceError()
	e.Timestamp = failed
	if _, err := x.resource(t.Context(), e, false); err != nil {
		t.Fatal(err)
	}
	wantJSONParams(t, f.CallsTo("FilterLogEvents")[0], map[string]any{"logGroupName": "/aws/lambda/my-cr-fn", "startTime": failed.Add(-2 * time.Minute).UnixMilli(), "endTime": failed.Add(15 * time.Minute).UnixMilli()})
}

func TestCustomResourceLogWindowWithoutTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, x, _ := newInvestigator(t)
		templateBody(f, templateWith(literalToken))
		f.On("FilterLogEvents", jsonBody(events("", "a line")))
		if _, err := x.resource(t.Context(), customResourceError(), false); err != nil {
			t.Fatal(err)
		}
		p := params(t, f.CallsTo("FilterLogEvents")[0])
		if p["startTime"] != float64(time.Now().Add(-30*time.Minute).UnixMilli()) || p["endTime"] != nil {
			t.Errorf("FilterLogEvents = %v, want the last 30 minutes", p)
		}
	})
}

func TestCustomResourceType(t *testing.T) {
	f, x, _ := newInvestigator(t)
	templateBody(f, `{"Resources": {"MyCustomResource": {"Type": "AWS::CloudFormation::CustomResource", "Properties": {"ServiceToken": `+literalToken+`}}}}`)
	f.On("FilterLogEvents", jsonBody(events("", "x")))
	e := customResourceError()
	e.ResourceType = "AWS::CloudFormation::CustomResource"
	got, err := x.resource(t.Context(), e, false)
	if err != nil {
		t.Fatal(err)
	}
	if source(got, "Custom Resource Lambda Logs") == nil {
		t.Errorf("contexts = %+v, want the function's logs", got)
	}
}

func TestCustomResourceNoLogs(t *testing.T) {
	f, x, _ := newInvestigator(t)
	templateBody(f, templateWith(literalToken))
	got, err := x.resource(t.Context(), customResourceError(), false)
	if err != nil {
		t.Fatal(err)
	}
	if c := source(got, "Custom Resource Lambda Logs"); c == nil || !strings.Contains(strings.Join(c.Messages, "\n"), "No log events found") {
		t.Errorf("contexts = %+v, want no log events found", got)
	}
}

func TestCustomResourceNoServiceToken(t *testing.T) {
	f, x, _ := newInvestigator(t)
	templateBody(f, `{"Resources": {"MyCustomResource": {"Type": "Custom::MyThing", "Properties": {}}}}`)
	if got, err := x.resource(t.Context(), customResourceError(), false); err != nil || got != nil {
		t.Errorf("resource = %+v, %v, want nothing", got, err)
	}
}

func TestCustomResourceNotLambda(t *testing.T) {
	f, x, _ := newInvestigator(t)
	templateBody(f, templateWith(`"arn:aws:sns:us-east-1:123456789012:my-topic"`))
	if got, err := x.resource(t.Context(), customResourceError(), false); err != nil || got != nil {
		t.Errorf("resource = %+v, %v, want nothing", got, err)
	}
}

func TestCustomResourceWithoutLogicalID(t *testing.T) {
	f, x, _ := newInvestigator(t)
	e := customResourceError()
	e.LogicalID = ""
	if got, err := x.resource(t.Context(), e, false); err != nil || got != nil {
		t.Errorf("resource = %+v, %v, want nothing", got, err)
	}
	if calls := f.Calls(); len(calls) != 0 {
		t.Errorf("calls = %+v, want none", calls)
	}
}

func TestCustomResourceReferenceNotLambda(t *testing.T) {
	f, x, _ := newInvestigator(t)
	templateBody(f, templateWith(`{"Ref": "MyOtherResource"}`))
	stackResources(f, [3]string{"MyOtherResource", "AWS::SNS::Topic", "MyStack-MyOtherResource-ABC123"})
	if got, err := x.resource(t.Context(), customResourceError(), false); err != nil || got != nil {
		t.Errorf("resource = %+v, %v, want nothing", got, err)
	}
	if calls := f.CallsTo("FilterLogEvents"); len(calls) != 0 {
		t.Errorf("FilterLogEvents called %d times, want none for a resource that isn't a function", len(calls))
	}
}

func TestCustomResourceFetchError(t *testing.T) {
	f, x, _ := newInvestigator(t)
	templateBody(f, templateWith(literalToken))
	f.OnError("FilterLogEvents", 400, `{"__type": "AccessDeniedException", "message": "not allowed"}`)
	got, err := x.resource(t.Context(), customResourceError(), false)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(source(got, "Custom Resource Lambda Logs").Messages, "\n")
	if !strings.Contains(text, "Could not fetch logs") || strings.Contains(text, "No log events found") {
		t.Errorf("messages = %q, want the failed fetch, told apart from an empty group", text)
	}
}

func TestCustomResourceYAMLGetAtt(t *testing.T) {
	f, x, _ := newInvestigator(t)
	templateBody(f, "Resources:\n  MyCustomResource:\n    Type: Custom::MyThing\n    Properties:\n      ServiceToken: !GetAtt ProviderFn.Arn\n")
	stackResources(f, [3]string{"ProviderFn", "", "arn:aws:lambda:us-east-1:123456789012:function:yaml-fn"})
	f.On("FilterLogEvents", jsonBody(events("", "x")))
	if _, err := x.resource(t.Context(), customResourceError(), false); err != nil {
		t.Fatal(err)
	}
	awsfake.WantParams(t, f.CallsTo("DescribeStackResources")[0], map[string]string{"StackName": crStackARN, "LogicalResourceId": "ProviderFn"})
	wantJSONParams(t, f.CallsTo("FilterLogEvents")[0], map[string]any{"logGroupName": "/aws/lambda/yaml-fn"})
}

func TestCustomResourceStaleStream(t *testing.T) {
	f, x, _ := newInvestigator(t)
	templateBody(f, templateWith(literalToken))
	f.On("FilterLogEvents", jsonBody(events("")), jsonBody(events("", "actual failure on update")))
	got, err := x.resource(t.Context(), customResourceError(), false)
	if err != nil {
		t.Fatal(err)
	}
	wantMessages(t, source(got, "Custom Resource Lambda Logs"), "Logs from /aws/lambda/my-cr-fn:", "actual failure on update")
	calls := f.CallsTo("FilterLogEvents")
	if len(calls) != 2 {
		t.Fatalf("FilterLogEvents called %d times, want the stream, then the group", len(calls))
	}
	wantJSONParams(t, calls[0], map[string]any{"logGroupName": "/aws/lambda/my-cr-fn", "logStreamNames": []any{"2026/06/15/[$LATEST]streamabc"}})
	if p := params(t, calls[1]); p["logStreamNames"] != nil {
		t.Errorf("second FilterLogEvents = %v, want the whole group", p)
	}
}

func TestCustomResourceLinksConfiguredGroup(t *testing.T) {
	f, x, _ := newInvestigator(t)
	templateBody(f, templateWith(literalToken))
	f.On("GetFunctionConfiguration", `{"LoggingConfig": {"LogGroup": "/custom/log/group"}}`)
	got, err := x.resource(t.Context(), customResourceError(), false)
	if err != nil {
		t.Fatal(err)
	}
	c := source(got, "Custom Resource Lambda Logs")
	if !strings.Contains(strings.Join(c.Messages, "\n"), "No log events found") || c.Messages[0] != "Logs from /custom/log/group:" {
		t.Errorf("messages = %q, want the configured group's, empty", c.Messages)
	}
	if !strings.Contains(c.Link, "$252Fcustom$252Flog$252Fgroup") || strings.Contains(c.Link, "my-cr-fn") {
		t.Errorf("link = %q, want the configured group's", c.Link)
	}
}

func TestCustomResourceEmptyConfiguredGroupAfterFailedFetch(t *testing.T) {
	// The configured group's empty answer says more than the convention group's failure.
	f, x, _ := newInvestigator(t)
	templateBody(f, templateWith(literalToken))
	f.On("GetFunctionConfiguration", `{"LoggingConfig": {"LogGroup": "/custom/log/group"}}`)
	f.Handle("FilterLogEvents", func(c awsfake.Call) awsfake.Response {
		if params(t, c)["logGroupName"] == "/aws/lambda/my-cr-fn" {
			return awsfake.Response{Status: http.StatusBadRequest, Body: `{"__type": "AccessDeniedException", "message": "not allowed"}`}
		}
		return awsfake.Response{Status: http.StatusOK, Body: jsonBody(events(""))}
	})
	got, err := x.resource(t.Context(), customResourceError(), false)
	if err != nil {
		t.Fatal(err)
	}
	wantMessages(t, source(got, "Custom Resource Lambda Logs"), "Logs from /custom/log/group:", "No log events found around the time of failure. The function may not have produced output, or logging may not be configured.")
}

func TestCustomResourceLogPages(t *testing.T) {
	f, x, _ := newInvestigator(t)
	templateBody(f, templateWith(literalToken))
	// The stream's first page is empty, but not its last.
	f.On("FilterLogEvents", jsonBody(events("page2")), jsonBody(events("", "2026-06-19T18:25:11.112Z\treq-1\tERROR\tfound on page 2")))
	got, err := x.resource(t.Context(), customResourceError(), false)
	if err != nil {
		t.Fatal(err)
	}
	wantMessages(t, source(got, "Custom Resource Lambda Logs"), "Logs from /aws/lambda/my-cr-fn:", "ERROR found on page 2")
	calls := f.CallsTo("FilterLogEvents")
	if len(calls) != 2 || params(t, calls[1])["nextToken"] != "page2" || params(t, calls[1])["logStreamNames"] == nil {
		t.Errorf("FilterLogEvents calls = %d, want the stream's two pages", len(calls))
	}
}

func TestCustomResourceLogLaterPageFails(t *testing.T) {
	f, x, rec := newInvestigator(t)
	templateBody(f, templateWith(literalToken))
	failSecondLogPage(f, events("page2", "2026-06-19T18:25:11.112Z\treq-1\tERROR\tfound on page 1"))
	got, err := x.resource(t.Context(), customResourceError(), false)
	if err != nil {
		t.Fatal(err)
	}
	// The stream's lines are kept, so the whole log group isn't read.
	wantMessages(t, source(got, "Custom Resource Lambda Logs"), "Logs from /aws/lambda/my-cr-fn:", "ERROR found on page 1")
	if n := len(f.CallsTo("FilterLogEvents")); n != 2 {
		t.Errorf("FilterLogEvents called %d times, want the stream's two pages", n)
	}
	if want := "Custom resource investigation: failed to fetch page 2 of the logs from /aws/lambda/my-cr-fn, so only the pages before it are shown: not allowed"; !slices.Contains(debugs(rec), want) {
		t.Errorf("debug messages = %q, want %q", debugs(rec), want)
	}
}

func TestCustomResourcePlatformLinesOnly(t *testing.T) {
	f, x, _ := newInvestigator(t)
	templateBody(f, templateWith(literalToken))
	// Events that are all Lambda's own lines are still events: the group isn't empty, and nothing else is read.
	f.On("FilterLogEvents", jsonBody(events("", "START RequestId: req-1 Version: $LATEST", "END RequestId: req-1")))
	got, err := x.resource(t.Context(), customResourceError(), false)
	if err != nil {
		t.Fatal(err)
	}
	wantMessages(t, source(got, "Custom Resource Lambda Logs"), "Logs from /aws/lambda/my-cr-fn:")
	if n := len(f.CallsTo("FilterLogEvents")); n != 1 {
		t.Errorf("FilterLogEvents called %d times, want once", n)
	}
}

func TestCustomResourceCancelled(t *testing.T) {
	f, x, rec := newInvestigator(t)
	templateBody(f, templateWith(literalToken))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := x.resource(ctx, customResourceError(), false); err != context.Canceled {
		t.Errorf("resource = %v, want the context's error", err)
	}
	if got := debugs(rec); len(got) != 0 {
		t.Errorf("debug messages = %q, want none for a cancellation", got)
	}
}

func TestCustomResourceDebugMessages(t *testing.T) {
	f, x, rec := newInvestigator(t)
	templateBody(f, `{"Resources": {"MyCustomResource": {"Type": "Custom::MyThing", "Properties": {}}}}`)
	if _, err := x.resource(t.Context(), customResourceError(), false); err != nil {
		t.Fatal(err)
	}
	if got, want := debugs(rec), []string{`Custom resource investigation: no ServiceToken on resource "MyCustomResource"`}; !slices.Equal(got, want) {
		t.Errorf("debug messages = %q, want %q", got, want)
	}
}
