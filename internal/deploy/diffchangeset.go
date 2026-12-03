// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package deploy

import (
	"cmp"
	"context"
	"errors"
	"uuid"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/diagnose"
)

// DiffChangeSetOptions are the options for [DiffChangeSet].
type DiffChangeSetOptions struct {
	// Target is the stack: its CFN, through the deploy role, IO, Deployed, as [cfnstack.Lookup] returned it, without deleting a failed creation, Artifact, Diagnoser and PollingInterval, which bounds the waits of the cleanup.
	// Its other fields aren't used, since the change set is never executed.
	Target

	// StackInputs are the change set's Template, published already if it was uploaded, Parameters, Tags and RoleARN; its NotificationARNs and RollbackConfiguration aren't sent, as upstream's aren't.
	StackInputs

	// Name is the change set's name; empty means cdk-diff-change-set-<uuid>.
	Name string

	// ImportExistingResources has CloudFormation import resources that already exist, rather than fail to create them.
	ImportExistingResources bool

	// ResourcesToImport, when not nil, makes the change set an IMPORT of these resources, without nested stacks, as a deployment's import leaves them out.
	ResourcesToImport []types.ResourceToImport

	// Templates are the deployed template the diff compares against, upstream's deployedTemplate, and the stack's template, which the change set's description is checked against, so that a description that would hide a difference between them is completed.
	Templates diagnose.Templates
}

// DiffChangeSet creates a change set of opts.Template that is never executed, waits for CloudFormation to compute it, and has it checked: upstream's createDiffChangeSet, without its fallback, which is the caller's (J.6-D7).
//
// It returns the change set, whose [ChangeSet.Description] is as CloudFormation described it, with and without property values, merged, with every page of its changes.
// The caller deletes it with [ChangeSet.Cleanup] once it has read what it needs, the change sets CloudFormation created for the stack's nested stacks included, since deleting a change set created with IncludeNestedStacks deletes every change set of its hierarchy; upstream deletes the change set before it describes the nested ones, which then may already be gone (#76).
// The change set is an UPDATE when the stack exists, other than as a REVIEW_IN_PROGRESS shell or one being deleted, and a CREATE otherwise, with nested stacks included, as upstream's is, unless it imports; a change set of the same name is deleted first when the stack exists, without waiting, as upstream's is.
// A change set that can't be executed fails with its diagnosis' error, after the warning "Change set <ID> failed: <error>", as upstream's does; a wait cut short by ctx sends no such warning.
//
// On every other way out once the change set was created, DiffChangeSet deletes it itself, with [ChangeSet.CleanupOrWarn].
// Either way it is deleted by [ChangeSet.Cleanup], as a deployment's is (G.1-D8), which fixes an upstream defect (J.6-D7, #76): the stack it created is deleted only when no change sets are left on it, where upstream deletes the stack whenever it didn't count as existing, so that a REVIEW_IN_PROGRESS stack holding a change set someone prepared, such as cdk deploy --method=prepare-change-set of a new stack, loses it.
// A cleanup that fails, as it does for a change set CloudFormation is still computing when ctx is done, is a warning naming what is left, not an error, as a failed deployment's is (G.10-D5).
// With opts.ResourcesToImport, the change set is an IMPORT, as upstream's diff of a migration is, and leaves out the nested stacks, as a deployment's import does, where upstream's includes them.
func DiffChangeSet(ctx context.Context, opts DiffChangeSetOptions) (_ *ChangeSet, err error) {
	t := opts.Target
	env := newChangeSetEnv(t.Deployed)
	name := t.Deployed.Name()
	id := uuid.NewV4().String()
	csName := cmp.Or(opts.Name, "cdk-diff-change-set-"+id)
	if err := t.IO.Infof(ctx, "Hold on while we create a read-only change set to get a diff with accurate replacement information (use --method=template to use a less accurate but faster template-only diff)\n"); err != nil {
		return nil, err
	}
	if env.exists {
		if err := deleteChangeSet(ctx, t, name, csName); err != nil {
			return nil, err
		}
	}
	if err := t.IO.Debugf(ctx, "Attempting to create ChangeSet with name %s for stack %s", csName, name); err != nil {
		return nil, err
	}
	in := &cloudformation.CreateChangeSetInput{
		StackName:           aws.String(name),
		ChangeSetName:       aws.String(csName),
		ChangeSetType:       env.changeSetType(),
		Description:         aws.String("CDK Changeset for diff " + id),
		ClientToken:         aws.String("diff" + id),
		TemplateURL:         optional(opts.Template.URL),
		TemplateBody:        optional(opts.Template.Body),
		Parameters:          opts.Parameters,
		IncludeNestedStacks: aws.Bool(true),
		RoleARN:             optional(opts.RoleARN),
		Tags:                opts.Tags,
		Capabilities:        Capabilities(),
	}
	if opts.ImportExistingResources {
		in.ImportExistingResources = aws.Bool(true)
	}
	if opts.ResourcesToImport != nil {
		in.ChangeSetType = types.ChangeSetTypeImport
		in.ResourcesToImport = opts.ResourcesToImport
		in.IncludeNestedStacks = nil
	}
	startCtx, err := startContext(ctx)
	if err != nil {
		return nil, err
	}
	out, err := t.CFN.CreateChangeSet(startCtx, in)
	if err != nil {
		return nil, err
	}
	stackID := cmp.Or(aws.ToString(out.StackId), name)
	changeSetID := cmp.Or(aws.ToString(out.Id), csName)
	c := &ChangeSet{t: t, id: id, owned: true, update: env.exists, created: !env.existedBefore, description: &cloudformation.DescribeChangeSetOutput{StackId: aws.String(stackID), ChangeSetId: aws.String(changeSetID)}}
	defer func() {
		if err == nil {
			return
		}
		if werr := c.CleanupOrWarn(ctx); werr != nil {
			err = errors.Join(err, werr)
		}
	}()
	if err := t.IO.Debugf(ctx, "Initiated creation of changeset: %s; waiting for it to finish creating...", aws.ToString(out.Id)); err != nil {
		return nil, err
	}
	report, err := diagnose.NewDescriber(t.CFN, t.IO, stackID, changeSetID, opts.Templates).WaitAndCheck(ctx, t.Diagnoser)
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		if werr := t.IO.Warnf(ctx, "Change set %s failed: %v", changeSetID, err); werr != nil {
			return nil, errors.Join(err, werr)
		}
		return nil, err
	}
	c.description = report.ChangeSet
	return c, nil
}

// CleanupOrWarn deletes the change set as [ChangeSet.Cleanup] does, and when that fails, as it does for a change set CloudFormation is still computing, warns naming what is left, the change set and, for a new stack, the REVIEW_IN_PROGRESS stack it created, rather than failing, as a failed deployment's cleanup warns (G.10-D5).
// It returns only a host's error from the warning.
func (c *ChangeSet) CleanupOrWarn(ctx context.Context) error {
	err := c.Cleanup(ctx)
	if err == nil {
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	if c.created {
		return c.t.IO.Warnf(ctx, "Could not delete change set %s, so it is left on stack %s, which it created in REVIEW_IN_PROGRESS; delete the stack: %v", c.ARN(), c.t.Deployed.Name(), err)
	}
	return c.t.IO.Warnf(ctx, "Could not delete change set %s, so it is left on stack %s; delete it, or it goes when a change set is next executed on the stack: %v", c.ARN(), c.t.Deployed.Name(), err)
}
