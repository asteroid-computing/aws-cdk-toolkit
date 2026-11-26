// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package stackevents

import (
	"encoding/xml"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
)

// t0 is the time of upstream's event 0, in milliseconds; upstream's monitor tests start paying attention at event 100.
const t0 = 1597837230504

var t100 = time.UnixMilli(t0 + 100*1000)

// ev is a stack event as DescribeStackEvents lists it.
type ev struct {
	XMLName              xml.Name `xml:"member"`
	EventId              string   `xml:",omitempty"`
	StackId              string   `xml:",omitempty"`
	StackName            string   `xml:",omitempty"`
	LogicalResourceId    string   `xml:",omitempty"`
	PhysicalResourceId   string   `xml:",omitempty"`
	ResourceType         string   `xml:",omitempty"`
	ResourceStatus       string   `xml:",omitempty"`
	ResourceStatusReason string   `xml:",omitempty"`
	HookStatus           string   `xml:",omitempty"`
	HookType             string   `xml:",omitempty"`
	HookInvocationId     string   `xml:",omitempty"`
	HookStatusReason     string   `xml:",omitempty"`
	OperationId          string   `xml:",omitempty"`
	Timestamp            string   `xml:",omitempty"`
}

// at returns t as CloudFormation writes a timestamp.
func at(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

// event is upstream's event(nr): event nr of StackName, nr seconds after t0.
func event(nr int) ev {
	return ev{EventId: strconv.Itoa(nr), StackId: "StackId", StackName: "StackName", Timestamp: at(time.UnixMilli(t0 + int64(nr)*1000))}
}

// errorEvent is upstream's errorEvent(nr): event nr, a failed update of testLogicalId, changed by edit.
func errorEvent(nr int, edit func(*ev)) ev {
	e := event(nr)
	e.ResourceStatus = "UPDATE_FAILED"
	e.ResourceType = "AWS::Resource::Type"
	e.ResourceStatusReason = "Test Error"
	e.LogicalResourceId = "testLogicalId"
	e.PhysicalResourceId = "testPhysicalResourceId"
	if edit != nil {
		edit(&e)
	}
	return e
}

// page is a DescribeStackEvents response listing events, with a next token unless token is empty.
func page(token string, events ...ev) string {
	b := `<DescribeStackEventsResponse><DescribeStackEventsResult><StackEvents>`
	for _, e := range events {
		b += awsfake.XMLBody(e)
	}
	b += `</StackEvents>`
	if token != "" {
		b += `<NextToken>` + token + `</NextToken>`
	}
	return b + `</DescribeStackEventsResult></DescribeStackEventsResponse>`
}

func apiError(code, msg string) string {
	return `<ErrorResponse><Error><Type>Sender</Type><Code>` + code + `</Code><Message>` + msg + `</Message></Error><RequestId>1</RequestId></ErrorResponse>`
}

// newFake returns a fake and a client for it.
// Tests that run in a synctest bubble start the fake outside it, and the client keeps no idle connections, whose goroutines would never be durably blocked.
func newFake(t *testing.T) (*awsfake.Server, *cloudformation.Client) {
	t.Helper()
	f := awsfake.New(t)
	cfg := f.ConfigFor("us-east-1")
	cfg.HTTPClient = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	return f, cloudformation.NewFromConfig(cfg)
}

func eventIDs(events []ResourceEvent) []string {
	var ids []string
	for _, e := range events {
		ids = append(ids, aws.ToString(e.Event.EventId))
	}
	return ids
}

func TestPollReadsAllPages(t *testing.T) {
	f, cfn := newFake(t)
	f.On("DescribeStackEvents", page("token", event(101)), page("", event(102)))

	events, err := NewPoller(cfn, "stack", SinceTime(t100)).Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := eventIDs(events); !slices.Equal(got, []string{"101", "102"}) {
		t.Errorf("events = %v, want [101 102]", got)
	}
	calls := f.CallsTo("DescribeStackEvents")
	if len(calls) != 2 {
		t.Fatalf("DescribeStackEvents called %d times, want 2", len(calls))
	}
	awsfake.WantParams(t, calls[1], map[string]string{"StackName": "stack", "NextToken": "token"})
}

func TestPollStopsAtOldEvents(t *testing.T) {
	f, cfn := newFake(t)
	f.On("DescribeStackEvents", page("token", event(99)))

	events, err := NewPoller(cfn, "stack", SinceTime(t100)).Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 {
		t.Errorf("events = %v, want none", eventIDs(events))
	}
	if n := len(f.CallsTo("DescribeStackEvents")); n != 1 {
		t.Errorf("DescribeStackEvents called %d times, want 1", n)
	}
}

func TestPollSinceTimeComparesMilliseconds(t *testing.T) {
	f, cfn := newFake(t)
	f.On("DescribeStackEvents", page("", event(100)))

	// CloudFormation's timestamps have milliseconds, so an event in the same millisecond as the start counts.
	events, err := NewPoller(cfn, "stack", SinceTime(t100.Add(500*time.Microsecond))).Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := eventIDs(events); !slices.Equal(got, []string{"100"}) {
		t.Errorf("events = %v, want [100]", got)
	}
}

func TestPollStackDoesNotExist(t *testing.T) {
	for _, name := range []string{"arn:aws:cloudformation:us-east-1:123456789012:stack/my-stack/some-guid", "my-stack"} {
		t.Run(name, func(t *testing.T) {
			f, cfn := newFake(t)
			f.OnError("DescribeStackEvents", http.StatusBadRequest, apiError("ValidationError", "Stack ["+name+"] does not exist"))

			events, err := NewPoller(cfn, name, SinceTime(t100)).Poll(t.Context())
			if err != nil || len(events) != 0 {
				t.Errorf("Poll() = %v, %v; want no events and no error", eventIDs(events), err)
			}
		})
	}
}

func TestPollOtherValidationError(t *testing.T) {
	f, cfn := newFake(t)
	f.OnError("DescribeStackEvents", http.StatusBadRequest, apiError("ValidationError", "Something else went wrong"))

	_, err := NewPoller(cfn, "arn:aws:cloudformation:us-east-1:123456789012:stack/my-stack/some-guid", SinceTime(t100)).Poll(t.Context())
	if e, ok := errors.AsType[smithy.APIError](err); !ok || e.ErrorMessage() != "Something else went wrong" {
		t.Errorf("Poll() error = %v, want the ValidationError", err)
	}
}

func TestPollDeleteFailures(t *testing.T) {
	f, cfn := newFake(t)
	f.On("DescribeStackEvents", page("",
		ev{EventId: "event-3", StackId: "stack-id", StackName: "stack", LogicalResourceId: "MyBucket", PhysicalResourceId: "my-bucket-12345", ResourceType: "AWS::S3::Bucket", ResourceStatus: "DELETE_FAILED", ResourceStatusReason: "The bucket is not empty", Timestamp: at(t100.Add(3 * time.Second))},
		ev{EventId: "event-2", StackId: "stack-id", StackName: "stack", LogicalResourceId: "MyFunction", ResourceType: "AWS::Lambda::Function", ResourceStatus: "DELETE_COMPLETE", Timestamp: at(t100.Add(2 * time.Second))},
		ev{EventId: "event-1", StackId: "stack-id", StackName: "stack", LogicalResourceId: "MyTable", PhysicalResourceId: "my-table", ResourceType: "AWS::DynamoDB::Table", ResourceStatus: "DELETE_FAILED", ResourceStatusReason: "Table has deletion protection enabled", Timestamp: at(t100.Add(time.Second))},
		ev{EventId: "event-0", StackId: "stack-id", StackName: "stack", LogicalResourceId: "NestedStack", ResourceType: "AWS::CloudFormation::Stack", ResourceStatus: "DELETE_FAILED", ResourceStatusReason: "Nested stack failed", Timestamp: at(t100.Add(500 * time.Millisecond))},
	))

	p := NewPoller(cfn, "stack-id", SinceTime(t100))
	if _, err := p.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := []DeleteFailure{
		{LogicalResourceID: "MyTable", PhysicalResourceID: "my-table", ResourceType: "AWS::DynamoDB::Table", Reason: "Table has deletion protection enabled"},
		{LogicalResourceID: "MyBucket", PhysicalResourceID: "my-bucket-12345", ResourceType: "AWS::S3::Bucket", Reason: "The bucket is not empty"},
	}
	if got := p.DeleteFailures(); !reflect.DeepEqual(got, want) {
		t.Errorf("DeleteFailures() = %+v, want %+v", got, want)
	}
}

func TestPollStabilizingResources(t *testing.T) {
	f, cfn := newFake(t)
	f.On("DescribeStackEvents", page("",
		ev{EventId: "3", StackId: "stack-id", LogicalResourceId: "Meta", ResourceType: "AWS::CDK::Metadata", ResourceStatus: "CREATE_COMPLETE", ResourceStatusReason: "settling", Timestamp: at(t100.Add(3 * time.Second))},
		ev{EventId: "2", StackId: "stack-id", LogicalResourceId: "Fn", ResourceType: "AWS::Lambda::Function", ResourceStatus: "CREATE_COMPLETE", Timestamp: at(t100.Add(2 * time.Second))},
		ev{EventId: "1", StackId: "stack-id", LogicalResourceId: "Service", ResourceType: "AWS::ECS::Service", ResourceStatus: "CREATE_COMPLETE", ResourceStatusReason: "Resource is stabilizing", Timestamp: at(t100.Add(time.Second))},
	))

	p := NewPoller(cfn, "stack-id", SinceTime(t100))
	if _, err := p.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := []StabilizingResource{{LogicalResourceID: "Service", ResourceType: "AWS::ECS::Service", Reason: "Resource is stabilizing"}}
	if got := p.StabilizingResources(); !reflect.DeepEqual(got, want) {
		t.Errorf("StabilizingResources() = %+v, want %+v", got, want)
	}
}

func TestPollSkippedResources(t *testing.T) {
	t.Run("collects resources skipped during an update rollback", func(t *testing.T) {
		f, cfn := newFake(t)
		f.On("DescribeStackEvents", page("",
			ev{EventId: "event-2", StackId: "stack-id", StackName: "stack", LogicalResourceId: "MyBucket", ResourceType: "AWS::S3::Bucket", ResourceStatus: "UPDATE_COMPLETE", ResourceStatusReason: "Resource skipped during UpdateRollback", Timestamp: at(t100.Add(2 * time.Second))},
			ev{EventId: "event-1", StackId: "stack-id", StackName: "stack", LogicalResourceId: "MyTable", ResourceType: "AWS::DynamoDB::Table", ResourceStatus: "UPDATE_COMPLETE", Timestamp: at(t100.Add(time.Second))},
		))
		p := NewPoller(cfn, "stack-id", SinceTime(t100))
		if _, err := p.Poll(t.Context()); err != nil {
			t.Fatal(err)
		}
		// Only the resource that carries the skip reason, not every UPDATE_COMPLETE.
		want := []SkippedResource{{LogicalResourceID: "MyBucket", ResourceType: "AWS::S3::Bucket"}}
		if got := p.SkippedResources(); !reflect.DeepEqual(got, want) {
			t.Errorf("SkippedResources() = %+v, want %+v", got, want)
		}
	})
	t.Run("does not collect skipped resources for unrelated status reasons", func(t *testing.T) {
		f, cfn := newFake(t)
		f.On("DescribeStackEvents", page("",
			ev{EventId: "event-1", StackId: "stack-id", StackName: "stack", LogicalResourceId: "MyBucket", ResourceType: "AWS::S3::Bucket", ResourceStatus: "UPDATE_FAILED", ResourceStatusReason: "Resource skipped during UpdateRollback", Timestamp: at(t100.Add(time.Second))},
		))
		p := NewPoller(cfn, "stack-id", SinceTime(t100))
		if _, err := p.Poll(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := p.SkippedResources(); len(got) != 0 {
			t.Errorf("SkippedResources() = %+v, want none", got)
		}
	})
}

func TestPollLaterPollsReadBackToSeenEvents(t *testing.T) {
	f, cfn := newFake(t)
	f.On("DescribeStackEvents", page("", event(101)), page("token", event(103), event(102), event(101)))

	p := NewPoller(cfn, "stack", SinceTime(t100))
	if _, err := p.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	events, err := p.Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := eventIDs(events); !slices.Equal(got, []string{"102", "103"}) {
		t.Errorf("second poll = %v, want [102 103]", got)
	}
	if n := len(f.CallsTo("DescribeStackEvents")); n != 2 {
		t.Errorf("DescribeStackEvents called %d times, want 2: the second poll stops at event 101", n)
	}
}

// A failed page doesn't lose the events read before it (G.4-D6).
func TestPollFailureKeepsEventsRead(t *testing.T) {
	f, cfn := newFake(t)
	f.On("DescribeStackEvents", page("token", errorEvent(102, nil)))
	f.Then("DescribeStackEvents", http.StatusBadRequest, apiError("Throttling", "Rate exceeded"))
	f.Then("DescribeStackEvents", http.StatusOK, page("", event(103), errorEvent(102, nil)))

	p := NewPoller(cfn, "stack", SinceTime(t100))
	events, err := p.Poll(t.Context())
	if e, ok := errors.AsType[smithy.APIError](err); !ok || e.ErrorCode() != "Throttling" {
		t.Fatalf("Poll() error = %v, want Throttling", err)
	}
	if got := eventIDs(events); !slices.Equal(got, []string{"102"}) {
		t.Errorf("failed poll = %v, want [102]", got)
	}
	if got := p.Errors().Messages(); !slices.Equal(got, []string{"Test Error"}) {
		t.Errorf("errors = %v, want [Test Error]", got)
	}

	events, err = p.Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := eventIDs(events); !slices.Equal(got, []string{"103"}) {
		t.Errorf("next poll = %v, want [103]", got)
	}
}

// A nested stack's failed poll doesn't lose its parent's events (G.4-D6).
func TestPollNestedFailureKeepsParentEvents(t *testing.T) {
	f, cfn := newFake(t)
	f.On("DescribeStackEvents", page("", errorEvent(100, func(e *ev) {
		e.LogicalResourceId, e.PhysicalResourceId, e.ResourceType, e.ResourceStatus = "Nested", "nested-arn", "AWS::CloudFormation::Stack", "UPDATE_IN_PROGRESS"
	})))
	f.Then("DescribeStackEvents", http.StatusBadRequest, apiError("Throttling", "Rate exceeded"))

	events, err := NewPoller(cfn, "StackName", SinceTime(t100)).Poll(t.Context())
	if err == nil {
		t.Fatal("Poll() succeeded, want the nested stack's error")
	}
	if got := eventIDs(events); !slices.Equal(got, []string{"100"}) {
		t.Errorf("events = %v, want [100]", got)
	}
	awsfake.WantParams(t, f.CallsTo("DescribeStackEvents")[1], map[string]string{"StackName": "nested-arn"})
}

func TestPollNestedStacks(t *testing.T) {
	nestedStart := func(nr int, status string) ev {
		return errorEvent(nr, func(e *ev) {
			e.LogicalResourceId, e.PhysicalResourceId, e.ResourceType, e.ResourceStatus, e.ResourceStatusReason = "Nested", "nested-arn", "AWS::CloudFormation::Stack", status, ""
		})
	}
	nestedRoot := func(nr int, status string) ev {
		e := event(nr)
		e.StackId, e.StackName, e.LogicalResourceId, e.PhysicalResourceId, e.ResourceType, e.ResourceStatus = "nested-arn", "Nested", "Nested", "nested-arn", "AWS::CloudFormation::Stack", status
		return e
	}
	f, cfn := newFake(t)
	f.On("DescribeStackEvents",
		page("", nestedStart(101, "UPDATE_IN_PROGRESS")),
		page("", errorEvent(102, func(e *ev) {
			e.StackId, e.LogicalResourceId, e.ResourceStatusReason = "nested-arn", "Inner", "inner failure"
		}), nestedRoot(101, "UPDATE_IN_PROGRESS"), event(99)),
		page("", nestedStart(101, "UPDATE_IN_PROGRESS")),
		page("", nestedRoot(103, "UPDATE_COMPLETE")),
		page("", nestedStart(101, "UPDATE_IN_PROGRESS")),
	)

	p := NewPoller(cfn, "StackName", SinceTime(t100))
	events, err := p.Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := eventIDs(events); !slices.Equal(got, []string{"101", "101", "102"}) {
		t.Errorf("first poll = %v, want [101 101 102]", got)
	}
	if got := events[2].ParentStackLogicalIDs; !slices.Equal(got, []string{"Nested"}) {
		t.Errorf("nested event's parents = %v, want [Nested]", got)
	}
	errs := p.Errors().All()
	if len(errs) != 1 || errs[0].Message != "inner failure" || !slices.Equal(errs[0].ParentStackLogicalIDs, []string{"Nested"}) {
		t.Errorf("errors = %+v, want the inner failure, in Nested", errs)
	}

	// The second poll finds the nested stack complete, so the third no longer polls it.
	if _, err := p.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	var stacks []string
	for _, c := range f.CallsTo("DescribeStackEvents") {
		stacks = append(stacks, c.Params.Get("StackName"))
	}
	if want := []string{"StackName", "nested-arn", "StackName", "nested-arn", "StackName"}; !slices.Equal(stacks, want) {
		t.Errorf("stacks polled = %v, want %v", stacks, want)
	}
}

func TestMostRecentDeploymentAttempt(t *testing.T) {
	type op struct{ id, status string }
	tests := []struct {
		name string
		ops  []op
		want []Decision
	}{
		{
			name: "spans a rollback and the create it rolled back, then stops at a third operation",
			ops:  []op{{"B", "ROLLBACK_COMPLETE"}, {"B", "DELETE_COMPLETE"}, {"B", "ROLLBACK_IN_PROGRESS"}, {"A", "CREATE_FAILED"}, {"A", "CREATE_IN_PROGRESS"}, {"C", "UPDATE_COMPLETE"}},
			want: []Decision{Continue, Continue, Continue, Continue, Continue, StopExcluding},
		},
		{
			name: "stops at the first operation boundary when the newest operation is not a rollback",
			ops:  []op{{"Y", "UPDATE_FAILED"}, {"Y", "UPDATE_IN_PROGRESS"}, {"X", "UPDATE_FAILED"}},
			want: []Decision{Continue, Continue, StopExcluding},
		},
		{
			name: "stops at an operation boundary even when events have no OperationId",
			ops:  []op{{"", "ROLLBACK_COMPLETE"}, {"", "DELETE_COMPLETE"}, {"A", "CREATE_FAILED"}, {"B", "UPDATE_COMPLETE"}},
			want: []Decision{Continue, Continue, Continue, StopExcluding},
		},
		{
			name: "never stops within a single operation",
			ops:  []op{{"A", "ROLLBACK_COMPLETE"}, {"A", "CREATE_FAILED"}, {"A", "CREATE_IN_PROGRESS"}, {"A", "CREATE_IN_PROGRESS"}},
			want: []Decision{Continue, Continue, Continue, Continue},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			decide := MostRecentDeploymentAttempt()
			var got []Decision
			for _, o := range tt.ops {
				e := types.StackEvent{ResourceStatus: types.ResourceStatus(o.status)}
				if o.id != "" {
					e.OperationId = aws.String(o.id)
				}
				got = append(got, decide(ResourceEvent{Event: e}))
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("decisions = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestMostRecentOperation(t *testing.T) {
	decide := MostRecentOperation()
	var got []Decision
	for _, id := range []string{"A", "A", "B"} {
		got = append(got, decide(ResourceEvent{Event: types.StackEvent{OperationId: aws.String(id)}}))
	}
	if want := []Decision{Continue, Continue, StopExcluding}; !slices.Equal(got, want) {
		t.Errorf("decisions = %v, want %v", got, want)
	}
}

func TestSinceStackStatus(t *testing.T) {
	decide := SinceStackStatus("ROLLBACK_IN_PROGRESS", "UPDATE_ROLLBACK_IN_PROGRESS")
	tests := []struct {
		root   bool
		status string
		want   Decision
	}{
		{true, "UPDATE_ROLLBACK_COMPLETE", Continue},
		{false, "UPDATE_ROLLBACK_IN_PROGRESS", Continue},
		{true, "UPDATE_ROLLBACK_IN_PROGRESS", StopIncluding},
	}
	for _, tt := range tests {
		if got := decide(ResourceEvent{Event: types.StackEvent{ResourceStatus: types.ResourceStatus(tt.status)}, IsRootStackEvent: tt.root}); got != tt.want {
			t.Errorf("root %v, %s: decision = %v, want %v", tt.root, tt.status, got, tt.want)
		}
	}
}

func TestStackName(t *testing.T) {
	tests := map[string]string{
		"my-stack": "my-stack",
		"arn:aws:cloudformation:us-east-1:123456789012:stack/my-stack/guid": "my-stack",
		"arn:aws:cloudformation:us-east-1:123456789012:stack/my-stack":      "",
		"arn:nothing": "arn:nothin",
	}
	for in, want := range tests {
		if got := stackName(in); got != want {
			t.Errorf("stackName(%q) = %q, want %q", in, got, want)
		}
	}
}
