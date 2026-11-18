// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package diagnose

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
)

// pollInterval is how often a change set is described while it is waited for, as upstream's waitFor does.
const pollInterval = 5 * time.Second

// incompletePropertyValues is the start of what CloudFormation puts in a change set's reason when it left data out of a description requested with IncludePropertyValues, naming the resources it gave up on (aws-cdk-cli#1780 upstream).
// The status is CREATE_COMPLETE either way, so this is the only sign.
const incompletePropertyValues = "[WARN] --include-property-values option can return incomplete ChangeSet data"

// Describer describes one change set: upstream's ChangeSetDescriber.
type Describer struct {
	cfn                cloudformation.DescribeChangeSetAPIClient
	io                 *iohelper.Helper
	stack, changeSet   string
	stackDisplay, name string
	templates          Templates
}

// Templates are the templates a change set goes from and to: upstream's ChangeSetTemplates.
// A nil template is an empty one.
type Templates struct {
	// Deployed is the deployed template the change set goes from.
	Deployed *cfntemplate.Object

	// Generated is the template the change set was created from.
	Generated *cfntemplate.Object
}

// Report is a change set, described, and its diagnosis.
type Report struct {
	ChangeSet *cloudformation.DescribeChangeSetOutput
	Diagnosis Diagnosis
}

// NewDescriber returns a describer of the change set named by changeSetNameOrARN, of the stack named by stackNameOrARN; ARNs are better.
// The templates are the ones the change set goes from and to, which a description of it is checked against, as [Describer.DescribeCurrentState] says.
// They are required, as upstream's are since aws-cdk-cli#2045, so that no description with property values skips the check; [Describer.WaitForGone] reads neither, so a describer used only for it may have none.
func NewDescriber(cfn cloudformation.DescribeChangeSetAPIClient, io *iohelper.Helper, stackNameOrARN, changeSetNameOrARN string, templates Templates) *Describer {
	return &Describer{cfn: cfn, io: io, stack: stackNameOrARN, changeSet: changeSetNameOrARN, stackDisplay: nameFromARN(stackNameOrARN), name: nameFromARN(changeSetNameOrARN), templates: templates}
}

// WaitForSettled waits for the change set to stop being created, and describes it.
// A change set that failed is described like any other.
// When ctx is done it returns an error that names the change set and its stack and wraps ctx's error (G.10).
func (d *Describer) WaitForSettled(ctx context.Context) (*cloudformation.DescribeChangeSetOutput, error) {
	if err := d.io.Debugf(ctx, "Waiting for changeset %s on stack %s to finish creating...", d.name, d.stackDisplay); err != nil {
		return nil, err
	}
	for {
		current, err := d.DescribeCurrentState(ctx)
		if err != nil {
			return nil, d.cancelled(ctx, err)
		}
		if current.Status != types.ChangeSetStatusCreatePending && current.Status != types.ChangeSetStatusCreateInProgress {
			return current, nil
		}
		if err := d.io.Debugf(ctx, "Changeset %s on stack %s is still creating", d.name, d.stackDisplay); err != nil {
			return nil, err
		}
		if err := sleep(ctx, pollInterval); err != nil {
			return nil, d.cancelled(ctx, err)
		}
	}
}

// WaitForReport waits for the change set to settle, and has it diagnosed.
func (d *Describer) WaitForReport(ctx context.Context, diagnoser *Diagnoser) (Report, error) {
	cs, err := d.WaitForSettled(ctx)
	if err != nil {
		return Report{}, err
	}
	return Report{ChangeSet: cs, Diagnosis: diagnoser.ChangeSet(ctx, ChangeSetFromDescription(cs), ChangeSetOptions{})}, nil
}

// WaitAndCheck waits for the change set to settle, and fails with its diagnosis' error when anything is wrong with it: upstream's waitAndThrowOnProblem.
// The change set it returns can be executed, or has no changes.
func (d *Describer) WaitAndCheck(ctx context.Context, diagnoser *Diagnoser) (Report, error) {
	r, err := d.WaitForReport(ctx, diagnoser)
	if err != nil {
		return Report{}, err
	}
	return r, r.Diagnosis.Err()
}

// DescribeForExecution describes the change set as it is now, without waiting, and fails with its diagnosis' error unless it can be executed.
// It is for a change set an earlier command created, maybe not ours, on which blocking would be wrong.
func (d *Describer) DescribeForExecution(ctx context.Context, diagnoser *Diagnoser) (Report, error) {
	cs, err := d.DescribeCurrentState(ctx)
	if err != nil {
		return Report{}, err
	}
	diag := diagnoser.ChangeSet(ctx, ChangeSetFromDescription(cs), ChangeSetOptions{RequireExecutable: true})
	return Report{ChangeSet: cs, Diagnosis: diag}, diag.Err()
}

// WaitForGone waits for the change set to be deleted, or not to exist.
//
// A change set that failed to delete fails with a [cdkerr.KindDeployment] error with DeploymentCode "ChangeSetDeleteFailed" and CloudFormation's reason.
// Upstream counts it as gone, and deploy then fails to create a change set of the same name (G.1-D5).
// When ctx is done it returns an error that names the change set and its stack and wraps ctx's error (G.10).
func (d *Describer) WaitForGone(ctx context.Context) error {
	if err := d.io.Debugf(ctx, "Waiting for changeset %s on stack %s to finish deleting...", d.name, d.stackDisplay); err != nil {
		return err
	}
	for {
		out, err := d.cfn.DescribeChangeSet(ctx, &cloudformation.DescribeChangeSetInput{StackName: aws.String(d.stack), ChangeSetName: aws.String(d.changeSet)})
		if _, ok := errors.AsType[*types.ChangeSetNotFoundException](err); ok {
			return nil
		}
		if err != nil {
			return d.cancelled(ctx, err)
		}
		switch out.Status {
		case types.ChangeSetStatusDeleteComplete:
			return nil
		case types.ChangeSetStatusDeleteFailed:
			return &cdkerr.Error{Kind: cdkerr.KindDeployment, Code: "DeploymentError", DeploymentCode: "ChangeSetDeleteFailed", Msg: fmt.Sprintf("Change set %s on stack %s failed to delete: %s", d.name, d.stackDisplay, aws.ToString(out.StatusReason))}
		}
		if err := sleep(ctx, pollInterval); err != nil {
			return d.cancelled(ctx, err)
		}
	}
}

// cancelled returns, when ctx is done, an error for a wait on the change set that ctx cut short, wrapping ctx's error, and err otherwise, so that a describe that failed because ctx was done reads as the cancellation it was.
func (d *Describer) cancelled(ctx context.Context, err error) error {
	if ctx.Err() == nil {
		return err
	}
	return fmt.Errorf("waiting for change set %s on stack %s: %w", d.name, d.stackDisplay, ctx.Err())
}

// DescribeCurrentState describes the change set as it is now, without waiting for it to settle, with IncludePropertyValues and every page of its changes.
//
// Such a description doesn't always list every change, and the diff takes a difference between the templates in a value resolved at deploy time that the change set doesn't mention as no change.
// So in two cases the change set is described again without property values, and what the first description left out is put back:
//   - CloudFormation says in the reason that it left data out (aws-cdk-cli#1780);
//   - the change set was created, and its description would hide a difference between the describer's templates, as [cfndiff.PropertiesHiddenByChangeSet] finds, since CloudFormation can leave out, without a warning, a change to a string holding JSON that only gains a key (aws-cdk-cli#2036).
//
// The second check costs a description only when a difference between the templates would otherwise be hidden.
func (d *Describer) DescribeCurrentState(ctx context.Context) (*cloudformation.DescribeChangeSetOutput, error) {
	detailed, err := d.describe(ctx, true)
	if err != nil {
		return nil, err
	}
	// A change set being created has no changes yet, so nothing can be missing.
	if detailed.Status == types.ChangeSetStatusCreatePending || detailed.Status == types.ChangeSetStatusCreateInProgress {
		return detailed, nil
	}
	if strings.Contains(aws.ToString(detailed.StatusReason), incompletePropertyValues) {
		if err := d.io.Debugf(ctx, "Changeset %s on stack %s was described with incomplete data (%s); describing it again without property values to recover what was dropped", d.name, d.stackDisplay, aws.ToString(detailed.StatusReason)); err != nil {
			return nil, err
		}
	} else {
		hides, err := d.hidesTemplateDifferences(ctx, detailed)
		if err != nil {
			return nil, err
		}
		if !hides {
			return detailed, nil
		}
	}
	plain, err := d.describe(ctx, false)
	if err != nil {
		return nil, err
	}
	return mergeDescriptions(detailed, plain), nil
}

// hidesTemplateDifferences reports whether the description would hide a difference between the describer's templates, and names them at debug level when it would: upstream's hidesTemplateDifferences.
// Only a created change set can hide anything.
func (d *Describer) hidesTemplateDifferences(ctx context.Context, description *cloudformation.DescribeChangeSetOutput) (bool, error) {
	if description.Status != types.ChangeSetStatusCreateComplete {
		return false, nil
	}
	hidden := cfndiff.PropertiesHiddenByChangeSet(d.templates.Deployed, d.templates.Generated, description)
	if len(hidden) == 0 {
		return false, nil
	}
	names := make([]string, len(hidden))
	for i, p := range hidden {
		names[i] = p.LogicalID + "." + p.Property
	}
	return true, d.io.Debugf(ctx, "Changeset %s on stack %s did not mention the template differences of %s; describing it again without property values", d.name, d.stackDisplay, strings.Join(names, ", "))
}

// describe describes the change set once, with every page of its changes.
func (d *Describer) describe(ctx context.Context, includePropertyValues bool) (*cloudformation.DescribeChangeSetOutput, error) {
	return describeAllPages(ctx, d.cfn, d.stack, d.changeSet, includePropertyValues)
}

// describeAllPages describes the change set changeSet of stack once, with every page of its changes, so that no caller takes a resource missing from a truncated list as unchanged: upstream's describeAllChangeSetPages.
// A change set to show is described by a [Describer], since a description with property values can leave changes out, and only the describer puts them back; described without property values, a change set lists every change, which is enough for a caller that only needs which resources change.
func describeAllPages(ctx context.Context, cfn cloudformation.DescribeChangeSetAPIClient, stack, changeSet string, includePropertyValues bool) (*cloudformation.DescribeChangeSetOutput, error) {
	out, err := cfn.DescribeChangeSet(ctx, &cloudformation.DescribeChangeSetInput{StackName: aws.String(stack), ChangeSetName: aws.String(changeSet), IncludePropertyValues: aws.Bool(includePropertyValues)})
	if err != nil {
		return nil, err
	}
	for token := out.NextToken; token != nil; {
		page, err := cfn.DescribeChangeSet(ctx, &cloudformation.DescribeChangeSetInput{
			StackName:             aws.String(cmp.Or(aws.ToString(out.StackId), stack)),
			ChangeSetName:         aws.String(cmp.Or(aws.ToString(out.ChangeSetId), changeSet)),
			NextToken:             token,
			IncludePropertyValues: aws.Bool(includePropertyValues),
		})
		if err != nil {
			return nil, err
		}
		out.Changes = append(out.Changes, page.Changes...)
		if aws.ToString(page.NextToken) == aws.ToString(token) {
			break
		}
		token = page.NextToken
	}
	out.NextToken = nil
	return out, nil
}

// mergeDescriptions puts back into a description made with IncludePropertyValues the resource changes and details CloudFormation dropped from it, taken from one made without.
// The reason is the plain description's, because the detailed one's is the warning, which would hide the real reason, such as the AWS::EarlyValidation that says why a change set failed.
func mergeDescriptions(detailed, plain *cloudformation.DescribeChangeSetOutput) *cloudformation.DescribeChangeSetOutput {
	changes := make([]types.Change, len(detailed.Changes))
	byLogicalID := map[string]*types.Change{}
	for i, c := range detailed.Changes {
		changes[i] = c
		if c.ResourceChange != nil {
			rc := *c.ResourceChange
			changes[i].ResourceChange = &rc
			if id := aws.ToString(rc.LogicalResourceId); id != "" {
				byLogicalID[id] = &changes[i]
			}
		}
	}
	var restored []types.Change
	for _, c := range plain.Changes {
		id := ""
		if c.ResourceChange != nil {
			id = aws.ToString(c.ResourceChange.LogicalResourceId)
		}
		if id == "" {
			// It can't be matched without a logical ID; leaving it out is better than adding it twice.
			continue
		}
		existing := byLogicalID[id]
		if existing == nil {
			restored = append(restored, c)
			continue
		}
		details := existing.ResourceChange.Details
		for _, detail := range c.ResourceChange.Details {
			if !containsChange(existing.ResourceChange.Details, detail) {
				details = append(details, detail)
			}
		}
		existing.ResourceChange.Details = details
	}
	merged := *detailed
	merged.Changes = append(changes, restored...)
	if plain.StatusReason != nil {
		merged.StatusReason = plain.StatusReason
	}
	return &merged
}

// containsChange reports whether details has one describing the same change as detail.
// Only identifying fields are compared, because value-carrying ones differ between the two descriptions; Target.Path is left out, because only detailed details have it, and a detailed description can have several for one property.
func containsChange(details []types.ResourceChangeDetail, detail types.ResourceChangeDetail) bool {
	target := func(d types.ResourceChangeDetail) (types.ResourceAttribute, string) {
		if d.Target == nil {
			return "", ""
		}
		return d.Target.Attribute, aws.ToString(d.Target.Name)
	}
	for _, d := range details {
		a1, n1 := target(d)
		a2, n2 := target(detail)
		if a1 == a2 && n1 == n2 && d.ChangeSource == detail.ChangeSource && aws.ToString(d.CausingEntity) == aws.ToString(detail.CausingEntity) {
			return true
		}
	}
	return false
}

// nameFromARN returns the name in a stack's or change set's ARN, the part after its type, or s when it isn't one.
func nameFromARN(s string) string {
	if !strings.HasPrefix(s, "arn:") {
		return s
	}
	_, resource, ok := strings.Cut(s, "/")
	if !ok {
		return s
	}
	name, _, _ := strings.Cut(resource, "/")
	return name
}

// sleep waits for d, or until ctx is done.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
