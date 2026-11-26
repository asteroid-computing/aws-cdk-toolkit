// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cloudformation"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/bootstrap"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/deploy"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/validation"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// RollbackOptions are the options for [Toolkit.Rollback]: upstream's RollbackOptions.
type RollbackOptions struct {
	// Stacks selects the stacks to roll back; the zero Selector selects every stack, those in nested assemblies included, with no expansion.
	Stacks cloudassembly.Selector

	// RoleARN is the role CloudFormation rolls the stacks back with, in place of each stack's execution role; placeholders such as ${AWS::AccountId} are replaced.
	RoleARN string

	// OrphanFailedResources skips the resources that fail a continued rollback, the CLI's --force: CloudFormation picks them, nested stacks' included, and a warning names those it skipped.
	// It can't be combined with OrphanLogicalIDs.
	OrphanFailedResources bool

	// OrphanLogicalIDs are the logical IDs of the resources a continued rollback skips, the CLI's --orphan; a nested stack's resource is <nested stack name>.<logical ID>.
	OrphanLogicalIDs []string

	// NoBootstrapVersionCheck skips checking that each environment's bootstrap stack is at least version 23, which rolling back needs: upstream's validateBootstrapStackVersion false.
	NoBootstrapVersionCheck bool

	// StackEventPollingInterval is how long to wait between reads of a stack's events, and of its status; zero means each one's default, 2 s and 5 s.
	// Upstream's rollback has no such option, and always polls at the defaults (K.3-D8).
	StackEventPollingInterval time.Duration
}

// RollbackResult is what [Toolkit.Rollback] rolled back: upstream's RollbackResult.
type RollbackResult struct {
	// Stacks are the stacks rolled back, or found stable, in the order they were selected.
	Stacks []RolledBackStack
}

// StackRollbackResult is what rolling back did to a stack.
type StackRollbackResult string

const (
	// StackRolledBack means the stack was rolled back.
	StackRolledBack StackRollbackResult = "rolled-back"

	// StackAlreadyStable means nothing was sent: the stack needed no rollback, had an operation in progress, doesn't exist, or is in ROLLBACK_FAILED, from which it can't be rolled back, with a warning to recreate it.
	StackAlreadyStable StackRollbackResult = "already-stable"
)

// RolledBackStack is one stack [Toolkit.Rollback] rolled back, or found stable: upstream's RolledBackStack.
type RolledBackStack struct {
	// StackName is the name the stack is deployed as.
	StackName string

	// Environment is the stack's environment, resolved, so that an environment-agnostic stack's names the account and region it was rolled back in, where upstream's is the manifest's (G.8-D6).
	Environment cloudassembly.Environment

	// StackARN is the stack's ARN, or empty when it doesn't exist.
	StackARN string

	// Result is what rolling back did to the stack.
	Result StackRollbackResult
}

// Rollback produces the cloud assembly from src and rolls back the selected stacks, one at a time, that a failed deployment left paused, or whose rollback failed: upstream's rollback.
//
// The selected stacks' validation findings are checked first, as [Toolkit.Synth] checks them; a selection of no stacks gets CDK_TOOLKIT_E6001 and an empty result.
// Each stack is rolled back in its own span, CDK_TOOLKIT_I6100 to CDK_TOOLKIT_I6000, with deploy.RollbackStack, its deploy role assumed and its execution role, or opts.RoleARN, both with their placeholders replaced, once the environment's bootstrap stack is found to be at least version 23, unless opts.NoBootstrapVersionCheck is set.
// OrphanFailedResources with OrphanLogicalIDs fails with Code "ConflictingRollbackOptions" before the environment is reached.
//
// A stack that fails to roll back gets CDK_TOOLKIT_E6900, and the action fails with a [cdkerr.KindToolkit] error with Code "RollbackFailed" wrapping the stack's error, with upstream's message.
// When no selected stack could be rolled back, it fails with Code "NoRollbackableStacks", and returns no result.
//
// It departs from upstream in four places:
//
//   - each result's environment is resolved (G.8-D6);
//   - when a stack fails, the stacks rolled back until then are returned beside the error, where upstream returns none (K.3-D4);
//   - StackEventPollingInterval is an option of its own (K.3-D8);
//   - a stack's span ends when the stack fails, after CDK_TOOLKIT_E6900, where upstream leaves it open (K.3-D10).
func (t *Toolkit) Rollback(ctx context.Context, src Source, opts RollbackOptions) (*RollbackResult, error) {
	sv := t.services(iohost.ActionRollback)
	a, err := synthAndMeasure(ctx, sv, src, opts.Stacks)
	if err != nil {
		return nil, err
	}
	defer a.Close()
	return t.rollback(ctx, sv, a.Assembly, opts)
}

// rollback rolls back the selected stacks of a, whose messages sv sends with its action, rollback, or deploy when the deploy action's loop rolls a stack back first: upstream's _rollback.
//
// Every message is sent with the caller's action, the work's included, the event monitor's among them, which fixes an upstream defect (K.3-D8, #82): upstream's _rollback sends its own messages, the span's and CDK_TOOLKIT_E6900, with the caller's action, but makes its Deployments for "rollback", so that inside a deploy the work's messages carry "rollback", and no span.
func (t *Toolkit) rollback(ctx context.Context, sv services, a *cloudassembly.Assembly, opts RollbackOptions) (*RollbackResult, error) {
	io := sv.io
	selection, err := selectStacks(a, opts.Stacks)
	if err != nil {
		return nil, err
	}
	if err := validation.Check(ctx, io, a, selection.Stacks, t.failAt); err != nil {
		return nil, err
	}
	res := &RollbackResult{Stacks: []RolledBackStack{}}
	if len(selection.Stacks) == 0 {
		if err := io.Notify(ctx, iohost.ToolkitE6001.Msg("No stacks selected", nil)); err != nil {
			return nil, err
		}
		return res, nil
	}

	p, err := sv.aws(ctx)
	if err != nil {
		return nil, err
	}
	registry := bootstrap.NewRegistry(t.toolkitStackName, io)
	access := awsauth.NewAccess(p, io, registry)
	anyRollbackable := false
	for i, s := range selection.Stacks {
		span, err := iohelper.BeginText(ctx, io, iohelper.SpanRollbackStack, "Rolling back "+s.DisplayName, iohost.StackRollbackProgress{Total: len(selection.Stacks), Current: i + 1, Stack: s})
		if err != nil {
			return res, err
		}
		sio := span.Helper()
		r, env, err := rollbackInEnvironment(ctx, sio, access, registry, s, opts)
		if err != nil {
			nerr := sio.Notify(ctx, iohost.ToolkitE6900.Msg(fmt.Sprintf("\n ❌  %s failed: %s", s.DisplayName, err), iohost.ErrorPayload{Err: err}))
			// The span ends when the stack fails too, under WithoutCancel, since it is cleanup, which fixes an upstream defect (K.3-D10, #82): upstream ends it only on success, so a host timing the stack waits for an end that never comes.
			// Its own error is dropped, as the stack's is returned.
			_, _ = span.End(context.WithoutCancel(ctx), iohost.SpanEnd{})
			if nerr != nil {
				return res, nerr
			}
			return res, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "RollbackFailed", Msg: "Rollback failed (use --force to orphan failing resources)", Err: err}
		}
		if !r.NotRollbackable {
			anyRollbackable = true
		}
		if _, err := span.End(ctx, iohost.SpanEnd{}); err != nil {
			return res, err
		}
		result := StackRolledBack
		if r.NotRollbackable {
			result = StackAlreadyStable
		}
		res.Stacks = append(res.Stacks, RolledBackStack{StackName: s.StackName, Environment: env, StackARN: r.StackARN, Result: result})
	}
	if !anyRollbackable {
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "NoRollbackableStacks", Msg: "No stacks were in a state that could be rolled back"}
	}
	return res, nil
}

// rollbackInEnvironment rolls the stack back with its deploy role assumed and its execution role, or opts.RoleARN, both with their placeholders replaced, after checking the bootstrap stack's version: upstream's Deployments.rollbackStack.
// It returns the stack's environment, resolved, with the result.
func rollbackInEnvironment(ctx context.Context, io *iohelper.Helper, access *awsauth.Access, registry *bootstrap.Registry, s *cloudassembly.Stack, opts RollbackOptions) (*deploy.RolledBack, cloudassembly.Environment, error) {
	// Checked before the environment is reached, as upstream's is; deploy.RollbackStack checks it again.
	if opts.OrphanFailedResources && len(opts.OrphanLogicalIDs) > 0 {
		return nil, cloudassembly.Environment{}, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "ConflictingRollbackOptions", Msg: "Cannot combine --force with --orphan"}
	}
	target, err := access.ForStack(ctx, s, awsauth.ForWriting)
	if err != nil {
		return nil, cloudassembly.Environment{}, err
	}
	if !opts.NoBootstrapVersionCheck {
		version := bootstrap.RollbackVersion
		if err := registry.For(target.Environment, target.Config).ValidateStackVersion(ctx, s.StackName, &version, s.BootstrapStackVersionSSMParameter); err != nil {
			return nil, cloudassembly.Environment{}, err
		}
	}
	role, err := cloudassembly.ResolvePlaceholders(ctx, cmp.Or(opts.RoleARN, s.CloudFormationExecutionRoleARN), access.Placeholders(target.Environment))
	if err != nil {
		return nil, cloudassembly.Environment{}, err
	}
	res, err := deploy.RollbackStack(ctx, deploy.RollbackStackOptions{
		CFN:                   cloudformation.NewFromConfig(target.Config, awsauth.CloudFormationOptions),
		IO:                    io,
		StackName:             s.StackName,
		Artifact:              s,
		RoleARN:               role,
		OrphanFailedResources: opts.OrphanFailedResources,
		OrphanLogicalIDs:      opts.OrphanLogicalIDs,
		PollingInterval:       opts.StackEventPollingInterval,
	})
	return res, target.Environment, err
}
