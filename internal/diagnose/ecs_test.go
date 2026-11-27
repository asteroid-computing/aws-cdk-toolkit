// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package diagnose

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// The ECS tests from upstream's resource-investigation.test.ts, then tests of the fixes.
// The stopped tasks upstream's tests describe have no group; here they are the service's, since only a service's own tasks are shown.

func ecsServiceError(physicalID string) resourceError {
	return resourceError{
		StackARN:     "arn:aws:cloudformation:us-east-1:123456789012:stack/MyStack/abc",
		LogicalID:    "Service",
		ResourceType: "AWS::ECS::Service",
		PhysicalID:   physicalID,
		Message:      "Service did not stabilize",
	}
}

// service is a DescribeServices response with my-service of the task definition my-task:5, with the events' messages.
func service(events ...string) string {
	evs := []any{}
	for _, e := range events {
		evs = append(evs, map[string]any{"message": e})
	}
	return jsonBody(map[string]any{"services": []any{map[string]any{"serviceName": "my-service", "taskDefinition": "arn:aws:ecs:us-east-1:123456789012:task-definition/my-task:5", "events": evs}}})
}

// awsLogsTaskDefinition is a DescribeTaskDefinition response whose one container, app, logs to /ecs/my-task with options.
func awsLogsTaskDefinition(options map[string]string) string {
	opts := map[string]string{"awslogs-group": "/ecs/my-task"}
	for k, v := range options {
		opts[k] = v
	}
	return jsonBody(map[string]any{"taskDefinition": map[string]any{"containerDefinitions": []any{map[string]any{"name": "app", "image": "app:latest", "logConfiguration": map[string]any{"logDriver": "awslogs", "options": opts}}}}})
}

func TestECSWithoutPhysicalID(t *testing.T) {
	_, x, _ := newInvestigator(t)
	got, err := x.resource(t.Context(), ecsServiceError(""), false)
	if err != nil || got != nil {
		t.Errorf("resource = %+v, %v, want nothing", got, err)
	}
}

func TestECSServiceNotFound(t *testing.T) {
	_, x, _ := newInvestigator(t)
	got, err := x.resource(t.Context(), ecsServiceError("my-cluster/my-service"), false)
	if err != nil || got != nil {
		t.Errorf("resource = %+v, %v, want nothing", got, err)
	}
}

func TestECSServiceGoneWithRollback(t *testing.T) {
	_, x, _ := newInvestigator(t)
	got, err := x.resource(t.Context(), ecsServiceError("my-cluster/my-service"), true)
	if err != nil {
		t.Fatal(err)
	}
	c := source(got, "ECS Service")
	if c == nil || !strings.Contains(strings.Join(c.Messages, "\n"), "--no-rollback") {
		t.Errorf("contexts = %+v, want the ECS Service context suggesting --no-rollback", got)
	}
}

func TestECSServiceGoneWithoutRollback(t *testing.T) {
	_, x, _ := newInvestigator(t)
	if got, err := x.resource(t.Context(), ecsServiceError("my-cluster/my-service"), false); err != nil || got != nil {
		t.Errorf("resource = %+v, %v, want nothing when rollback was disabled", got, err)
	}
}

func TestUninvestigatedType(t *testing.T) {
	f, x, _ := newInvestigator(t)
	e := ecsServiceError("foo")
	e.ResourceType = "AWS::S3::Bucket"
	if got, err := x.resource(t.Context(), e, true); err != nil || got != nil {
		t.Errorf("resource = %+v, %v, want nothing", got, err)
	}
	if got := f.Calls(); len(got) != 0 {
		t.Errorf("calls = %+v, want none", got)
	}
}

func TestECSStoppedTaskDetails(t *testing.T) {
	f, x, _ := newInvestigator(t)
	f.On("DescribeServices", service())
	f.On("ListTasks", `{"taskArns": ["arn:aws:ecs:us-east-1:123456789012:task/my-cluster/abc12345aaaabbbbcccc1111deadbeef"]}`)
	f.On("DescribeTasks", jsonBody(map[string]any{"tasks": []any{map[string]any{
		"taskArn":       "arn:aws:ecs:us-east-1:123456789012:task/my-cluster/abc12345aaaabbbbcccc1111deadbeef",
		"group":         "service:my-service",
		"stoppedReason": "Essential container exited",
		"containers":    []any{map[string]any{"name": "app", "reason": "CannotPullContainerError: image not found", "exitCode": 1}},
	}}}))
	got, err := x.resource(t.Context(), ecsServiceError("arn:aws:ecs:us-east-1:123456789012:service/my-cluster/my-service"), false)
	if err != nil {
		t.Fatal(err)
	}
	wantJSONParams(t, f.CallsTo("DescribeTasks")[0], map[string]any{"cluster": "my-cluster", "tasks": []any{"abc12345aaaabbbbcccc1111deadbeef"}})
	c := source(got, "ECS Stopped Tasks")
	wantMessages(t, c, "Task stopped: Essential container exited", `Container "app": CannotPullContainerError: image not found`, `Container "app" exited with code 1`)
	if !strings.Contains(c.Link, "clusters/my-cluster/services/my-service") || c.LinkLabel != "Tasks" {
		t.Errorf("link = %q %q, want the service's tasks", c.LinkLabel, c.Link)
	}
}

func TestECSStoppedTasksOfTheService(t *testing.T) {
	f, x, _ := newInvestigator(t)
	f.On("DescribeServices", service())
	f.On("ListTasks", `{"taskArns": ["arn:aws:ecs:us-east-1:123456789012:task/my-cluster/ffffffff99998888"]}`)
	f.On("DescribeTasks", jsonBody(map[string]any{"tasks": []any{map[string]any{"taskArn": "arn:aws:ecs:us-east-1:123456789012:task/my-cluster/ffffffff99998888", "group": "service:my-service", "stoppedReason": "Essential container exited"}}}))
	if _, err := x.resource(t.Context(), ecsServiceError("my-cluster/my-service"), false); err != nil {
		t.Fatal(err)
	}
	wantJSONParams(t, f.CallsTo("ListTasks")[0], map[string]any{"cluster": "my-cluster", "serviceName": "my-service", "desiredStatus": "STOPPED"})
	wantJSONParams(t, f.CallsTo("DescribeTasks")[0], map[string]any{"cluster": "my-cluster", "tasks": []any{"ffffffff99998888"}})
}

func TestECSClusterFallback(t *testing.T) {
	f, x, _ := newInvestigator(t)
	f.On("DescribeServices", service())
	f.On("ListTasks", `{"taskArns": []}`, `{"taskArns": ["arn:aws:ecs:us-east-1:123456789012:task/my-cluster/clusterwidetask01"]}`)
	f.On("DescribeTasks", jsonBody(map[string]any{"tasks": []any{map[string]any{"taskArn": "arn:aws:ecs:us-east-1:123456789012:task/my-cluster/clusterwidetask01", "group": "service:my-service", "stoppedReason": "Essential container exited"}}}))
	got, err := x.resource(t.Context(), ecsServiceError("my-cluster/my-service"), false)
	if err != nil {
		t.Fatal(err)
	}
	calls := f.CallsTo("ListTasks")
	if len(calls) != 2 {
		t.Fatalf("ListTasks called %d times, want the service's listing, then the cluster's", len(calls))
	}
	wantJSONParams(t, calls[0], map[string]any{"cluster": "my-cluster", "serviceName": "my-service", "desiredStatus": "STOPPED"})
	if p := params(t, calls[1]); p["serviceName"] != nil || p["desiredStatus"] != "STOPPED" {
		t.Errorf("second ListTasks = %v, want the cluster's stopped tasks", p)
	}
	wantJSONParams(t, f.CallsTo("DescribeTasks")[0], map[string]any{"cluster": "my-cluster", "tasks": []any{"clusterwidetask01"}})
	if source(got, "ECS Stopped Tasks") == nil {
		t.Errorf("contexts = %+v, want ECS Stopped Tasks", got)
	}
}

func TestECSServiceEventFallback(t *testing.T) {
	f, x, _ := newInvestigator(t)
	f.On("DescribeServices", service("(service my-service) deployment failed: tasks failed to start."))
	got, err := x.resource(t.Context(), ecsServiceError("my-cluster/my-service"), false)
	if err != nil {
		t.Fatal(err)
	}
	wantMessages(t, source(got, "ECS Stopped Tasks"), "(service my-service) deployment failed: tasks failed to start.")
	if calls := f.CallsTo("DescribeTasks"); len(calls) != 0 {
		t.Errorf("DescribeTasks called %d times, want none without task IDs", len(calls))
	}
}

func TestECSNoLogConfiguration(t *testing.T) {
	f, x, _ := newInvestigator(t)
	f.On("DescribeServices", service())
	f.On("DescribeTaskDefinition", `{"taskDefinition": {"containerDefinitions": [{"name": "app", "image": "public.ecr.aws/example/app:latest"}]}}`)
	got, err := x.resource(t.Context(), ecsServiceError("my-cluster/my-service"), false)
	if err != nil {
		t.Fatal(err)
	}
	if c := source(got, "CloudWatch Logs"); c == nil || !strings.HasPrefix(c.Messages[0], "No CloudWatch Logs configuration") {
		t.Errorf("contexts = %+v, want the no-log-configuration message", got)
	}
}

func TestECSLogsCapped(t *testing.T) {
	f, x, _ := newInvestigator(t)
	f.On("DescribeServices", service())
	f.On("DescribeTaskDefinition", awsLogsTaskDefinition(nil))
	var lines []string
	for i := range 75 {
		lines = append(lines, fmt.Sprint("line ", i))
	}
	f.On("FilterLogEvents", jsonBody(events("", lines...)))
	got, err := x.resource(t.Context(), ecsServiceError("my-cluster/my-service"), false)
	if err != nil {
		t.Fatal(err)
	}
	c := sourcePrefix(got, "CloudWatch Logs:")
	if c == nil || len(c.Messages) != 51 || c.Messages[0] != "... (25 earlier lines omitted)" || c.Messages[1] != "line 25" || c.Messages[50] != "line 74" {
		t.Errorf("contexts = %+v, want the last 50 lines after the omission line", got)
	}
}

func TestECSLogsWithinCap(t *testing.T) {
	f, x, _ := newInvestigator(t)
	f.On("DescribeServices", service())
	f.On("DescribeTaskDefinition", awsLogsTaskDefinition(nil))
	f.On("FilterLogEvents", jsonBody(events("", "only line")))
	got, err := x.resource(t.Context(), ecsServiceError("my-cluster/my-service"), false)
	if err != nil {
		t.Fatal(err)
	}
	c := sourcePrefix(got, "CloudWatch Logs:")
	wantMessages(t, c, "only line")
	if c.Source != "CloudWatch Logs: /ecs/my-task (container: app)" || c.LinkLabel != "Logs" || !strings.Contains(c.Link, "log-group/$252Fecs$252Fmy-task") {
		t.Errorf("context = %+v, want the log group's, with its link", c)
	}
}

func TestECSNoLogsFound(t *testing.T) {
	f, x, _ := newInvestigator(t)
	f.On("DescribeServices", service())
	f.On("DescribeTaskDefinition", awsLogsTaskDefinition(nil))
	got, err := x.resource(t.Context(), ecsServiceError("my-cluster/my-service"), false)
	if err != nil {
		t.Fatal(err)
	}
	wantMessages(t, source(got, "CloudWatch Logs"), "No CloudWatch Logs found.")
}

// stoppedTask is a DescribeTasks entry: task id of group, stopped at, with reason.
func stoppedTask(id, group string, at time.Time, reason string) map[string]any {
	return map[string]any{"taskArn": "arn:aws:ecs:us-east-1:123456789012:task/my-cluster/" + id, "group": group, "stoppedAt": float64(at.Unix()), "stoppedReason": reason}
}

func TestECSOnlyTheServicesTasks(t *testing.T) {
	f, x, _ := newInvestigator(t)
	f.On("DescribeServices", service("(service my-service) was unable to place a task: no container instance met all of its requirements, failed."))
	// The service's own listing is empty, so the cluster's lists another service's task.
	f.On("ListTasks", `{"taskArns": []}`, `{"taskArns": ["arn:aws:ecs:us-east-1:123456789012:task/my-cluster/othertask"]}`)
	f.On("DescribeTasks", jsonBody(map[string]any{"tasks": []any{stoppedTask("othertask", "service:other-service", time.Unix(1_700_000_000, 0), "Essential container in task exited")}}))
	got, err := x.resource(t.Context(), ecsServiceError("my-cluster/my-service"), false)
	if err != nil {
		t.Fatal(err)
	}
	wantMessages(t, source(got, "ECS Stopped Tasks"), "(service my-service) was unable to place a task: no container instance met all of its requirements, failed.")
}

func TestECSNewestTaskFirst(t *testing.T) {
	f, x, _ := newInvestigator(t)
	f.On("DescribeServices", service())
	f.On("ListTasks", `{"taskArns": ["arn:aws:ecs:us-east-1:123456789012:task/my-cluster/old", "arn:aws:ecs:us-east-1:123456789012:task/my-cluster/new", "arn:aws:ecs:us-east-1:123456789012:task/my-cluster/other", "arn:aws:ecs:us-east-1:123456789012:task/my-cluster/older", "arn:aws:ecs:us-east-1:123456789012:task/my-cluster/oldest"]}`)
	at := time.Unix(1_700_000_000, 0)
	f.On("DescribeTasks", jsonBody(map[string]any{"tasks": []any{
		stoppedTask("old", "service:my-service", at, "the old reason"),
		stoppedTask("new", "service:my-service", at.Add(time.Minute), "the new reason"),
		stoppedTask("other", "service:other-service", at.Add(time.Hour), "another service's reason"),
		stoppedTask("older", "service:my-service", at.Add(-time.Minute), "an older reason"),
		stoppedTask("oldest", "service:my-service", at.Add(-time.Hour), "the oldest reason"),
	}}))
	f.On("DescribeTaskDefinition", awsLogsTaskDefinition(map[string]string{"awslogs-stream-prefix": "ecs"}))
	f.On("FilterLogEvents", jsonBody(events("", "a line")))
	got, err := x.resource(t.Context(), ecsServiceError("my-cluster/my-service"), false)
	if err != nil {
		t.Fatal(err)
	}
	// Of the service's four tasks, the newest three are kept.
	wantMessages(t, source(got, "ECS Stopped Tasks"), "Task stopped: the new reason", "(2 other failed task(s) not shown)")
	wantJSONParams(t, f.CallsTo("DescribeTasks")[0], map[string]any{"tasks": []any{"old", "new", "other", "older", "oldest"}})
	// The newest task's stream is the one read.
	wantJSONParams(t, f.CallsTo("FilterLogEvents")[0], map[string]any{"logStreamNames": []any{"ecs/app/new"}})
	wantMessages(t, sourcePrefix(got, "CloudWatch Logs:"), "a line", "(showing logs from last failed task; 2 other failed task(s) available in console)")
}

func TestECSLogStreamPrefix(t *testing.T) {
	f, x, _ := newInvestigator(t)
	f.On("DescribeServices", service())
	f.On("DescribeTaskDefinition", awsLogsTaskDefinition(map[string]string{"awslogs-stream-prefix": "ecs"}))
	f.On("FilterLogEvents", jsonBody(events("", "a line")))
	if _, err := x.resource(t.Context(), ecsServiceError("my-cluster/my-service"), false); err != nil {
		t.Fatal(err)
	}
	p := params(t, f.CallsTo("FilterLogEvents")[0])
	if p["logStreamNamePrefix"] != "ecs" || p["logStreamNames"] != nil || p["logGroupName"] != "/ecs/my-task" || p["limit"] != float64(1000) {
		t.Errorf("FilterLogEvents = %v, want the log group by the stream prefix, without a task to target", p)
	}
}

func TestECSLogWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, x, _ := newInvestigator(t)
		f.On("DescribeServices", service())
		f.On("DescribeTaskDefinition", awsLogsTaskDefinition(nil))
		f.On("FilterLogEvents", jsonBody(events("", "a line")))

		// An hour-old failure's logs are read from around the failure, not from the last half hour.
		failed := time.Now().Add(-time.Hour)
		e := ecsServiceError("my-cluster/my-service")
		e.Timestamp = failed
		if _, err := x.resource(t.Context(), e, false); err != nil {
			t.Fatal(err)
		}
		wantJSONParams(t, f.CallsTo("FilterLogEvents")[0], map[string]any{"startTime": failed.Add(-30 * time.Minute).UnixMilli(), "endTime": failed.Add(2 * time.Minute).UnixMilli()})

		// Without the failure's time, the read is of the last half hour.
		if _, err := x.resource(t.Context(), ecsServiceError("my-cluster/my-service"), false); err != nil {
			t.Fatal(err)
		}
		p := params(t, f.CallsTo("FilterLogEvents")[1])
		if p["startTime"] != float64(time.Now().Add(-30*time.Minute).UnixMilli()) || p["endTime"] != nil {
			t.Errorf("FilterLogEvents without a time = %v, want the last 30 minutes", p)
		}
	})
}

func TestECSLogPages(t *testing.T) {
	f, x, _ := newInvestigator(t)
	f.On("DescribeServices", service())
	f.On("DescribeTaskDefinition", awsLogsTaskDefinition(nil))
	// An empty first page with a next token isn't the end.
	f.On("FilterLogEvents", jsonBody(events("page2")), jsonBody(events("page3", "first")), jsonBody(events("", "second")))
	got, err := x.resource(t.Context(), ecsServiceError("my-cluster/my-service"), false)
	if err != nil {
		t.Fatal(err)
	}
	wantMessages(t, sourcePrefix(got, "CloudWatch Logs:"), "first", "second")
	calls := f.CallsTo("FilterLogEvents")
	if len(calls) != 3 || params(t, calls[1])["nextToken"] != "page2" || params(t, calls[2])["nextToken"] != "page3" {
		t.Errorf("FilterLogEvents calls = %d, want three following the next token", len(calls))
	}
}

func TestECSLogLaterPageFails(t *testing.T) {
	f, x, rec := newInvestigator(t)
	f.On("DescribeServices", service())
	f.On("DescribeTaskDefinition", awsLogsTaskDefinition(nil))
	failSecondLogPage(f, events("page2", "first"))
	got, err := x.resource(t.Context(), ecsServiceError("my-cluster/my-service"), false)
	if err != nil {
		t.Fatal(err)
	}
	wantMessages(t, sourcePrefix(got, "CloudWatch Logs:"), "first")
	if want := "ECS investigation: failed to fetch page 2 of the logs from /ecs/my-task, so only the pages before it are shown: not allowed"; !slices.Contains(debugs(rec), want) {
		t.Errorf("debug messages = %q, want %q", debugs(rec), want)
	}
}

func TestECSLogPageCap(t *testing.T) {
	f, x, _ := newInvestigator(t)
	f.On("DescribeServices", service())
	f.On("DescribeTaskDefinition", awsLogsTaskDefinition(nil))
	page := 0
	logsHandler(t, f, func(map[string]any) any {
		page++
		var lines []string
		for i := range 10 {
			lines = append(lines, fmt.Sprintf("page %d line %d", page, i))
		}
		return events("more", lines...)
	})
	got, err := x.resource(t.Context(), ecsServiceError("my-cluster/my-service"), false)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(f.CallsTo("FilterLogEvents")); n != 10 {
		t.Errorf("FilterLogEvents called %d times, want 10 pages at most", n)
	}
	c := sourcePrefix(got, "CloudWatch Logs:")
	if c == nil || len(c.Messages) != 51 || c.Messages[0] != "... (50 earlier lines omitted)" || c.Messages[50] != "page 10 line 9" {
		t.Errorf("context = %+v, want the last 50 of the 100 lines read, after the count of the rest", c)
	}
}

func TestECSCancelled(t *testing.T) {
	f, x, rec := newInvestigator(t)
	f.On("DescribeServices", service())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := x.resource(ctx, ecsServiceError("my-cluster/my-service"), false); err != context.Canceled {
		t.Errorf("resource = %v, want the context's error", err)
	}
	if got := debugs(rec); len(got) != 0 {
		t.Errorf("debug messages = %q, want none for a cancellation", got)
	}
}

func TestECSDebugMessages(t *testing.T) {
	f, x, rec := newInvestigator(t)
	f.OnError("DescribeServices", 400, `{"__type": "AccessDeniedException", "message": "not allowed"}`)
	if got, err := x.resource(t.Context(), ecsServiceError("a/b/c"), false); err != nil || got != nil {
		t.Errorf("resource = %+v, %v, want nothing", got, err)
	}
	if got, err := x.resource(t.Context(), ecsServiceError("my-service"), false); err != nil || got != nil {
		t.Errorf("resource = %+v, %v, want nothing", got, err)
	}
	want := []string{`ECS investigation: could not parse service identifier from "a/b/c"`, "ECS investigation: failed to describe service: not allowed"}
	if got := debugs(rec); !slices.Equal(got, want) {
		t.Errorf("debug messages = %q, want %q", got, want)
	}
	// A bare name is a service in the default cluster.
	if p := params(t, f.CallsTo("DescribeServices")[0]); p["cluster"] != nil {
		t.Errorf("DescribeServices = %v, want no cluster", p)
	}
}
