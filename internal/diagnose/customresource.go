// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package diagnose

import (
	"context"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	cfntypes "github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/lambda"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

const (
	// customResourceLogsBefore and customResourceLogsAfter bound a custom resource's log read around its failure: the time before absorbs clock skew, and the time after covers what the function logs after CloudFormation records the failure.
	customResourceLogsBefore = 2 * time.Minute
	customResourceLogsAfter  = 15 * time.Minute

	// customResourceLogsFallback is how far back a custom resource's log read goes without the failure's time.
	customResourceLogsFallback = 30 * time.Minute
)

// customResource investigates a failed custom resource: the log lines of the Lambda function its ServiceToken names, from around the failure: upstream's investigateCustomResource.
func (x investigator) customResource(ctx context.Context, e resourceError) ([]cdkerr.DiagnosticContext, error) {
	if e.LogicalID == "" {
		return nil, x.debugf(ctx, "Custom resource investigation: no logical ID available")
	}
	stack := e.StackARN
	if stack == "" {
		return nil, x.debugf(ctx, "Custom resource investigation: no stack ARN available")
	}
	// The template has the ServiceToken and, for a function in the same stack, its LoggingConfig, and outlives a rollback that deletes the function.
	template, err := x.stackTemplate(ctx, stack)
	if err != nil || template == nil {
		return nil, err
	}
	token, ok := lookup(template, "Resources", e.LogicalID, "Properties", "ServiceToken")
	if !ok {
		return nil, x.debugf(ctx, "Custom resource investigation: no ServiceToken on resource \"%s\"", e.LogicalID)
	}
	ref := serviceTokenReference(token)
	function, err := x.serviceTokenFunction(ctx, stack, token, ref)
	if err != nil {
		return nil, err
	}
	if function == "" {
		return nil, x.debugf(ctx, "Custom resource investigation: could not resolve ServiceToken to a Lambda function")
	}
	var configured *string
	if ref != "" {
		if configured, err = x.templateLogGroup(ctx, stack, template, ref); err != nil {
			return nil, err
		}
	}
	stream := logStreamFromReason(e.Message)
	if stream == "" {
		stream = logStreamFromPhysicalID(e.PhysicalID)
	}
	return x.customResourceLogs(ctx, function, configured, stream, e.Timestamp)
}

// stackTemplate returns a stack's original template, or nil, with a debug message, when it can't be read: upstream's getStackTemplate.
func (x investigator) stackTemplate(ctx context.Context, stack string) (any, error) {
	out, err := x.c.cfn.GetTemplate(ctx, &cloudformation.GetTemplateInput{StackName: aws.String(stack), TemplateStage: cfntypes.TemplateStageOriginal})
	if err != nil {
		return nil, x.debugf(ctx, "Stack template for %s: failed to read: %s", stack, errorMessage(err))
	}
	if aws.ToString(out.TemplateBody) == "" {
		return nil, x.debugf(ctx, "Stack template for %s: empty template body", stack)
	}
	template, err := cfntemplate.ParseYAML([]byte(*out.TemplateBody))
	if err != nil {
		return nil, x.debugf(ctx, "Stack template for %s: failed to read: %s", stack, err)
	}
	return template, nil
}

// serviceTokenFunction returns the name of the Lambda function a ServiceToken names, by a reference to a resource in the stack, ref, or as a literal ARN or name, or "" when it names none: upstream's resolveServiceTokenToFunctionName.
func (x investigator) serviceTokenFunction(ctx context.Context, stack string, token any, ref string) (string, error) {
	if ref != "" {
		r, err := x.stackResource(ctx, stack, ref)
		if err != nil || r == nil {
			return "", err
		}
		// A resource of another type whose physical ID is a bare name would otherwise read as a function's name.
		if t := aws.ToString(r.ResourceType); t != "" && t != "AWS::Lambda::Function" {
			return "", x.debugf(ctx, "Custom resource investigation: ServiceToken references a %s, not a Lambda function", t)
		}
		if id := aws.ToString(r.PhysicalResourceId); id != "" {
			return functionName(id), nil
		}
		return "", nil
	}
	if s, ok := token.(string); ok {
		return functionName(s), nil
	}
	return "", x.debugf(ctx, "Custom resource investigation: unsupported ServiceToken shape")
}

// stackResource returns the resource logicalID of the stack, or nil, with a debug message when it can't be described: upstream's resolveStackResource.
// It describes the one resource by logical ID, so DescribeStackResources' limit of 100 resources doesn't apply.
func (x investigator) stackResource(ctx context.Context, stack, logicalID string) (*cfntypes.StackResource, error) {
	out, err := x.c.cfn.DescribeStackResources(ctx, &cloudformation.DescribeStackResourcesInput{StackName: aws.String(stack), LogicalResourceId: aws.String(logicalID)})
	if err != nil {
		return nil, x.debugf(ctx, "Custom resource investigation: failed to resolve resource \"%s\": %s", logicalID, errorMessage(err))
	}
	if len(out.StackResources) == 0 {
		return nil, nil
	}
	return &out.StackResources[0], nil
}

// templateLogGroup returns the log group the template configures for the function, its LoggingConfig.LogGroup as a string, or by a Ref to a log group by its LogGroupName, or else by its physical ID, or nil when the template configures none it can resolve: upstream's resolveConfiguredLogGroup.
func (x investigator) templateLogGroup(ctx context.Context, stack string, template any, function string) (*string, error) {
	group, _ := lookup(template, "Resources", function, "Properties", "LoggingConfig", "LogGroup")
	switch g := group.(type) {
	case string:
		return &g, nil
	case *cfntemplate.Object:
		v, _ := g.Get("Ref")
		ref, ok := v.(string)
		if !ok {
			return nil, nil
		}
		if name, _ := lookup(template, "Resources", ref, "Properties", "LogGroupName"); name != nil {
			if s, ok := name.(string); ok {
				return &s, nil
			}
		}
		// CloudFormation names a log group that has no name of its own, and DescribeStackResources still lists it, retained, after a rollback.
		r, err := x.stackResource(ctx, stack, ref)
		if err != nil || r == nil || r.PhysicalResourceId == nil {
			return nil, err
		}
		return r.PhysicalResourceId, nil
	}
	return nil, nil
}

// logLines is what a log group's read gave: lines, or, when lines is nil, whether the read failed or found nothing.
type logLines struct {
	lines  []string
	failed bool
}

// customResourceLogs returns the context of the function's log lines from around failedAt: those of Lambda's own log group for the function, or else of the group the function is configured with, from the template, configured, or else from GetFunctionConfiguration: upstream's fetchCustomResourceLogs.
func (x investigator) customResourceLogs(ctx context.Context, function string, configured *string, stream string, failedAt time.Time) ([]cdkerr.DiagnosticContext, error) {
	var start time.Time
	var end *time.Time
	if failedAt.IsZero() {
		start = time.Now().Add(-customResourceLogsFallback)
	} else {
		start = failedAt.Add(-customResourceLogsBefore)
		e := failedAt.Add(customResourceLogsAfter)
		end = &e
	}

	convention := "/aws/lambda/" + function
	result, err := x.logGroupLines(ctx, convention, stream, start, end)
	if err != nil {
		return nil, err
	}
	// The context links to the configured group once it is known, even when it is empty too, since that is where the function logs.
	group := convention
	if result.lines == nil {
		if configured == nil {
			if configured, err = x.configuredLogGroup(ctx, function); err != nil {
				return nil, err
			}
		}
		if configured != nil && *configured != "" && *configured != convention {
			group = *configured
			other, err := x.logGroupLines(ctx, group, stream, start, end)
			if err != nil {
				return nil, err
			}
			// An empty answer from the convention group says more than the configured group's failure.
			if other.lines != nil || result.failed {
				result = other
			}
		}
	}

	messages := []string{"Logs from " + group + ":"}
	switch {
	case result.lines != nil:
		messages = append(messages, result.lines...)
	case result.failed:
		messages = append(messages, "Could not fetch logs (the log group may not exist, or the credentials lack logs:FilterLogEvents). See the console link below.")
	default:
		messages = append(messages, "No log events found around the time of failure. The function may not have produced output, or logging may not be configured.")
	}
	return []cdkerr.DiagnosticContext{{Source: "Custom Resource Lambda Logs", Messages: messages, Link: cloudWatchLogsURL(x.c.region, group), LinkLabel: "Logs"}}, nil
}

// logGroupLines reads a log group's lines, those of the stream first when there is one, and the whole group's when the stream has none, since cfn-response's stream can be that of an earlier invocation: upstream's fetchLogLines.
func (x investigator) logGroupLines(ctx context.Context, group, stream string, start time.Time, end *time.Time) (logLines, error) {
	if stream != "" {
		targeted, err := x.filterLines(ctx, group, stream, start, end)
		if err != nil || targeted.lines != nil {
			return targeted, err
		}
	}
	return x.filterLines(ctx, group, "", start, end)
}

// filterLines reads the lines of a log group, or of one of its streams: upstream's filterLogLines.
func (x investigator) filterLines(ctx context.Context, group, stream string, start time.Time, end *time.Time) (logLines, error) {
	in := &cloudwatchlogs.FilterLogEventsInput{LogGroupName: aws.String(group), StartTime: aws.Int64(start.UnixMilli())}
	if end != nil {
		in.EndTime = aws.Int64(end.UnixMilli())
	}
	if stream != "" {
		in.LogStreamNames = []string{stream}
	}
	events, err := x.filterLogEvents(ctx, "Custom resource investigation", in)
	if err != nil {
		return logLines{failed: true}, x.debugf(ctx, "Custom resource investigation: failed to fetch logs from %s: %s", group, errorMessage(err))
	}
	if len(events) == 0 {
		in := ""
		if stream != "" {
			in = " (stream: " + stream + ")"
		}
		return logLines{}, x.debugf(ctx, "Custom resource investigation: no log events in %s%s", group, in)
	}
	lines := trimToRecentLines(lambdaLogLines(events))
	if lines == nil {
		lines = []string{}
	}
	return logLines{lines: lines}, nil
}

// configuredLogGroup returns the log group the function is configured with, from GetFunctionConfiguration, or nil when it has none or can't be read.
func (x investigator) configuredLogGroup(ctx context.Context, function string) (*string, error) {
	out, err := x.c.lambda.GetFunctionConfiguration(ctx, &lambda.GetFunctionConfigurationInput{FunctionName: aws.String(function)})
	if err != nil {
		return nil, x.debugf(ctx, "Custom resource investigation: failed to read function configuration: %s", errorMessage(err))
	}
	if out.LoggingConfig == nil {
		return nil, nil
	}
	return out.LoggingConfig.LogGroup, nil
}

// lookup returns the member at path in a template value, and whether it is there.
func lookup(v any, path ...string) (any, bool) {
	for _, key := range path {
		o, ok := v.(*cfntemplate.Object)
		if !ok {
			return nil, false
		}
		if v, ok = o.Get(key); !ok {
			return nil, false
		}
	}
	return v, true
}
