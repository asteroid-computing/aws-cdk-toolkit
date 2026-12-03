// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/deploy"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/resourceimport"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/validation"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// ImportOptions are the options for [Toolkit.Import]: the CDK CLI's ImportOptions, with its files and terminal turned into data.
type ImportOptions struct {
	// Stacks selects the stack to import into, which must be exactly one.
	Stacks cloudassembly.Selector

	// Mapping is each resource to import's identifier, by logical ID, such as {"MyBucketF68F3FF0": {"BucketName": "my-bucket"}}: the CLI's --resource-mapping, read by the caller.
	// Nil asks the host for each resource's identifier, with CDK_TOOLKIT_I3100 and CDK_TOOLKIT_I3110.
	Mapping map[string]map[string]string

	// RecordOnly works out the mapping and returns it in the result, importing nothing: the CLI's --record-resource-mapping, without its file.
	RecordOnly bool

	// Force imports though the stack has other changes, which only a deployment applies, without asking: the CLI's --force.
	Force bool

	// Method is how the import is deployed: nil or a [*ChangeSetDeployment] that is executed; any other is refused, as [DeployOptions.MigrateFile]'s import refuses it.
	Method DeploymentMethod

	// RoleARN is the role CloudFormation imports the resources with, in place of the stack's execution role.
	RoleARN string

	// Rollback is whether a failed import rolls back.
	Rollback RollbackMode

	// NotificationARNs and ManageNotificationARNs are the stack's SNS topics, as for [DeployOptions].
	NotificationARNs       []string
	ManageNotificationARNs bool

	// StackEventPollingInterval is how long to wait between reads of the stack's events, and of its status; zero means each one's default, 2 s and 5 s.
	StackEventPollingInterval time.Duration
}

// ImportResult is what [Toolkit.Import] imported, or with RecordOnly would import.
type ImportResult struct {
	// StackName is the name of the stack imported into.
	StackName string

	// Environment is the stack's environment, resolved.
	Environment cloudassembly.Environment

	// StackARN is the stack's ARN; empty when nothing was imported, as with RecordOnly.
	StackARN string

	// Mapping is each resource imported's identifier, by logical ID, or with RecordOnly each one's that would be.
	Mapping map[string]map[string]string

	// Skipped are the construct paths, or logical IDs, of the resources the stack adds that weren't imported, which a deployment creates.
	Skipped []string

	// NonAdditions are the construct paths, or logical IDs, of the stack's resources that changed otherwise, updated or removed, which only a deployment applies.
	NonAdditions []string
}

// Import produces the cloud assembly from src and imports existing resources into the selected stack, in place of the resources its template adds to the deployed one, as cdk import does: an action toolkit-lib doesn't have, over its importer.
//
// The selected stack's validation findings are checked first, as [Toolkit.Deploy] checks them, and a selection of anything but one stack fails with Code "AmbiguousStackSelection".
// The deployed template is read through the stack's lookup role, or its deploy role when that fails, and compared with the synthesized one: the resources it adds, but CDKMetadata, can be imported, each given a DeletionPolicy of Retain unless it has one.
// When other resources changed too, the stack's diff is shown and CDK_TOOLKIT_I7010 asks "Perform import?", whose decline fails with a [cdkerr.KindAborted] error with Code "ImportAborted", unless opts.Force is set, which warns instead.
// With nothing added, it warns and returns; then each addition's identifier comes from opts.Mapping, or from asking the host, with the identifier sets GetTemplateSummary gives through the deploy role for reading, after the stack's templates are published.
// With no identifiers, it warns "No resources selected for import." and returns; with opts.RecordOnly, it returns the mapping.
// Otherwise the stack's notification ARNs are checked, as a deployment's are, and the resources imported through an IMPORT change set of a copy of the deployed template with the additions chosen, executed without asking, as [DeployOptions.MigrateFile]'s import is, sending CDK_TOOLKIT_E3900 when it fails.
// Afterwards it says what is left: the additions skipped, or the other changes, which a deployment applies, or a drift detection to confirm the import, as cdk import does; it never deploys, where cdk import offers to, since the deployment is the caller's.
func (t *Toolkit) Import(ctx context.Context, src Source, opts ImportOptions) (*ImportResult, error) {
	sv := t.services(iohost.ActionImport)
	a, err := synthAndMeasure(ctx, sv, src, opts.Stacks)
	if err != nil {
		return nil, err
	}
	defer a.Close()
	io := sv.io
	selection, err := selectStacks(a.Assembly, opts.Stacks)
	if err != nil {
		return nil, err
	}
	if err := validation.Check(ctx, io, a.Assembly, selection.Stacks, t.failAt); err != nil {
		return nil, err
	}
	if len(selection.Stacks) != 1 {
		var ids []string
		for _, s := range selection.Stacks {
			ids = append(ids, s.ID)
		}
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "AmbiguousStackSelection", Msg: fmt.Sprintf("Stack selection is ambiguous, please choose a specific stack for import [%s]", strings.Join(ids, ", "))}
	}
	s := selection.Stacks[0]
	if err := io.Infof(ctx, "%s", s.DisplayName); err != nil {
		return nil, err
	}
	p, err := sv.aws(ctx)
	if err != nil {
		return nil, err
	}
	registry := t.newRegistry(io)
	access := awsauth.NewAccess(p, io, registry)
	dopts := DeployOptions{RoleARN: opts.RoleARN, Rollback: opts.Rollback, StackEventPollingInterval: opts.StackEventPollingInterval}
	d := &deployment{t: t, sv: sv, a: a.Assembly, opts: dopts, method: opts.Method, stacks: selection.Stacks, access: access, registry: registry, steps: newAssetSteps(io, access, registry)}

	env, err := access.ResolveStackEnvironment(ctx, s)
	if err != nil {
		return nil, err
	}
	_, deployed, err := d.readCurrentTemplate(ctx, s)
	if err != nil {
		return nil, err
	}
	synthesized, err := cfntemplate.ReadTemplateFile(s.TemplatePath())
	if err != nil {
		return nil, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: "reading the template of stack " + s.DisplayName, Err: err}
	}
	found := resourceimport.Discover(deployed, synthesized)
	res := &ImportResult{StackName: s.StackName, Environment: env, Mapping: map[string]map[string]string{}, NonAdditions: found.NonAdditions}
	if len(found.NonAdditions) > 0 {
		if opts.Force {
			if err := io.Warnf(ctx, "Ignoring updated/deleted resources (--force): %s", strings.Join(found.NonAdditions, ", ")); err != nil {
				return nil, err
			}
		} else if err := confirmPendingChanges(ctx, d, s, env, deployed); err != nil {
			return nil, err
		}
	}
	if len(found.Additions) == 0 {
		return res, io.Warnf(ctx, "%s: no new resources compared to the currently deployed stack, skipping import.", s.DisplayName)
	}

	var plan resourceimport.Plan
	if opts.Mapping != nil {
		plan, err = resourceimport.FromMapping(ctx, io, found.Additions, opts.Mapping)
	} else {
		summaries, serr := d.resourceIdentifierSummaries(ctx, s)
		if serr != nil {
			return nil, serr
		}
		plan, err = resourceimport.Ask(ctx, io, found.Additions, summaries)
	}
	if err != nil {
		return nil, err
	}
	for _, a := range found.Additions {
		if _, ok := plan.Mapping[a.LogicalID]; !ok {
			res.Skipped = append(res.Skipped, a.Name)
		}
	}
	if len(plan.Resources) == 0 {
		return res, io.Warnf(ctx, "No resources selected for import.")
	}
	maps.Copy(res.Mapping, plan.Mapping)
	if opts.RecordOnly {
		return res, nil
	}

	arns, err := deploy.NotificationARNs(opts.NotificationARNs, opts.ManageNotificationARNs, s.NotificationARNs)
	if err != nil {
		return nil, err
	}
	if err := io.Infof(ctx, "%s: importing resources into stack...", s.DisplayName); err != nil {
		return nil, err
	}
	result, err := d.importStack(ctx, s, plan.TemplateWithAdditions(deployed), plan.ResourcesToImport(), arns, "importing resources")
	if err != nil {
		return nil, err
	}
	res.StackARN = result.StackARN
	switch {
	case len(res.Skipped) > 0:
		err = io.Warnf(ctx, "Some resources were skipped. Run another cdk import or a cdk deploy to bring the stack up-to-date with your CDK app definition.")
	case len(res.NonAdditions) > 0:
		err = io.Infof(ctx, "Import complete. Run cdk deploy to update the stack to match your CDK app.")
	default:
		err = io.Infof(ctx, "Import operation complete. We recommend you run a drift detection operation to confirm your CDK app resource definitions are up-to-date. Read more here: https://docs.aws.amazon.com/AWSCloudFormation/latest/UserGuide/detect-drift-stack.html")
	}
	return res, err
}

// confirmPendingChanges shows the stack's diff and asks CDK_TOOLKIT_I7010 to import though the stack has changes besides the additions, failing with Code "ImportAborted" when it is declined, as cdk import does.
func confirmPendingChanges(ctx context.Context, d *deployment, s *cloudassembly.Stack, env cloudassembly.Environment, deployed *cfntemplate.Object) error {
	io := d.sv.io
	if err := io.Infof(ctx, "The following resources have pending updates that will be reconciled with a cdk deploy after import:"); err != nil {
		return err
	}
	root, err := rootNode(s, deployed)
	if err != nil {
		return err
	}
	out, err := (&diffFormatter{root: root, environment: "aws://" + env.Account + "/" + env.Region}).formatStackDiff(diffFormatOptions{})
	if err != nil {
		return err
	}
	if err := io.Infof(ctx, "%s", out.text); err != nil {
		return err
	}
	answer, err := io.Request(ctx, iohost.ToolkitI7010.Req("Perform import?", iohost.ConfirmationRequest{Motivation: "Confirm import with pending drift"}))
	if err != nil {
		return err
	}
	if confirmed, _ := answer.(bool); !confirmed {
		return &cdkerr.Error{Kind: cdkerr.KindAborted, Code: "ImportAborted", Msg: "Import cancelled"}
	}
	// A cancellation while the host was asked changes nothing.
	return ctx.Err()
}
