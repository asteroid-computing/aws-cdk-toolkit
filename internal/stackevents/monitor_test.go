// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package stackevents

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// newMonitor returns a monitor of StackName that reports the events from event 100 on, as upstream's tests set it up, and the recorder of its messages.
func newMonitor(cfn CloudFormation) (*Monitor, *toolkittest.Recorder) {
	rec := &toolkittest.Recorder{}
	m := NewMonitor(cfn, iohelper.New(rec, iohost.ActionDeploy), MonitorOptions{StackARN: "StackName", Since: t100})
	return m, rec
}

// monitorOnce starts a monitor of StackName, lets it poll once, and stops it, in a synctest bubble.
func monitorOnce(t *testing.T, cfn CloudFormation) (Result, *toolkittest.Recorder) {
	t.Helper()
	var res Result
	var rec *toolkittest.Recorder
	synctest.Test(t, func(t *testing.T) {
		var m *Monitor
		m, rec = newMonitor(cfn)
		if err := m.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(DefaultPollingInterval)
		synctest.Wait()
		var err error
		if res, err = m.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
	return res, rec
}

// sent returns the monitor's messages in brief: their codes, without the CDK_TOOLKIT_ prefix, with the event ID of each I5502.
func sent(rec *toolkittest.Recorder) []string {
	var out []string
	for _, m := range rec.Messages() {
		s := strings.TrimPrefix(m.Code, "CDK_TOOLKIT_")
		if a, ok := iohost.ToolkitI5502.Data(m); ok {
			s += ":" + aws.ToString(a.Event.EventId)
		}
		if m.Code == "" {
			s = m.Level.String() + ": " + m.Text
		}
		out = append(out, s)
	}
	return out
}

func wantSent(t *testing.T, rec *toolkittest.Recorder, want ...string) {
	t.Helper()
	if got := sent(rec); !slices.Equal(got, want) {
		t.Errorf("messages = %q, want %q", got, want)
	}
}

// activities returns the events the monitor sent as I5502.
func activities(rec *toolkittest.Recorder) []iohost.StackActivity {
	var out []iohost.StackActivity
	for _, m := range rec.Messages() {
		if a, ok := iohost.ToolkitI5502.Data(m); ok {
			out = append(out, a)
		}
	}
	return out
}

func TestMonitorReadsNextPage(t *testing.T) {
	f, cfn := newFake(t)
	f.On("DescribeStackEvents", page("", event(102), event(101)), page(""))

	_, rec := monitorOnce(t, cfn)
	wantSent(t, rec, "I5501", "I5502:101", "I5502:102", "I5503")
}

func TestMonitorStopsAtSeenEvent(t *testing.T) {
	f, cfn := newFake(t)
	f.On("DescribeStackEvents", page("", event(101)), page("", event(102), event(101)), page(""))

	synctest.Test(t, func(t *testing.T) {
		m, rec := newMonitor(cfn)
		if err := m.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * DefaultPollingInterval)
		synctest.Wait()
		if _, err := m.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		wantSent(t, rec, "I5501", "I5502:101", "I5502:102", "I5503")
	})
}

func TestMonitorStopsAtOldEvent(t *testing.T) {
	f, cfn := newFake(t)
	f.On("DescribeStackEvents", page("", event(101), event(95)), page(""))

	_, rec := monitorOnce(t, cfn)
	wantSent(t, rec, "I5501", "I5502:101", "I5503")
}

func TestMonitorPollsWhenStopped(t *testing.T) {
	f, cfn := newFake(t)
	f.On("DescribeStackEvents", page("", event(101)), page("", event(102), event(101)))

	_, rec := monitorOnce(t, cfn)
	wantSent(t, rec, "I5501", "I5502:101", "I5502:102", "I5503")
	if n := len(f.CallsTo("DescribeStackEvents")); n != 2 {
		t.Errorf("DescribeStackEvents called %d times, want 2", n)
	}
}

func TestMonitorPollingInterval(t *testing.T) {
	f, cfn := newFake(t)
	f.On("DescribeStackEvents", page(""))

	synctest.Test(t, func(t *testing.T) {
		rec := &toolkittest.Recorder{}
		m := NewMonitor(cfn, iohelper.New(rec, iohost.ActionDeploy), MonitorOptions{StackARN: "StackName", PollingInterval: 10 * time.Second})
		if err := m.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(25 * time.Second)
		synctest.Wait()
		if n := len(f.CallsTo("DescribeStackEvents")); n != 2 {
			t.Errorf("DescribeStackEvents called %d times in 25 s, want 2", n)
		}
		if _, err := m.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestMonitorFailedFinalPoll(t *testing.T) {
	f, cfn := newFake(t)
	f.OnError("DescribeStackEvents", http.StatusBadRequest, apiError("Throttling", "Rate exceeded"))

	_, rec := monitorOnce(t, cfn)
	wantSent(t, rec,
		"I5501",
		"E5500",
		"W5500",
		"debug: Error occurred during final stack event poll: Throttling: Rate exceeded",
		"I5503",
	)
	if got := rec.WithCode("CDK_TOOLKIT_E5500")[0].Text; got != "Error occurred while monitoring stack: Throttling: Rate exceeded" {
		t.Errorf("E5500 text = %q", got)
	}
	if got := rec.WithCode("CDK_TOOLKIT_W5500")[0].Text; got != "Could not read the final stack events, the event log may be incomplete (Throttling). Run again with -v to see the full error." {
		t.Errorf("W5500 text = %q", got)
	}
}

// blockingCFN answers DescribeStackEvents from its replies channel, blocking until a reply comes.
type blockingCFN struct {
	CloudFormation
	replies chan func() (*cloudformation.DescribeStackEventsOutput, error)
}

func (b *blockingCFN) DescribeStackEvents(ctx context.Context, in *cloudformation.DescribeStackEventsInput, opts ...func(*cloudformation.Options)) (*cloudformation.DescribeStackEventsOutput, error) {
	return (<-b.replies)()
}

func TestMonitorStopWaitsForPollInFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfn := &blockingCFN{replies: make(chan func() (*cloudformation.DescribeStackEventsOutput, error))}
		m, rec := newMonitor(cfn)
		if err := m.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(DefaultPollingInterval)
		synctest.Wait() // the first poll is in flight

		stopped := make(chan error)
		go func() {
			_, err := m.Stop(t.Context())
			stopped <- err
		}()
		synctest.Wait()
		cfn.replies <- func() (*cloudformation.DescribeStackEventsOutput, error) {
			return nil, &smithy.GenericAPIError{Code: "Throttling", Message: "Rate exceeded"}
		}
		cfn.replies <- func() (*cloudformation.DescribeStackEventsOutput, error) {
			return &cloudformation.DescribeStackEventsOutput{StackEvents: []types.StackEvent{{EventId: aws.String("101"), Timestamp: aws.Time(time.UnixMilli(t0 + 101000))}}}, nil
		}
		if err := <-stopped; err != nil {
			t.Fatal(err)
		}
		wantSent(t, rec, "I5501", "E5500", "I5502:101", "I5503")
	})
}

// A cancelled monitor stops polling, but Stop still reads the last events (EG-5).
func TestMonitorCancelled(t *testing.T) {
	f, cfn := newFake(t)
	f.On("DescribeStackEvents", page("", event(101)))

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		m, rec := newMonitor(cfn)
		if err := m.Start(ctx); err != nil {
			t.Fatal(err)
		}
		cancel()
		time.Sleep(10 * DefaultPollingInterval)
		synctest.Wait()
		if n := len(f.CallsTo("DescribeStackEvents")); n != 0 {
			t.Errorf("DescribeStackEvents called %d times after cancellation, want 0", n)
		}
		if _, err := m.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		wantSent(t, rec, "I5501", "I5502:101", "I5503")
	})
}

func TestMonitorErrors(t *testing.T) {
	tests := []struct {
		name         string
		event        ev
		wantMessages []string
		wantCode     string
	}{
		{name: "root stack", event: errorEvent(100, nil), wantMessages: []string{"Test Error"}, wantCode: "ResourceType:UnknownError"},
		{name: "error code", event: errorEvent(100, func(e *ev) { e.ResourceStatusReason = "Test Error (Error Code: OhNo)" }), wantMessages: []string{"Test Error (Error Code: OhNo)"}, wantCode: "ResourceType:OhNo"},
		{name: "non-AWS resource", event: errorEvent(100, func(e *ev) { e.ResourceType = "Private::Resource::Type" }), wantMessages: []string{"Test Error"}, wantCode: "PrivateResourceError"},
		{
			name: "nested stack that already completed",
			event: errorEvent(100, func(e *ev) {
				e.LogicalResourceId, e.PhysicalResourceId, e.ResourceType, e.ResourceStatusReason, e.ResourceStatus = "nestedStackLogicalResourceId", "nestedStackPhysicalResourceId", "AWS::CloudFormation::Stack", "nested stack status reason", "CREATE_COMPLETE"
			}),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, cfn := newFake(t)
			f.On("DescribeStackEvents", page("", tt.event), page(""))

			res, _ := monitorOnce(t, cfn)
			if got := res.Errors.Messages(); !slices.Equal(got, tt.wantMessages) {
				t.Errorf("error messages = %q, want %q", got, tt.wantMessages)
			}
			if got := res.Errors.RootCauseErrorCode(); got != tt.wantCode {
				t.Errorf("root cause code = %q, want %q", got, tt.wantCode)
			}
			if n := len(f.CallsTo("DescribeStackEvents")); n != 2 {
				t.Errorf("DescribeStackEvents called %d times, want 2: a completed nested stack isn't polled", n)
			}
		})
	}
}

func TestMonitorNestedStackErrors(t *testing.T) {
	nested := func(nr int, status, reason string) ev {
		return errorEvent(nr, func(e *ev) {
			e.LogicalResourceId, e.PhysicalResourceId, e.ResourceType, e.ResourceStatus, e.ResourceStatusReason = "nestedStackLogicalResourceId", "nestedStackPhysicalResourceId", "AWS::CloudFormation::Stack", status, reason
		})
	}
	f, cfn := newFake(t)
	f.On("DescribeStackEvents",
		page("", nested(102, "UPDATE_FAILED", "nested stack failed"), nested(100, "UPDATE_IN_PROGRESS", "Test Error")),
		page("", errorEvent(101, func(e *ev) {
			e.LogicalResourceId, e.ResourceType, e.ResourceStatusReason = "nestedResource", "AWS::Nested::Resource", "actual failure error message (Error Code: Explosion)"
		})),
		page(""),
	)

	res, _ := monitorOnce(t, cfn)
	calls := f.CallsTo("DescribeStackEvents")
	awsfake.WantParams(t, calls[0], map[string]string{"StackName": "StackName"})
	awsfake.WantParams(t, calls[1], map[string]string{"StackName": "nestedStackPhysicalResourceId"})
	if got, want := res.Errors.Messages(), []string{"actual failure error message (Error Code: Explosion)"}; !slices.Equal(got, want) {
		t.Errorf("error messages = %q, want %q", got, want)
	}
	if got := res.Errors.RootCauseErrorCode(); got != "NestedResource:Explosion" {
		t.Errorf("root cause code = %q, want NestedResource:Explosion", got)
	}
}

func TestMonitorNestedStackWithoutPhysicalID(t *testing.T) {
	f, cfn := newFake(t)
	f.On("DescribeStackEvents",
		page("nextToken", errorEvent(100, func(e *ev) {
			e.LogicalResourceId, e.PhysicalResourceId, e.ResourceType, e.ResourceStatusReason = "nestedStackLogicalResourceId", "", "AWS::CloudFormation::Stack", "nested stack failed"
		})),
		page("", errorEvent(101, func(e *ev) {
			e.LogicalResourceId, e.ResourceType, e.ResourceStatusReason = "OtherResource", "Some::Other::Resource", "some failure"
		})),
		page(""),
	)

	res, _ := monitorOnce(t, cfn)
	if got := res.Errors.Messages(); !slices.Equal(got, []string{"some failure"}) {
		t.Errorf("error messages = %q, want [some failure]", got)
	}
	calls := f.CallsTo("DescribeStackEvents")
	awsfake.WantParams(t, calls[0], map[string]string{"StackName": "StackName"})
	awsfake.WantParams(t, calls[1], map[string]string{"StackName": "StackName", "NextToken": "nextToken"})
}

func TestMonitorDeleteFailures(t *testing.T) {
	f, cfn := newFake(t)
	f.On("DescribeStackEvents", page("", errorEvent(101, func(e *ev) { e.ResourceStatus = "DELETE_FAILED" })), page(""))

	res, _ := monitorOnce(t, cfn)
	want := []DeleteFailure{{LogicalResourceID: "testLogicalId", PhysicalResourceID: "testPhysicalResourceId", ResourceType: "AWS::Resource::Type", Reason: "Test Error"}}
	if !slices.Equal(res.DeleteFailures, want) {
		t.Errorf("DeleteFailures = %+v, want %+v", res.DeleteFailures, want)
	}
}

func TestMonitorActivity(t *testing.T) {
	f, cfn := newFake(t)
	f.On("DescribeStackEvents", page("", errorEvent(101, func(e *ev) { e.ResourceStatus = "UPDATE_COMPLETE" })), page(""))

	synctest.Test(t, func(t *testing.T) {
		rec := &toolkittest.Recorder{}
		m := NewMonitor(cfn, iohelper.New(rec, iohost.ActionDeploy), MonitorOptions{StackARN: "arn:aws:cloudformation:us-east-1:123456789012:stack/StackName/guid", Since: t100, ResourcesTotal: 9, IsStackUpdate: true})
		if err := m.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(DefaultPollingInterval)
		synctest.Wait()
		if _, err := m.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}

		start, _ := iohost.ToolkitI5501.Data(rec.WithCode("CDK_TOOLKIT_I5501")[0])
		if start.StackName != "StackName" || start.ResourcesTotal != 10 || !start.IsStackUpdate || start.Deployment == "" {
			t.Errorf("I5501 payload = %+v", start)
		}
		if got := rec.WithCode("CDK_TOOLKIT_I5501")[0].Text; got != "Deploying StackName" {
			t.Errorf("I5501 text = %q", got)
		}
		stop := rec.WithCode("CDK_TOOLKIT_I5503")[0]
		if end, _ := iohost.ToolkitI5503.Data(stop); end.Deployment != start.Deployment || stop.Text != "Completed StackName" {
			t.Errorf("I5503 = %q, %+v; want the same deployment as I5501", stop.Text, end)
		}
		a := activities(rec)
		if len(a) != 1 || a[0].Deployment != start.Deployment || a[0].Progress != (iohost.StackProgress{Total: 10, Completed: 1, Formatted: "1/10"}) {
			t.Fatalf("activities = %+v", a)
		}
		wantText := "StackName | 1/10 | " + time.UnixMilli(t0+101000).Local().Format("15:04:05") + " | UPDATE_COMPLETE | AWS::Resource::Type | testLogicalId Test Error"
		if got := rec.WithCode("CDK_TOOLKIT_I5502")[0].Text; got != wantText {
			t.Errorf("I5502 text = %q, want %q", got, wantText)
		}
	})
}

func TestFormatActivityWithMetadata(t *testing.T) {
	a := iohost.StackActivity{
		Event:    types.StackEvent{StackName: aws.String("S"), LogicalResourceId: aws.String("Bucket83908E77"), ResourceType: aws.String("AWS::S3::Bucket"), ResourceStatus: "CREATE_FAILED", ResourceStatusReason: aws.String("boom")},
		Metadata: &cloudassembly.ResourceMetadata{ConstructPath: "MyBucket", Entry: cloudassembly.MetadataEntry{Trace: []string{"at a", "at b"}}},
		Progress: iohost.StackProgress{Formatted: "  0"},
	}
	want := "S |   0 |  | CREATE_FAILED | AWS::S3::Bucket | MyBucket (Bucket83908E77) boom\n\tat a\n\t\\_ at b"
	if got := formatActivity(a); got != want {
		t.Errorf("formatActivity() = %q, want %q", got, want)
	}
}

// hookEvent is event 101, a failed Guard hook on NonCompliantBucket, invoked as id; an empty id leaves the invocation out.
func hookEvent(id, status, reason string) ev {
	e := event(101)
	e.StackName, e.LogicalResourceId, e.ResourceType, e.ResourceStatus = "TestStack", "NonCompliantBucket", "AWS::S3::Bucket", "UPDATE_IN_PROGRESS"
	e.HookStatus, e.HookType, e.HookInvocationId, e.HookStatusReason = status, "Private::Guard::TestHook", id, reason
	return e
}

func hookResult(body string) string {
	return `<GetHookResultResponse><GetHookResultResult>` + body + `</GetHookResultResult></GetHookResultResponse>`
}

func TestMonitorHookResults(t *testing.T) {
	const original = "Template failed validation, the following rule(s) failed: AWS_S3_Bucket_AccessControl."
	tests := []struct {
		name       string
		event      ev
		result     string // the GetHookResult response, or "" when it isn't expected
		resultErr  string
		wantReason string
		wantWarn   string
	}{
		{
			name:  "Guard hook annotations replace the reason",
			event: hookEvent("6dbedd85", "HOOK_COMPLETE_FAILED", original),
			result: hookResult(`<Status>HOOK_COMPLETE_FAILED</Status><HookStatusReason>` + original + `</HookStatusReason><Annotations><member><AnnotationName>AWS_S3_Bucket_AccessControl</AnnotationName><Status>FAILED</Status>` +
				`<StatusMessage>Check was not compliant as property [/Resources/NonCompliantBucket/Properties/AccessControl[L:0,C:91]] existed.</StatusMessage><RemediationMessage>
            AccessControl is deprecated
        </RemediationMessage></member></Annotations>`),
			wantReason: "NonCompliant Rules:\n\n[AWS_S3_Bucket_AccessControl]\n• Check was not compliant as property [/Resources/NonCompliantBucket/Properties/AccessControl[L:0,C:91]] existed.\nRemediation: AccessControl is deprecated",
		},
		{
			name:       "a failed fetch keeps the reason, with a warning",
			event:      hookEvent("failing-invocation-id", "HOOK_COMPLETE_FAILED", original),
			resultErr:  apiError("AccessDenied", "User: arn:aws:iam::123456789012:role/test is not authorized to perform: cloudformation:GetHookResult"),
			wantReason: original,
			wantWarn:   "Could not fetch extra detail for Hook invocation failing-invocation-id (User: arn:aws:iam::123456789012:role/test is not authorized to perform: cloudformation:GetHookResult). Run again with -v to see the full error.",
		},
		{
			name:       "no invocation ID, no fetch",
			event:      hookEvent("", "HOOK_COMPLETE_FAILED", "Template failed validation."),
			wantReason: "Template failed validation.",
		},
		{
			name:       "a result without details keeps the reason",
			event:      hookEvent("empty-annotations-id", "HOOK_COMPLETE_FAILED", "Template failed validation."),
			result:     hookResult(`<Status>HOOK_COMPLETE_FAILED</Status><Annotations></Annotations>`),
			wantReason: "Template failed validation.",
		},
		{
			name:       "a Lambda hook's own reason replaces the event's",
			event:      hookEvent("00000000", "HOOK_COMPLETE_FAILED", "Hook failed with message: see hook results for details"),
			result:     hookResult(`<Status>HOOK_COMPLETE_FAILED</Status><HookStatusReason>Some detailed reason returned by the Lambda Hook</HookStatusReason><Annotations></Annotations>`),
			wantReason: "Some detailed reason returned by the Lambda Hook",
		},
		// G.4-D4: only failed hooks are fetched.
		{
			name:       "a hook that passed isn't fetched",
			event:      hookEvent("passed-id", "HOOK_COMPLETE_SUCCEEDED", "Hook succeeded."),
			wantReason: "Hook succeeded.",
		},
		{
			name:       "a hook in progress isn't fetched",
			event:      hookEvent("running-id", "HOOK_IN_PROGRESS", ""),
			wantReason: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, cfn := newFake(t)
			f.On("DescribeStackEvents", page("", tt.event), page(""))
			switch {
			case tt.result != "":
				f.On("GetHookResult", tt.result)
			case tt.resultErr != "":
				f.OnError("GetHookResult", http.StatusBadRequest, tt.resultErr)
			}

			_, rec := monitorOnce(t, cfn)
			calls := f.CallsTo("GetHookResult")
			if fetched := tt.result != "" || tt.resultErr != ""; fetched != (len(calls) == 1) || len(calls) > 1 {
				t.Errorf("GetHookResult called %d times, want fetched = %v", len(calls), fetched)
			} else if fetched {
				awsfake.WantParams(t, calls[0], map[string]string{"HookResultId": tt.event.HookInvocationId})
			}
			a := activities(rec)
			if len(a) != 1 || aws.ToString(a[0].Event.HookStatusReason) != tt.wantReason {
				t.Fatalf("activities = %+v, want one with HookStatusReason %q", a, tt.wantReason)
			}
			want := []string{"I5501", "I5502:101", "I5503"}
			if tt.wantWarn != "" {
				want = []string{"I5501", "warn: " + tt.wantWarn, "I5502:101", "I5503"}
			}
			wantSent(t, rec, want...)
		})
	}
}

func TestMonitorHookResultCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		rec := &toolkittest.Recorder{}
		cfn := &cancellingCFN{cancel: cancel}
		_, ok, err := HookResultDetails(ctx, cfn, iohelper.New(rec, iohost.ActionDeploy), "id")
		if !errors.Is(err, context.Canceled) || ok {
			t.Errorf("HookResultDetails() = %v, %v; want the context's error", ok, err)
		}
		if n := len(rec.Messages()); n != 0 {
			t.Errorf("sent %d messages, want no warning", n)
		}
	})
}

// cancellingCFN cancels the context, and fails, when asked for a hook result.
type cancellingCFN struct {
	CloudFormation
	cancel context.CancelFunc
}

func (c *cancellingCFN) GetHookResult(ctx context.Context, in *cloudformation.GetHookResultInput, opts ...func(*cloudformation.Options)) (*cloudformation.GetHookResultOutput, error) {
	c.cancel()
	return nil, ctx.Err()
}
