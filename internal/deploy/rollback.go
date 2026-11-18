// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package deploy

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/stackevents"
)

// maxRollbackPasses is how many times [RollbackStack] starts or continues a rollback before it gives up, as upstream's.
const maxRollbackPasses = 10

// rollbackHint ends the error of a rollback that failed, as upstream's does.
const rollbackHint = " (fix problem and retry, or orphan these resources using --orphan or --force)"

// RollbackStackOptions are the options for [RollbackStack] (G.7-D1).
type RollbackStackOptions struct {
	// CFN is the CloudFormation client of the stack's environment, with the credentials to roll it back.
	CFN CloudFormation

	// IO is where the rollback sends its messages.
	IO *iohelper.Helper

	// StackName is the name the stack is deployed as.
	StackName string

	// Artifact is the stack's cloud assembly artifact, whose metadata names each event's construct; it may be nil.
	Artifact *cloudassembly.Stack

	// RoleARN is the role CloudFormation rolls back with, its placeholders replaced; empty leaves it out, so that the stack's role is used.
	RoleARN string

	// OrphanFailedResources has a continued rollback skip the resources that fail it, by sending ForceRollback, which leaves CloudFormation to pick them, nested stacks' included: upstream's orphanFailedResources and the CLI's --force.
	OrphanFailedResources bool

	// OrphanLogicalIDs are the logical IDs of resources a continued rollback skips, upstream's orphanLogicalIds and the CLI's --orphan; a nested stack's resource is <nested stack name>.<logical ID>, as CloudFormation takes it.
	OrphanLogicalIDs []string

	// PollingInterval is how long to wait between reads of the stack's events, and of its status; zero means each one's default, 2 s and 5 s.
	PollingInterval time.Duration
}

// RolledBack is what came of [RollbackStack]: upstream's RollbackStackResult.
type RolledBack struct {
	// StackARN is the stack's ARN, or empty when the stack doesn't exist.
	StackARN string

	// NotRollbackable says the stack's status called for no rollback, or was ROLLBACK_FAILED, from which a stack can't be rolled back, so nothing was sent.
	NotRollbackable bool
}

// RollbackStack rolls back a stack that a failed deployment left paused, or whose rollback failed: upstream's Deployments.rollbackStack (G.7).
// The caller has accessed the environment for mutation and checked the bootstrap stack's version, as upstream's rollbackStack does first.
//
// It looks the stack up and, by its status, starts a rollback with RollbackStack (CREATE_FAILED, UPDATE_FAILED) or continues one with ContinueUpdateRollback (UPDATE_ROLLBACK_FAILED), skipping opts.OrphanLogicalIDs, or, with opts.OrphanFailedResources, sending ForceRollback, so that CloudFormation skips the resources whose rollback failed; then it monitors the stack's events and waits for the stack.
// After a forced pass it warns which resources CloudFormation skipped, by their logical IDs, a nested stack's qualified by its parents', as <parent logical ID>.<logical ID>, as upstream does.
// With opts.OrphanFailedResources it continues again while the rollback fails, up to ten passes in all, then fails with a [cdkerr.KindToolkit] error with Code "RollbackStalled".
// A stack in any other status, one that doesn't exist included, isn't rolled back: the result says it is not rollbackable, with a warning.
//
// A rollback that doesn't end ROLLBACK_COMPLETE or UPDATE_ROLLBACK_COMPLETE fails with a [cdkerr.KindDeployment] error whose message is the resources' failures, or the stack's status, with upstream's advice, and whose DeploymentCode is the root cause's error code, or "RollbackFailed".
// A cancelled wait returns an error wrapping ctx's, not a deployment error, and the rollback carries on in CloudFormation (G.10-D1, G.10-D2); the requests that start or continue a rollback are sent whole once begun (G.10-D4).
//
// It departs from upstream in five places:
//
//   - success is the stack's final status, where upstream counts a rollback the monitor saw no failure of as a success, whatever status it ends in (G.7-D2);
//   - the events are read from the local clock before the request, where upstream reads them from after it, losing the first (G.7-D3);
//   - a forced pass that skipped nothing and still failed isn't followed by another, and the rollback fails with its error, where upstream sends the same request nine more times (G.7-D4, as revised);
//     what it skipped is read from the events the monitor read, so a pass whose skip events it missed, because a read of them failed (CDK_TOOLKIT_E5500, CDK_TOOLKIT_W5500) or a nested stack's events weren't read yet, counts as one that skipped nothing, and the rollback stops though another pass might have finished it;
//   - opts.OrphanLogicalIDs given for a stack that must be rolled back first are skipped in a continued rollback if the first ends UPDATE_ROLLBACK_FAILED, where upstream ignores them (G.7-D5);
//   - a stack that doesn't exist is not rollbackable, where upstream fails (G.7-D6).
func RollbackStack(ctx context.Context, opts RollbackStackOptions) (*RolledBack, error) {
	name, io := opts.StackName, opts.IO
	if opts.OrphanFailedResources && len(opts.OrphanLogicalIDs) > 0 {
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "ConflictingRollbackOptions", Msg: "Cannot combine --force with --orphan"}
	}
	skip := opts.OrphanLogicalIDs
	orphansSent := len(skip) == 0
	for range maxRollbackPasses {
		stack, err := cfnstack.Lookup(ctx, opts.CFN, name, false)
		if err != nil {
			return nil, err
		}
		stackARN, _ := stack.StackID()
		status := stack.Status()
		var start time.Time
		forced := false // this pass continues the rollback with ForceRollback
		switch status.RollbackChoice() {
		case cfnstack.RollbackNone:
			if err := io.Warnf(ctx, "Stack %s does not need a rollback: %s", name, status); err != nil {
				return nil, err
			}
			return &RolledBack{StackARN: stackARN, NotRollbackable: true}, nil
		case cfnstack.RollbackFailed:
			if err := io.Warnf(ctx, "Stack %s failed creation and rollback. This state cannot be rolled back. You can recreate this stack by running 'cdk deploy'.", name); err != nil {
				return nil, err
			}
			return &RolledBack{StackARN: stackARN, NotRollbackable: true}, nil
		case cfnstack.RollbackStart:
			if err := io.Debugf(ctx, "Initiating rollback of stack %s", name); err != nil {
				return nil, err
			}
			startCtx, err := startContext(ctx)
			if err != nil {
				return nil, err
			}
			start = time.Now()
			// Retaining what the failed update created, except on a creation, is the better default; upstream's API defaults otherwise only for compatibility.
			if _, err := opts.CFN.RollbackStack(startCtx, &cloudformation.RollbackStackInput{StackName: aws.String(stackARN), RoleARN: optional(opts.RoleARN), ClientRequestToken: aws.String(uuid.NewV4().String()), RetainExceptOnCreate: aws.Bool(true)}); err != nil {
				return nil, err
			}
		case cfnstack.RollbackContinueUpdate:
			// Only the resources named to skip are listed up front; those a forced rollback skips are reported once it has.
			described := ""
			if len(skip) > 0 {
				described = " (orphaning: " + strings.Join(skip, ", ") + ")"
			}
			if err := io.Warnf(ctx, "Continuing rollback of stack %s%s", name, described); err != nil {
				return nil, err
			}
			in := &cloudformation.ContinueUpdateRollbackInput{StackName: aws.String(stackARN), ClientRequestToken: aws.String(uuid.NewV4().String()), RoleARN: optional(opts.RoleARN)}
			if opts.OrphanFailedResources {
				// CloudFormation refuses ForceRollback with ResourcesToSkip, which the conflict check above keeps empty.
				in.ForceRollback, forced = aws.Bool(true), true
			} else {
				in.ResourcesToSkip = skip
			}
			startCtx, err := startContext(ctx)
			if err != nil {
				return nil, err
			}
			start = time.Now()
			if _, err := opts.CFN.ContinueUpdateRollback(startCtx, in); err != nil {
				return nil, err
			}
			orphansSent = true
		}

		final, skipped, failure, err := watchRollback(ctx, opts, stackARN, start, status.Name)
		if err != nil {
			return nil, err
		}
		if opts.OrphanFailedResources && len(skipped) > 0 {
			if err := io.Warnf(ctx, "Resources orphaned while rolling back stack %s: %s", name, strings.Join(skippedResourceIDs(skipped), ", ")); err != nil {
				return nil, err
			}
		}
		if failure == nil {
			return &RolledBack{StackARN: stackARN}, nil
		}
		// A forced pass that skipped nothing would fail the same way again (G.7-D4, as revised).
		if forced && len(skipped) == 0 {
			return nil, failure
		}
		if final.RollbackChoice() == cfnstack.RollbackContinueUpdate && (opts.OrphanFailedResources || !orphansSent) {
			continue
		}
		return nil, failure
	}
	return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "RollbackStalled", Msg: "Rollback did not finish after a large number of iterations; stopping because it looks like we're not making progress anymore. You can retry if rollback was progressing as expected."}
}

// watchRollback monitors the stack's events from start and waits for its rollback, which left the status left, and returns the stack's final status, the resources CloudFormation skipped, and the error of a rollback that failed, or nil when it succeeded.
// It returns err only for a wait that couldn't finish, as when ctx is done.
func watchRollback(ctx context.Context, opts RollbackStackOptions, stackARN string, start time.Time, left string) (final cfnstack.StackStatus, skipped []stackevents.SkippedResource, failure error, err error) {
	m := stackevents.NewMonitor(opts.CFN, opts.IO, stackevents.MonitorOptions{Stack: opts.Artifact, StackARN: stackARN, Since: start, PollingInterval: opts.PollingInterval})
	if err := m.Start(ctx); err != nil {
		return final, nil, nil, err
	}
	stack, waitErr := cfnstack.Stabilize(ctx, opts.IO, opts.CFN, stackARN, cfnstack.StabilizeOptions{PollingInterval: opts.PollingInterval, LeftStatus: left})
	res, stopErr := m.Stop(ctx)
	if waitErr != nil {
		return final, nil, nil, waitErr
	}
	if stopErr != nil {
		return final, nil, nil, stopErr
	}
	skipped = res.SkippedResources
	var messages []string
	code := ""
	if res.Errors != nil {
		messages, code = res.Errors.Messages(), res.Errors.RootCauseErrorCode()
	}
	if stack == nil {
		msg := "Stack deploy failed (the stack disappeared while we were rolling it back)"
		if len(messages) > 0 {
			msg += ": " + strings.Join(messages, ", ")
		}
		return final, skipped, deploymentError(msg+rollbackHint, cmp.Or(code, "RollbackFailed")), nil
	}
	final = stack.Status()
	if final.IsRollbackSuccess() {
		return final, skipped, nil, nil
	}
	msg := strings.Join(messages, ", ")
	if msg == "" {
		msg = fmt.Sprintf("Rollback of stack %s ended in %s", opts.StackName, final)
	}
	return final, skipped, deploymentError(msg+rollbackHint, cmp.Or(code, "RollbackFailed")), nil
}

// skippedResourceIDs returns the logical IDs of the skipped resources, each qualified by the logical IDs of the nested stacks it is in: upstream's skippedResourceIds.
func skippedResourceIDs(skipped []stackevents.SkippedResource) []string {
	ids := make([]string, len(skipped))
	for i, r := range skipped {
		ids[i] = strings.Join(append(slices.Clone(r.ParentStackLogicalIDs), r.LogicalResourceID), ".")
	}
	return ids
}
