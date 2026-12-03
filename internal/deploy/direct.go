// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package deploy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"uuid"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
)

// DirectOptions are the options for [Direct].
type DirectOptions struct {
	Target
	StackInputs
}

// Direct deploys opts.Template by CreateStack or UpdateStack, and monitors and waits for the deployment: upstream's directDeployment (G.2).
// It is the step after [Lookup] that takes the place of [Prepare] and [ChangeSet.Execute], with nothing to approve between them and nothing to clean up.
//
// The stack is created when it doesn't exist, and updated otherwise; an update that changes nothing is a no-op with the stack's outputs, as upstream's is.
// A REVIEW_IN_PROGRESS stack, the shell an unexecuted change set leaves, is deleted first when it holds no change sets, and then created; one that holds change sets fails with a [cdkerr.KindDeployment] error with DeploymentCode "StackHasPendingChangeSets", naming them, since they may be someone else's (G.2-D3).
// Upstream sends CreateStack for such a stack, which CloudFormation refuses.
//
// Outside express mode, a stack paused in a failed state (CREATE_FAILED, UPDATE_FAILED or UPDATE_ROLLBACK_FAILED) is returned as [*NeedsRollbackFirst] before anything is sent, when the deployment would roll back, which CloudFormation refuses for such a stack (G.2-D2); upstream sends UpdateStack and fails.
// Without a change set, a replacement can't be seen, so Direct never returns [*ReplacementRequiresRollback], and a paused stack with rollback disabled is updated, as upstream's is.
//
// A new stack is created with its termination protection; an existing one has it set just before the update, as upstream does.
// The events of a new stack are all reported, since every one of them is this deployment's; those of an update are reported from when Direct started, by the local clock, as upstream does (G.2-D5).
// A deployment that fails is diagnosed as [ChangeSet.Execute]'s is.
//
// A stack that describes assets in its metadata, as CDK v1 apps do, fails with a [cdkerr.KindToolkit] error with Code "LegacyAssetsNotSupported", as [Prepare] does (EE-3).
func Direct(ctx context.Context, opts DirectOptions) (Result, error) {
	t := opts.Target
	if err := t.refuseLegacyAssets(); err != nil {
		return nil, err
	}
	name := t.Deployed.Name()
	status := t.Deployed.Status()
	if t.Deployed.Exists() && status.IsReviewInProgress() {
		if err := t.deleteReviewShell(ctx); err != nil {
			return nil, err
		}
	}
	update := t.Deployed.Exists() && !status.IsReviewInProgress()
	if update && !t.Express && status.IsRollbackable() && t.Rollback.enabled(false) {
		return &NeedsRollbackFirst{Reason: NeedsRollbackForRollback, Status: status.Name}, nil
	}

	verb := "creating"
	if update {
		verb = "updating"
	}
	if err := t.IO.Infof(ctx, "%s: %s stack...", name, verb); err != nil {
		return nil, err
	}
	start := time.Now()
	id := uuid.NewV4().String()
	in := opts.StackInputs

	if !update {
		create := &cloudformation.CreateStackInput{
			StackName:             aws.String(name),
			ClientRequestToken:    aws.String("create" + id),
			DeploymentConfig:      t.deploymentConfig(),
			Capabilities:          Capabilities(),
			NotificationARNs:      in.NotificationARNs,
			RollbackConfiguration: in.RollbackConfiguration,
			Parameters:            in.Parameters,
			Tags:                  in.Tags,
			RoleARN:               optional(in.RoleARN),
			TemplateBody:          optional(in.Template.Body),
			TemplateURL:           optional(in.Template.URL),
		}
		if t.TerminationProtection {
			create.EnableTerminationProtection = aws.Bool(true)
		}
		if t.Rollback == RollbackDisabled {
			create.DisableRollback = aws.Bool(true)
		}
		startCtx, err := startContext(ctx)
		if err != nil {
			return nil, err
		}
		out, err := t.CFN.CreateStack(startCtx, create)
		if err != nil {
			return nil, err
		}
		return t.monitor(ctx, monitorOptions{stackARN: aws.ToString(out.StackId), fromStart: true})
	}

	// The termination protection and the update are sent as one unit, as a change set's execution is (G.10-D4).
	startCtx, err := startContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := t.updateTerminationProtection(startCtx); err != nil {
		return nil, err
	}
	upd := &cloudformation.UpdateStackInput{
		StackName:             aws.String(name),
		ClientRequestToken:    aws.String("update" + id),
		DeploymentConfig:      t.deploymentConfig(),
		Capabilities:          Capabilities(),
		NotificationARNs:      in.NotificationARNs,
		RollbackConfiguration: in.RollbackConfiguration,
		Parameters:            in.Parameters,
		Tags:                  in.Tags,
		RoleARN:               optional(in.RoleARN),
		TemplateBody:          optional(in.Template.Body),
		TemplateURL:           optional(in.Template.URL),
	}
	if t.Rollback == RollbackDisabled {
		upd.DisableRollback = aws.Bool(true)
	}
	out, err := t.CFN.UpdateStack(startCtx, upd)
	if apiErr, ok := errors.AsType[smithy.APIError](err); ok && apiErr.ErrorMessage() == "No updates are to be performed." {
		if err := t.IO.Debugf(ctx, "No updates are to be performed for stack %s", name); err != nil {
			return nil, err
		}
		stackARN, _ := t.Deployed.StackID()
		return &Deployed{NoOp: true, StackARN: stackARN, Outputs: t.Deployed.Outputs()}, nil
	}
	if err != nil {
		return nil, err
	}
	return t.monitor(ctx, monitorOptions{stackARN: aws.ToString(out.StackId), since: start, update: true})
}

// deleteReviewShell deletes the stack, a REVIEW_IN_PROGRESS shell, when it holds no change sets, and waits for it to go, under the rule G.1-D8 cleans up such a shell by (G.2-D3).
func (t Target) deleteReviewShell(ctx context.Context) error {
	name := t.Deployed.Name()
	stackARN, _ := t.Deployed.StackID()
	var pending []string
	p := cloudformation.NewListChangeSetsPaginator(t.CFN, &cloudformation.ListChangeSetsInput{StackName: aws.String(stackARN)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, s := range page.Summaries {
			pending = append(pending, aws.ToString(s.ChangeSetName))
		}
	}
	if len(pending) > 0 {
		return deploymentError(fmt.Sprintf("Stack %s is in REVIEW_IN_PROGRESS with change sets waiting to be executed (%s), so it can't be deployed directly; execute or delete them first", name, strings.Join(pending, ", ")), "StackHasPendingChangeSets")
	}
	if err := t.IO.Debugf(ctx, "Deleting stack %s, an empty REVIEW_IN_PROGRESS stack, before creating it", name); err != nil {
		return err
	}
	startCtx, err := startContext(ctx)
	if err != nil {
		return err
	}
	if _, err := t.CFN.DeleteStack(startCtx, &cloudformation.DeleteStackInput{StackName: aws.String(stackARN), ClientRequestToken: aws.String(uuid.NewV4().String())}); err != nil {
		return err
	}
	deleted, err := cfnstack.WaitForDelete(ctx, t.IO, t.CFN, stackARN, t.PollingInterval)
	if err != nil {
		return err
	}
	if deleted != nil && deleted.Status().Name != "DELETE_COMPLETE" {
		return deploymentError(fmt.Sprintf("Failed deleting stack %s, an empty REVIEW_IN_PROGRESS stack (current state: %s)", name, deleted.Status()), "FailedStackCleanupFailed")
	}
	return nil
}

// startContext returns the context to send a request that starts a CloudFormation operation under: once ctx is checked, ctx without its cancellation, so that the request is sent whole and the caller always knows whether the operation started (G.10-D4).
func startContext(ctx context.Context) (context.Context, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return context.WithoutCancel(ctx), nil
}

// optional returns a pointer to s, or nil when it is empty, for a request field to leave out.
func optional(s string) *string {
	if s == "" {
		return nil
	}
	return aws.String(s)
}
