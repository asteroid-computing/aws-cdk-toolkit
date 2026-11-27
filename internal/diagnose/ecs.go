// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package diagnose

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

const (
	// ecsLogsBefore and ecsLogsAfter bound an ECS service's log read around its failure; without the failure's time, the read is from ecsLogsBefore ago.
	ecsLogsBefore = 30 * time.Minute
	ecsLogsAfter  = 2 * time.Minute

	// maxStoppedTasks is the most stopped tasks counted; only the newest one's details are shown.
	maxStoppedTasks = 3
)

// ecsService investigates a failed ECS service: why its newest stopped task stopped, and its containers' recent CloudWatch Logs: upstream's investigateEcsService.
func (x investigator) ecsService(ctx context.Context, e resourceError, rollbackEnabled bool) ([]cdkerr.DiagnosticContext, error) {
	if e.PhysicalID == "" {
		return nil, x.debugf(ctx, "ECS investigation: no physical ID available")
	}
	cluster, name := parseECSService(e.PhysicalID)
	if name == "" {
		return nil, x.debugf(ctx, "ECS investigation: could not parse service identifier from \"%s\"", e.PhysicalID)
	}

	service, err := x.describeService(ctx, cluster, name)
	if err != nil {
		return nil, err
	}
	if service == nil {
		// A service that is gone was most often deleted by the rollback, with its tasks.
		if rollbackEnabled {
			return []cdkerr.DiagnosticContext{{Source: "ECS Service", Messages: []string{
				"The service and its tasks were removed during rollback, so container-level failure detail is unavailable.",
				"Re-run the deployment with `--no-rollback` to retain the failed tasks and see why they stopped.",
			}}}, nil
		}
		return nil, nil
	}

	var results []cdkerr.DiagnosticContext
	stopped, taskIDs, err := x.stoppedTasks(ctx, cluster, name, service)
	if err != nil {
		return nil, err
	}
	if stopped != nil {
		results = append(results, *stopped)
	}
	if aws.ToString(service.TaskDefinition) == "" {
		return results, nil
	}
	configs, ok, err := x.awsLogsConfigs(ctx, aws.ToString(service.TaskDefinition))
	if err != nil || !ok {
		return results, err
	}
	if len(configs) == 0 {
		return append(results, cdkerr.DiagnosticContext{Source: "CloudWatch Logs", Messages: []string{
			"No CloudWatch Logs configuration found. Enable logging to see container output on failure.",
			"Example:",
			`  taskDefinition.addContainer("app", {`,
			"    // ...",
			`    logging: ecs.LogDrivers.awsLogs({ streamPrefix: "my-service" }),`,
			"  });",
		}}), nil
	}

	// A task definition has a handful of containers at most, so their reads need no limit.
	logs := make([]*cdkerr.DiagnosticContext, len(configs))
	failures := make([]error, len(configs))
	var wg sync.WaitGroup
	for i, c := range configs {
		wg.Go(func() { logs[i], failures[i] = x.ecsLogs(ctx, c, taskIDs, e.Timestamp) })
	}
	wg.Wait()
	found := false
	for i, l := range logs {
		if failures[i] != nil {
			return nil, failures[i]
		}
		if l != nil {
			results = append(results, *l)
			found = true
		}
	}
	if !found {
		results = append(results, cdkerr.DiagnosticContext{Source: "CloudWatch Logs", Messages: []string{"No CloudWatch Logs found."}})
	}
	return results, nil
}

func (x investigator) describeService(ctx context.Context, cluster, name string) (*types.Service, error) {
	out, err := x.c.ecs.DescribeServices(ctx, &ecs.DescribeServicesInput{Cluster: optional(cluster), Services: []string{name}})
	if err != nil {
		return nil, x.debugf(ctx, "ECS investigation: failed to describe service: %s", errorMessage(err))
	}
	if len(out.Services) == 0 {
		return nil, x.debugf(ctx, "ECS investigation: service \"%s\" not found", name)
	}
	return &out.Services[0], nil
}

// stoppedTasks returns the context saying why the service's newest stopped task stopped, or, when there is none, the service's latest event about a failure, and the IDs of its newest stopped tasks, newest first.
// A task is the service's when its group is "service:<name>", since the cluster-wide listing, upstream's fallback for a service-scoped listing that lists none, lists every service's tasks.
func (x investigator) stoppedTasks(ctx context.Context, cluster, name string, service *types.Service) (*cdkerr.DiagnosticContext, []string, error) {
	listed, err := x.listStoppedTasks(ctx, cluster, name)
	if err != nil {
		return nil, nil, err
	}
	var messages []string
	var ids []string
	if len(listed) > 0 {
		out, err := x.c.ecs.DescribeTasks(ctx, &ecs.DescribeTasksInput{Cluster: optional(cluster), Tasks: listed})
		if err != nil {
			return nil, nil, x.debugf(ctx, "ECS investigation: failed to get stopped task reasons: %s", errorMessage(err))
		}
		tasks := slices.DeleteFunc(out.Tasks, func(t types.Task) bool { return aws.ToString(t.Group) != "service:"+name })
		slices.SortStableFunc(tasks, func(a, b types.Task) int { return cmp.Compare(stoppedAt(b), stoppedAt(a)) })
		tasks = tasks[:min(len(tasks), maxStoppedTasks)]
		for _, t := range tasks {
			ids = append(ids, lastSegment(aws.ToString(t.TaskArn)))
		}
		if len(tasks) > 0 {
			t := tasks[0]
			if r := aws.ToString(t.StoppedReason); r != "" {
				messages = append(messages, "Task stopped: "+r)
			}
			for _, c := range t.Containers {
				if r := aws.ToString(c.Reason); r != "" {
					messages = append(messages, fmt.Sprintf("Container \"%s\": %s", aws.ToString(c.Name), r))
				}
				if c.ExitCode != nil && *c.ExitCode != 0 {
					messages = append(messages, fmt.Sprintf("Container \"%s\" exited with code %d", aws.ToString(c.Name), *c.ExitCode))
				}
			}
			if len(messages) > 0 && len(tasks) > 1 {
				messages = append(messages, fmt.Sprintf("(%d other failed task(s) not shown)", len(tasks)-1))
			}
		}
	}
	// Without a task's reason, as when the tasks have aged out, the service's events may say what failed.
	if len(messages) == 0 {
		for _, ev := range service.Events {
			m := aws.ToString(ev.Message)
			if strings.Contains(m, "stopped") || strings.Contains(m, "failed") || strings.Contains(m, "unhealthy") {
				messages = append(messages, m)
				break
			}
		}
	}
	if len(messages) == 0 {
		return nil, ids, nil
	}
	if cluster == "" {
		cluster = "default"
	}
	return &cdkerr.DiagnosticContext{Source: "ECS Stopped Tasks", Messages: messages, Link: ecsStoppedTasksURL(x.c.region, cluster, name), LinkLabel: "Tasks"}, ids, nil
}

// listStoppedTasks returns the IDs of the service's stopped tasks, or else of the cluster's, since some ECS API versions apply the service filter only to running tasks, as upstream's comment has it.
func (x investigator) listStoppedTasks(ctx context.Context, cluster, name string) ([]string, error) {
	out, err := x.c.ecs.ListTasks(ctx, &ecs.ListTasksInput{Cluster: optional(cluster), ServiceName: aws.String(name), DesiredStatus: types.DesiredStatusStopped})
	if err == nil && len(out.TaskArns) == 0 {
		out, err = x.c.ecs.ListTasks(ctx, &ecs.ListTasksInput{Cluster: optional(cluster), DesiredStatus: types.DesiredStatusStopped})
	}
	if err != nil {
		return nil, x.debugf(ctx, "ECS investigation: failed to list stopped tasks: %s", errorMessage(err))
	}
	var ids []string
	for _, arn := range out.TaskArns {
		if id := lastSegment(arn); id != "" {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func stoppedAt(t types.Task) int64 {
	if t.StoppedAt == nil {
		return 0
	}
	return t.StoppedAt.UnixNano()
}

func lastSegment(arn string) string {
	return arn[strings.LastIndexByte(arn, '/')+1:]
}

// awsLogsConfig is a container's awslogs log configuration.
type awsLogsConfig struct {
	group, streamPrefix, container string
}

// awsLogsConfigs returns the awslogs configurations of a task definition's containers, and false when the task definition can't be described.
func (x investigator) awsLogsConfigs(ctx context.Context, taskDefinition string) ([]awsLogsConfig, bool, error) {
	out, err := x.c.ecs.DescribeTaskDefinition(ctx, &ecs.DescribeTaskDefinitionInput{TaskDefinition: aws.String(taskDefinition)})
	if err != nil {
		return nil, false, x.debugf(ctx, "ECS investigation: failed to describe task definition: %s", errorMessage(err))
	}
	var configs []awsLogsConfig
	if out.TaskDefinition == nil {
		return nil, true, nil
	}
	for _, c := range out.TaskDefinition.ContainerDefinitions {
		lc := c.LogConfiguration
		if lc == nil || lc.LogDriver != types.LogDriverAwslogs || lc.Options["awslogs-group"] == "" {
			continue
		}
		configs = append(configs, awsLogsConfig{group: lc.Options["awslogs-group"], streamPrefix: lc.Options["awslogs-stream-prefix"], container: aws.ToString(c.Name)})
	}
	return configs, true, nil
}

// ecsLogs returns a container's log lines from around the failure, those of the newest stopped task's stream when it is known, or nil when there are none.
func (x investigator) ecsLogs(ctx context.Context, c awsLogsConfig, taskIDs []string, failedAt time.Time) (*cdkerr.DiagnosticContext, error) {
	in := &cloudwatchlogs.FilterLogEventsInput{LogGroupName: aws.String(c.group)}
	if failedAt.IsZero() {
		in.StartTime = aws.Int64(time.Now().Add(-ecsLogsBefore).UnixMilli())
	} else {
		in.StartTime = aws.Int64(failedAt.Add(-ecsLogsBefore).UnixMilli())
		in.EndTime = aws.Int64(failedAt.Add(ecsLogsAfter).UnixMilli())
	}
	stream := ""
	if c.streamPrefix != "" && c.container != "" && len(taskIDs) > 0 {
		stream = c.streamPrefix + "/" + c.container + "/" + taskIDs[0]
		in.LogStreamNames = []string{stream}
	} else if c.streamPrefix != "" {
		in.LogStreamNamePrefix = aws.String(c.streamPrefix)
	}
	events, err := x.filterLogEvents(ctx, "ECS investigation", in)
	if err != nil {
		return nil, x.debugf(ctx, "ECS investigation: failed to fetch logs from %s: %s", c.group, errorMessage(err))
	}
	if len(events) == 0 {
		targeted := ""
		if stream != "" {
			targeted = " (targeted stream: " + stream + ")"
		}
		return nil, x.debugf(ctx, "ECS investigation: no recent log events in %s%s", c.group, targeted)
	}
	var lines []string
	for _, ev := range events {
		if ev.Message != nil {
			lines = append(lines, strings.TrimRightFunc(*ev.Message, unicode.IsSpace))
		}
	}
	messages := trimToRecentLines(lines)
	if len(taskIDs) > 1 {
		messages = append(messages, fmt.Sprintf("(showing logs from last failed task; %d other failed task(s) available in console)", len(taskIDs)-1))
	}
	source := "CloudWatch Logs: " + c.group
	if c.container != "" {
		source += " (container: " + c.container + ")"
	}
	return &cdkerr.DiagnosticContext{Source: source, Messages: messages, Link: cloudWatchLogsURL(x.c.region, c.group), LinkLabel: "Logs"}, nil
}
