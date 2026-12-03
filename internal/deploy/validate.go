// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package deploy

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"uuid"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/diagnose"
)

// ValidationChangeSetOptions are the options for [ValidationChangeSet].
type ValidationChangeSetOptions struct {
	// Target is the stack: its CFN, IO, Deployed, as [cfnstack.Lookup] returned it, without deleting a failed creation, whose template the change set's description is checked against, Diagnoser and PollingInterval, which bounds the wait for a stack the change set created to be deleted.
	// Its other fields aren't used, since the change set is never executed.
	Target

	// StackInputs are the change set's Template, published already if it was uploaded, Parameters, Tags and RoleARN; its NotificationARNs and RollbackConfiguration aren't sent, as upstream's aren't.
	StackInputs

	// Generated is the stack's template, which the change set's description is checked against with Deployed's template, as [DeployedTemplate] reads it: upstream's options.stack.template.
	// Nil is an empty template.
	Generated *cfntemplate.Object
}

// ValidationChangeSet creates a change set of opts.Template that is never executed, waits for CloudFormation to compute it, has it diagnosed, and always deletes it again, with the stack it created: upstream's createValidationChangeSet, for the validate action's online validation (M.10).
//
// The change set is named cdk-validate-<uuid>, and is an UPDATE when the stack exists, other than as a REVIEW_IN_PROGRESS shell or one being deleted, and a CREATE otherwise, with nested stacks included, as upstream's is.
// A change set that fails, such as CloudFormation's early validation, isn't an error: the report's diagnosis says what was found, as upstream's waitForReport does.
//
// The cleanup is upstream's validation cleanup, not [ChangeSet.Cleanup] (M.10-D3): the change set is deleted by its ARN, without waiting, and the stack is deleted, and waited for, only when it didn't exist in any state before, so that a REVIEW_IN_PROGRESS shell someone else left is kept.
// Each failure is only a warning, as upstream's is.
// The cleanup runs under [context.WithoutCancel] on every way out once the change set was created, as cancelled deployments' does (EG-5); a change set CloudFormation is still computing can't be deleted, and is left, with the warning.
// A host's error from those warnings is joined with the step's error, where upstream's replaces it.
func ValidationChangeSet(ctx context.Context, opts ValidationChangeSetOptions) (_ diagnose.Report, err error) {
	t := opts.Target
	env := newChangeSetEnv(t.Deployed)
	name := t.Deployed.Name()
	id := uuid.NewV4().String()
	csName := "cdk-validate-" + id
	// The deployed template is read before the change set is created, so that a failure to read it leaves nothing to clean up.
	deployed, err := DeployedTemplate(ctx, t.Deployed)
	if err != nil {
		return diagnose.Report{}, err
	}
	in := &cloudformation.CreateChangeSetInput{
		StackName:           aws.String(name),
		ChangeSetName:       aws.String(csName),
		ChangeSetType:       env.changeSetType(),
		Description:         aws.String("CDK Changeset for validation " + id),
		ClientToken:         aws.String("validate" + id),
		Parameters:          opts.Parameters,
		IncludeNestedStacks: aws.Bool(true),
		RoleARN:             optional(opts.RoleARN),
		Tags:                opts.Tags,
		Capabilities:        Capabilities(),
		TemplateBody:        optional(opts.Template.Body),
		TemplateURL:         optional(opts.Template.URL),
	}
	startCtx, err := startContext(ctx)
	if err != nil {
		return diagnose.Report{}, err
	}
	out, err := t.CFN.CreateChangeSet(startCtx, in)
	if err != nil {
		return diagnose.Report{}, err
	}
	stackID := cmp.Or(aws.ToString(out.StackId), name)
	changeSetID := cmp.Or(aws.ToString(out.Id), csName)
	defer func() {
		if cerr := cleanupValidation(ctx, t, stackID, changeSetID, env.existedBefore); cerr != nil {
			err = errors.Join(err, cerr)
		}
	}()
	return diagnose.NewDescriber(t.CFN, t.IO, stackID, changeSetID, diagnose.Templates{Deployed: deployed, Generated: opts.Generated}).WaitForReport(ctx, t.Diagnoser)
}

// cleanupValidation deletes the validation's change set, and, unless the stack existed before, the stack and waits for it, each failure a warning: the finally of upstream's createValidationChangeSet (M.10-D3).
// It returns only a host's error from a warning.
func cleanupValidation(ctx context.Context, t Target, stackID, changeSetID string, existedBefore bool) error {
	ctx = context.WithoutCancel(ctx)
	var errs []error
	warn := func(format string, err error) {
		errs = append(errs, t.IO.Warnf(ctx, format, err))
	}
	if err := deleteChangeSet(ctx, t, stackID, changeSetID); err != nil {
		warn("Failed to clean up validation change set: %v", err)
	}
	if !existedBefore {
		if _, err := t.CFN.DeleteStack(ctx, &cloudformation.DeleteStackInput{StackName: aws.String(stackID), ClientRequestToken: aws.String(uuid.NewV4().String())}); err != nil {
			warn("Failed to clean up REVIEW_IN_PROGRESS stack: %v", err)
		}
		// Waited for even when the deletion wasn't accepted, as upstream's is, so that the next operation doesn't find the shell being deleted.
		if _, err := cfnstack.WaitForDelete(ctx, t.IO, t.CFN, stackID, t.PollingInterval); err != nil {
			warn("Failed to wait for REVIEW_IN_PROGRESS stack cleanup: %v", err)
		}
	}
	return errors.Join(errs...)
}

// deleteChangeSet asks CloudFormation to delete the change set, without waiting for it to go: upstream's cleanupOldChangeset.
func deleteChangeSet(ctx context.Context, t Target, stackNameOrARN, changeSetNameOrARN string) error {
	if err := t.IO.Debugf(ctx, "Removing existing change set with name %s if it exists", changeSetNameFromARN(changeSetNameOrARN)); err != nil {
		return err
	}
	_, err := t.CFN.DeleteChangeSet(ctx, &cloudformation.DeleteChangeSetInput{StackName: aws.String(stackNameOrARN), ChangeSetName: aws.String(changeSetNameOrARN)})
	return err
}

// changeSetNameFromARN returns the name in a change set's ARN, arn:...:changeSet/<name>/<id>, or s when it isn't an ARN: upstream's changeSetNameFromArn.
func changeSetNameFromARN(s string) string {
	if !strings.HasPrefix(s, "arn:") {
		return s
	}
	_, resource, _ := strings.Cut(s, "/")
	name, _, _ := strings.Cut(resource, "/")
	return name
}

// changeSetEnv is what a change set that is never executed knows of its stack before it is created: the part of upstream's prepareChangeSetEnv that reads the stack looked up, which the validation's change set and J.6's diff change set share (M.10-D2).
type changeSetEnv struct {
	// exists is whether the stack exists, other than as a REVIEW_IN_PROGRESS shell a change set that was never executed left, or as one being deleted, so that the change set updates it.
	exists bool

	// existedBefore is whether the stack existed in any state, so that cleaning up mustn't delete it.
	existedBefore bool
}

// newChangeSetEnv returns the change-set environment of deployed, as [cfnstack.Lookup] returned it.
func newChangeSetEnv(deployed *cfnstack.Stack) changeSetEnv {
	status := deployed.Status()
	return changeSetEnv{
		exists:        deployed.Exists() && !status.IsReviewInProgress() && status.Name != "DELETE_IN_PROGRESS",
		existedBefore: deployed.Exists(),
	}
}

// changeSetType returns UPDATE for a stack that exists, and CREATE otherwise.
func (e changeSetEnv) changeSetType() types.ChangeSetType {
	if e.exists {
		return types.ChangeSetTypeUpdate
	}
	return types.ChangeSetTypeCreate
}
