// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package deploy

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// CanSkip returns the result of a deployment that would change nothing, or nil when the deployment must go ahead: upstream's canSkipDeploy, with the debug messages of deployStack around it (G.6).
//
// opts are the options [Prepare] will be given, or, for [Direct], its target and inputs, except Template, which is built only when the deployment goes ahead; template is the template to deploy, read with [cfntemplate.ReadTemplateFile] so that its key order is the file's; and params are the parameters opts.Parameters came from (G.6-D1).
// The caller calls it after [Lookup] and resolving the parameters, and before building the template body and publishing it, as upstream's deployStack does.
//
// It refuses to skip, in upstream's order, a deployment that is forced, that won't execute its change set, that reverts drift, or of a stack that doesn't exist; then one whose template, tags, notification ARNs, rollback configuration, termination protection or parameters differ from the stack's, or whose parameters come from SSM; then one of a stack in a failed state.
// Last, as upstream's canSkipDeploy does for every caller, it refuses one whose template differs by [cfndiff.DiffTemplate] from the root template of the CDK CLI's hotswap template cache for the stack in skipOpts.Environment, since a hotswap left the stack's resources other than its template in CloudFormation says (M.1-D8); the cache is read only once every other check has passed, and only when opts.Artifact is set, from its assembly's directory, and a cache that can't be read is none.
// The only call it makes is GetTemplate, once the checks before need it.
// A skip is a no-op with the stack's ARN and outputs.
//
// It runs before the change set is prepared, and opts.NoExecute means only that the caller won't execute it, so an unchanged deployment through a change set is skipped, as upstream's is since toolkit-lib 1.43.0.
//
// It departs from upstream in two places:
//
//   - nil NotificationARNs, which leave the stack's as they are, aren't compared, where upstream compares them as none (G.6-D3);
//   - a REVIEW_IN_PROGRESS stack counts as no stack, so its template isn't read, where upstream reads it (G.6-D4).
func CanSkip(ctx context.Context, opts PrepareOptions, template *cfntemplate.Object, params ParameterValues, skipOpts SkipOptions) (*Deployed, error) {
	t := opts.Target
	name := t.Deployed.Name()
	skip, err := canSkip(ctx, opts, template, params, skipOpts)
	if err != nil || !skip {
		if err == nil {
			err = t.IO.Debugf(ctx, "%s: deploying...", name)
		}
		return nil, err
	}
	if err := t.IO.Debugf(ctx, "%s: skipping deployment (use --force to override)", name); err != nil {
		return nil, err
	}
	if skipOpts.Hotswap {
		if err := t.IO.Infof(ctx, "\n ✨ %s\n", "hotswap deployment skipped - no changes were detected (use --force to override)"); err != nil {
			return nil, err
		}
	}
	stackARN, _ := t.Deployed.StackID()
	return &Deployed{NoOp: true, StackARN: stackARN, Outputs: t.Deployed.Outputs()}, nil
}

// SkipOptions are what [CanSkip] reads beyond a deployment's options.
type SkipOptions struct {
	// Environment is the stack's environment, resolved, whose hotswap template cache in the assembly's directory is read; its zero value reads none.
	Environment cloudassembly.Environment

	// Hotswap says the deployment is a hotswap one, whose skip also says, at info level, that no hotswap happened, as upstream's does.
	Hotswap bool
}

func canSkip(ctx context.Context, opts PrepareOptions, template *cfntemplate.Object, params ParameterValues, skipOpts SkipOptions) (bool, error) {
	t := opts.Target
	name := t.Deployed.Name()
	io := t.IO
	if err := io.Debugf(ctx, "%s: checking if we can skip deploy", name); err != nil {
		return false, err
	}
	refuse := func(reason string) (bool, error) {
		return false, io.Debugf(ctx, "%s: %s", name, reason)
	}
	switch {
	case opts.Force:
		return refuse("forced deployment")
	case opts.NoExecute:
		return refuse("--no-execute, always creating change set")
	case opts.ChangeSet.RevertDrift:
		return refuse("--revert-drift, always creating change set")
	case !t.Deployed.Exists() || t.Deployed.Status().IsReviewInProgress():
		return refuse("no existing stack")
	}

	deployed, err := t.Deployed.Template(ctx)
	if err != nil {
		return false, err
	}
	same, err := sameTemplate(template, deployed)
	if err != nil {
		return false, err
	}
	switch changes := params.Changes(t.Deployed.Parameters()); {
	case !same:
		return refuse("template has changed")
	case !sameTags(t.Deployed.Tags(), opts.Tags):
		return refuse("tags have changed")
	case opts.NotificationARNs != nil && !sameSet(t.Deployed.NotificationARNs(), opts.NotificationARNs):
		return refuse("notification arns have changed")
	case opts.RollbackConfiguration != nil && !sameRollbackConfiguration(t.Deployed.RollbackConfiguration(), opts.RollbackConfiguration):
		return refuse("rollback configuration has changed")
	case TerminationProtectionChanged(t.Deployed.TerminationProtection(), t.TerminationProtection):
		return refuse("termination protection has been updated")
	case changes == ParametersFromSSM:
		return refuse("some parameters come from SSM so we have to assume they may have changed")
	case changes == ParametersChanged:
		return refuse("parameters have changed")
	case t.Deployed.Status().IsFailure():
		return refuse("stack is in a failure state")
	}
	// The hotswap template cache is the source of truth for what a hotswap left deployed, as upstream treats it.
	if env := skipOpts.Environment; env.Account != "" && t.Artifact != nil {
		c := ReadHotswapCache(t.Artifact.Assembly.Dir, t.Artifact.StackName, env.Account, env.Region, template)
		if c != nil && cfndiff.DiffTemplate(c.Root, template).DifferenceCount() > 0 {
			return refuse("template has changed in relation to last successful hotswap deployment")
		}
	}
	return true, nil
}

// sameTemplate reports whether a and b are the same as JSON.stringify writes them, which is how upstream compares a stack's template with the deployed one.
func sameTemplate(a, b *cfntemplate.Object) (bool, error) {
	aj, err := cfntemplate.FormatJSON(a, "")
	if err != nil {
		return false, err
	}
	bj, err := cfntemplate.FormatJSON(b, "")
	if err != nil {
		return false, err
	}
	return string(aj) == string(bj), nil
}

// sameRollbackConfiguration reports whether a stack's rollback configuration, nil when it has none, is want: upstream's rollbackConfigurationEquals, which compares the triggers by ARN and type in any order, and a missing monitoring time as 0.
func sameRollbackConfiguration(deployed, want *types.RollbackConfiguration) bool {
	if deployed == nil {
		deployed = &types.RollbackConfiguration{}
	}
	if aws.ToInt32(deployed.MonitoringTimeInMinutes) != aws.ToInt32(want.MonitoringTimeInMinutes) || len(deployed.RollbackTriggers) != len(want.RollbackTriggers) {
		return false
	}
	type key struct{ arn, typ string }
	keys := make(map[key]bool, len(deployed.RollbackTriggers))
	for _, tr := range deployed.RollbackTriggers {
		keys[key{aws.ToString(tr.Arn), aws.ToString(tr.Type)}] = true
	}
	for _, tr := range want.RollbackTriggers {
		if !keys[key{aws.ToString(tr.Arn), aws.ToString(tr.Type)}] {
			return false
		}
	}
	return true
}

// sameTags reports whether two lists of tags hold the same keys with the same values: upstream's compareTags, which is right when the deployed keys are unique, as CloudFormation requires.
func sameTags(deployed, want []types.Tag) bool {
	if len(deployed) != len(want) {
		return false
	}
	values := make(map[string]string, len(want))
	for _, tag := range want {
		values[aws.ToString(tag.Key)] = aws.ToString(tag.Value)
	}
	for _, tag := range deployed {
		if v, ok := values[aws.ToString(tag.Key)]; !ok || v != aws.ToString(tag.Value) {
			return false
		}
	}
	return true
}

// sameSet reports whether a and b hold the same items, whatever their order and however often each appears: upstream's arrayEquals.
func sameSet(a, b []string) bool {
	in := func(s string, xs []string) bool {
		for _, x := range xs {
			if x == s {
				return true
			}
		}
		return false
	}
	for _, s := range a {
		if !in(s, b) {
			return false
		}
	}
	for _, s := range b {
		if !in(s, a) {
			return false
		}
	}
	return true
}
