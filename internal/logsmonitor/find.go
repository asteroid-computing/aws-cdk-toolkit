// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package logsmonitor

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// ignoredReferrers are the resource types whose log groups aren't monitored: a log group one of them refers to isn't found.
var ignoredReferrers = []string{"AWS::EC2::FlowLog", "AWS::CloudTrail::Trail", "AWS::CodeBuild::Project"}

// Found is the log groups of one deployed stack: upstream's FoundLogGroupsResult.
type Found struct {
	// Environment is the stack's environment, resolved.
	Environment cloudassembly.Environment

	// Logs reads the log groups.
	Logs Logs

	// Groups are the names of the log groups, in the order the stack's resources are listed; a name may appear more than once.
	Groups []string
}

// FindLogGroups finds the log groups of s's deployed resources, read with access: upstream's findCloudWatchLogGroups.
//
// They are each AWS::Logs::LogGroup's, by its physical ID, unless a resource of type AWS::EC2::FlowLog, AWS::CloudTrail::Trail or AWS::CodeBuild::Project refers to it in s's template, by any string equal to its logical ID; and each AWS::Lambda::Function's: the log group its LoggingConfig names, as a string or by a Ref to a resource whose LogGroupName is a string, or else /aws/lambda/ followed by its physical ID.
// The resources are listed, every page, through s's lookup role, or, when that fails, with a debug message, through the base credentials.
// It fails when s's environment can't be resolved, when the base credentials can't be used either, when s's template can't be read, or when the resources can't be listed; when ctx is done and the lookup role fails, it returns that failure without trying the base credentials.
func FindLogGroups(ctx context.Context, io *iohelper.Helper, access *awsauth.Access, s *cloudassembly.Stack) (Found, error) {
	env, err := access.ResolveStackEnvironment(ctx, s)
	if err != nil {
		return Found{}, err
	}
	var cfg aws.Config
	if t, err := access.ForLookup(ctx, s); err == nil {
		cfg = t.Config
	} else {
		if ctx.Err() != nil {
			return Found{}, err
		}
		if err := io.Debugf(ctx, "Failed to access SDK environment: %s", formatErrorMessage(err)); err != nil {
			return Found{}, err
		}
		if cfg, _, err = access.Provider().ForEnvironment(ctx, env, awsauth.ForReading, nil); err != nil {
			return Found{}, err
		}
	}
	template, err := s.ReadTemplate()
	if err != nil {
		return Found{}, err
	}
	resources, err := listResources(ctx, cloudformation.NewFromConfig(cfg, awsauth.CloudFormationOptions), s.StackName)
	if err != nil {
		return Found{}, err
	}
	return Found{Environment: env, Logs: cloudwatchlogs.NewFromConfig(cfg), Groups: logGroupNames(resources, templateResources(template))}, nil
}

// AddStack finds the log groups of s's deployed resources with [FindLogGroups], adds them to m, and sends CDK_TOOLKIT_I5031 naming them, as upstream's deploy does for each stack it deploys with traceLogs.
//
// A failure to find them is sent as CDK_TOOLKIT_E5035, so that it never becomes the result of the stack's deployment, and nothing is added; upstream's deploy throws it in place of the deployment's own result.
// AddStack returns an error only when ctx is done, or when the host fails to take E5035 or I5031.
func (m *Monitor) AddStack(ctx context.Context, access *awsauth.Access, s *cloudassembly.Stack) error {
	found, err := FindLogGroups(ctx, m.io, access, s)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return m.io.Notify(ctx, iohost.ToolkitE5035.Msg(fmt.Sprintf("Error occurred while finding the log groups of %s: %s", s.DisplayName, errorString(err)), iohost.ErrorPayload{Err: err}))
	}
	m.Add(found.Environment, found.Logs, found.Groups)
	return m.io.Notify(ctx, iohost.ToolkitI5031.Msg("The following log groups are added: "+strings.Join(found.Groups, ","), nil))
}

func listResources(ctx context.Context, cfn cloudformation.ListStackResourcesAPIClient, stack string) ([]types.StackResourceSummary, error) {
	var out []types.StackResourceSummary
	pages := cloudformation.NewListStackResourcesPaginator(cfn, &cloudformation.ListStackResourcesInput{StackName: aws.String(stack)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		out = append(out, page.StackResourceSummaries...)
	}
	return out, nil
}

// templateResources returns the Resources section of a template, or nil when it has none.
func templateResources(template map[string]any) map[string]any {
	r, _ := template["Resources"].(map[string]any)
	return r
}

// logGroupNames returns the log groups of the deployed resources, by the template's resources: upstream's findAllLogGroupNames.
func logGroupNames(deployed []types.StackResourceSummary, resources map[string]any) []string {
	var names []string
	for _, r := range deployed {
		var name string
		switch aws.ToString(r.ResourceType) {
		case "AWS::Logs::LogGroup":
			if !referencedFromIgnored(aws.ToString(r.LogicalResourceId), resources) {
				name = aws.ToString(r.PhysicalResourceId)
			}
		case "AWS::Lambda::Function":
			name = functionLogGroup(r, resources)
		}
		if name != "" {
			names = append(names, name)
		}
	}
	return names
}

// functionLogGroup returns the log group of a deployed function: the one its LoggingConfig names, or else the one Lambda makes for it.
// A Ref to a resource whose LogGroupName isn't a string gives "", for no log group.
// A function without a physical ID gives "/aws/lambda/", which no function has, where upstream's gives "/aws/lambda/undefined", which is any function named undefined's.
func functionLogGroup(r types.StackResourceSummary, resources map[string]any) string {
	config, _ := property(resources, aws.ToString(r.LogicalResourceId), "LoggingConfig").(map[string]any)
	switch g := config["LogGroup"].(type) {
	case string:
		if g != "" {
			return g
		}
	case map[string]any:
		if ref, ok := g["Ref"]; ok && truthy(ref) {
			// A Ref that isn't a string names no resource.
			id, _ := ref.(string)
			name, _ := property(resources, id, "LogGroupName").(string)
			return name
		}
	}
	return "/aws/lambda/" + aws.ToString(r.PhysicalResourceId)
}

// truthy reports whether JavaScript counts v, a value decoded from JSON, as true.
func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case float64:
		return v != 0
	}
	return true
}

// property returns the property of the resource logicalID in resources, or nil when it has none.
func property(resources map[string]any, logicalID, name string) any {
	r, _ := resources[logicalID].(map[string]any)
	props, _ := r["Properties"].(map[string]any)
	return props[name]
}

// referencedFromIgnored reports whether a resource of one of the ignored types refers to logicalID: upstream's isReferencedFromIgnoredResource.
func referencedFromIgnored(logicalID string, resources map[string]any) bool {
	for id, def := range resources {
		if id == logicalID || !references(logicalID, def) {
			continue
		}
		r, _ := def.(map[string]any)
		if t, _ := r["Type"].(string); slices.Contains(ignoredReferrers, t) {
			return true
		}
	}
	return false
}

// references reports whether any string value in v, at any depth, is logicalID.
func references(logicalID string, v any) bool {
	switch v := v.(type) {
	case string:
		return v == logicalID
	case []any:
		return slices.ContainsFunc(v, func(e any) bool { return references(logicalID, e) })
	case map[string]any:
		for _, e := range v {
			if references(logicalID, e) {
				return true
			}
		}
	}
	return false
}

// formatErrorMessage returns err's message as upstream's formatErrorMessage does: a toolkit error's message followed, on the next line, by its cause's, and an AWS error's message without its code.
func formatErrorMessage(err error) string {
	if e, ok := err.(*cdkerr.Error); ok && e.Err != nil && e.Msg != "" {
		return e.Msg + "\n" + formatErrorMessage(e.Err)
	}
	if e, ok := errors.AsType[smithy.APIError](err); ok && e.ErrorMessage() != "" {
		return e.ErrorMessage()
	}
	return err.Error()
}
