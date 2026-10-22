// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"uuid"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/assets"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/bootstrap"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/deploy"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/orphan"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// OrphanOptions are the options for [Toolkit.Orphan]: upstream's OrphanOptions (M.5-D1).
// Upstream's toolkitStackName is left out: deployStack never reads it, so its orphan always reads the toolkit's bootstrap stack, as this does through [Options.ToolkitStackName].
type OrphanOptions struct {
	// ConstructPaths are the paths of the constructs whose resources to orphan, such as "MyStack/MyTable", or "MyStage/MyStack/MyTable" for a stack in a stage; they must all be in one stack.
	ConstructPaths []string

	// RoleARN is the role CloudFormation deploys the steps with, in place of the stack's execution role; placeholders such as ${AWS::AccountId} are replaced.
	// Upstream documents its roleArn as the role to assume in the target environment, but passes it to CloudFormation as the execution role, as this does; the stack's deploy role is still the one its artifact names (M.5-D7).
	RoleARN string
}

// OrphanResult is what [Toolkit.Orphan] did, where upstream's returns nothing and writes the import mapping into its final message (M.5-D1).
type OrphanResult struct {
	// StackName is the name of the stack the resources were orphaned from.
	StackName string

	// Resources are the resources orphaned, as the plan listed them.
	Resources []OrphanedResource

	// ResourceMapping is what an import of the resources needs to find them: logical IDs to their import identifiers' values; empty, not nil, when there are none.
	ResourceMapping map[string]map[string]string
}

// OrphanedResource is a resource [Toolkit.Orphan] orphaned: upstream's OrphanedResource.
type OrphanedResource struct {
	// LogicalID is the resource's logical ID in the stack.
	LogicalID string

	// Type is the resource's type, or "Unknown" when the deployed template gives none.
	Type string

	// ConstructPath is the path of the resource's construct, such as "/MyStack/MyTable/Resource".
	ConstructPath string
}

// Orphan produces the cloud assembly from src and detaches the resources under opts.ConstructPaths from their stack without deleting them, in up to three change-set deployments of the stack's deployed template: upstream's orphan, which upstream marks unstable.
//
// Every stack is synthesized, and the stack is the one the paths are in, by the longest hierarchical ID that prefixes them.
// The deployed template is read through the stack's lookup role, or, when that fails, with a warning, through its deploy role for reading (M.5-D8).
// The resources are those whose construct paths are at or under the paths given and whose logical IDs the deployed template has, each once, where upstream's are only those under them, listed once for each path (M.5-D6); the plan lists them, and CDK_TOOLKIT_I8810 asks to go on, defaulting to yes; a decline fails with a [cdkerr.KindAborted] error with Code "OrphanAborted", before anything changes.
// A stack whose creation failed is refused before the plan is shown, with a [cdkerr.KindToolkit] error with no Code, since there is nothing to orphan, where upstream deletes it and creates it afresh (M.5-D4).
//
// Then, as upstream's ResourceOrphaner executes the plan:
//
//  1. the resources' physical IDs are listed, and the attributes the deployed template references are resolved by deploying it with a temporary output for each, read back from the stack; with none, nothing is deployed;
//  2. the deployed template is deployed with every reference to the resources replaced by its value, every DependsOn naming them removed, and their DeletionPolicy and UpdateReplacePolicy set to Retain;
//  3. that template is deployed without the resources, which CloudFormation then leaves where they are.
//
// Nothing is removed until step 2 has set Retain and succeeded, and no step starts once one has failed.
// Each step is a deployment as [Toolkit.Deploy] makes it through a change set (M.5-D2), named cdk-orphan-step<n>-<operation ID>, forced, with rollback, with the stack's execution role or opts.RoleARN, with the parameters the template it deploys declares, each keeping its deployed value, where upstream's are the app's template's (M.5-D3), and with no CDK_TOOLKIT_I5060, which CDK_TOOLKIT_I8810 covers.
// A step's error is "orphan step <n>: " and its cause, which errors.As finds, such as a deployment's; a step that didn't deploy, as for a stack paused in a failed state, fails with Code "OrphanDeployFailed", and a step 3 that changed nothing with Code "OrphanNoOp".
//
// The result carries the import mapping, from the template summary of the stack's template, which is published first (M.5-D8); a failure to read it is a warning and an empty mapping.
// The final message names the next steps, with the mapping for cdk import.
//
// Cancelling ctx stops the action before the next step starts, leaving the stack as the last step left it.
// Once step 3 has finished, the resources are orphaned, so an error after it, such as a cancellation or the host's, is returned beside the result; one while the mapping is read leaves the mapping empty.
// The errors before anything changes are [cdkerr.KindToolkit] errors with Code "MissingConstructPath", "StackNotFound", "InvalidConstructPath", "MultipleStacks", "OrphanNoResources" or "OrphanMissingPhysicalId".
func (t *Toolkit) Orphan(ctx context.Context, src Source, opts OrphanOptions) (*OrphanResult, error) {
	sv := t.services(iohost.ActionOrphan)
	all := cloudassembly.Selector{Strategy: cloudassembly.StrategyAllStacks}
	a, err := synthAndMeasure(ctx, sv, src, all)
	if err != nil {
		return nil, err
	}
	defer a.Close()
	selection, err := selectStacks(a.Assembly, all)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, s := range selection.Stacks {
		ids = append(ids, s.HierarchicalID())
	}
	stackID, paths, err := orphan.ResolvePaths(opts.ConstructPaths, ids)
	if err != nil {
		return nil, err
	}
	s := selection.Stacks[slices.Index(ids, stackID)]
	p, err := sv.aws(ctx)
	if err != nil {
		return nil, err
	}
	io := sv.io
	registry := bootstrap.NewRegistry(t.toolkitStackName, io)
	access := awsauth.NewAccess(p, io, registry)
	d := &deployment{t: t, sv: sv, a: a.Assembly, opts: DeployOptions{RoleARN: opts.RoleARN}, stacks: []*cloudassembly.Stack{s}, access: access, registry: registry, steps: newAssetSteps(io, access, registry)}
	o := &orphaning{d: d, s: s}

	stack, deployed, err := d.readCurrentTemplate(ctx, s)
	if err != nil {
		return nil, err
	}
	resources, err := orphan.Match(s, deployed, paths)
	if err != nil {
		return nil, err
	}
	if err := refuseFailedCreation(stack); err != nil {
		return nil, err
	}
	res := &OrphanResult{StackName: s.StackName, ResourceMapping: map[string]map[string]string{}}
	var lines, logicalIDs []string
	for _, r := range resources {
		res.Resources = append(res.Resources, OrphanedResource{LogicalID: r.LogicalID, Type: r.Type, ConstructPath: r.ConstructPath})
		lines = append(lines, fmt.Sprintf("  %s (%s) - %s", r.LogicalID, r.Type, r.ConstructPath))
		logicalIDs = append(logicalIDs, r.LogicalID)
	}
	if err := io.Infof(ctx, "Stack: %s\nResources to orphan (%d):\n%s", s.StackName, len(resources), strings.Join(lines, "\n")); err != nil {
		return nil, err
	}
	const motivation = "User confirmation is needed before orphaning resources"
	answer, err := io.Request(ctx, iohost.ToolkitI8810.Req("Do you wish to orphan these resources? This will perform 3 CloudFormation deployments.", iohost.ConfirmationRequest{Motivation: motivation}))
	if err != nil {
		return nil, err
	}
	if confirmed, _ := answer.(bool); !confirmed {
		return nil, &cdkerr.Error{Kind: cdkerr.KindAborted, Code: "OrphanAborted", Msg: "Orphaning cancelled"}
	}
	// A cancellation while the host was asked changes nothing (G.10).
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	mapping, err := o.execute(ctx, logicalIDs, deployed)
	if mapping == nil {
		return nil, err
	}
	for _, id := range mapping.Keys() {
		v, _ := mapping.Get(id)
		identifier := v.(*cfntemplate.Object)
		res.ResourceMapping[id] = map[string]string{}
		for _, p := range identifier.Keys() {
			value, _ := identifier.Get(p)
			res.ResourceMapping[id][p] = value.(string)
		}
	}
	if err != nil {
		return res, err
	}
	next := ""
	if mapping.Len() > 0 {
		b, err := cfntemplate.FormatJSON(mapping, "")
		if err != nil {
			return res, err
		}
		next = " --resource-mapping-inline '" + string(b) + "'"
	}
	if err := io.Infof(ctx, "✅ Resources orphaned from %s\n\nNext steps:\n  1. Update your CDK code to use the new resource type\n  2. cdk import%s", s.StackName, next); err != nil {
		return res, err
	}
	return res, nil
}

// orphaning is the execution of one orphan action's plan: upstream's ResourceOrphaner.execute.
type orphaning struct {
	d *deployment
	s *cloudassembly.Stack
}

// execute runs the plan's three steps for the resources logicalIDs names, from the deployed template, and returns the import mapping.
// Once step 3 has finished, an error because ctx is done, or the host's error sending the warning that the mapping can't be read, returns an empty mapping beside it; an error before then returns none.
func (o *orphaning) execute(ctx context.Context, logicalIDs []string, deployed *cfntemplate.Object) (*cfntemplate.Object, error) {
	io := o.d.sv.io
	read, err := o.d.access.ForStack(ctx, o.s, awsauth.ForReading)
	if err != nil {
		return nil, err
	}
	cfn := cloudformation.NewFromConfig(read.Config, awsauth.CloudFormationOptions)
	// One ID names every change set of the operation, so that its steps are seen together and two operations can't collide, as upstream's does.
	operation := uuid.NewV4().String()
	physical, err := physicalIDs(ctx, cfn, o.s.StackName)
	if err != nil {
		return nil, err
	}

	if err := io.Infof(ctx, "Step 1/3: Resolving attribute values..."); err != nil {
		return nil, err
	}
	values, err := o.resolve(ctx, cfn, logicalIDs, deployed, physical, operation)
	if err != nil {
		return nil, err
	}

	if err := io.Infof(ctx, "Step 2/3: Decoupling resources..."); err != nil {
		return nil, err
	}
	decoupled, err := orphan.DecoupleTemplate(deployed, logicalIDs, values)
	if err != nil {
		return nil, err
	}
	if _, err := o.step(ctx, 2, decoupled, operation); err != nil {
		return nil, err
	}

	if err := io.Infof(ctx, "Step 3/3: Removing resources from stack..."); err != nil {
		return nil, err
	}
	r, err := o.step(ctx, 3, orphan.RemovalTemplate(decoupled, logicalIDs), operation)
	if err != nil {
		return nil, err
	}
	if r.NoOp {
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "OrphanNoOp", Msg: "Orphan step 3 was unexpectedly a no-op — the resources were not removed from the stack. If this issue persists, please open an issue at https://github.com/aws/aws-cdk-cli/issues with your stack template attached."}
	}

	summaries, err := o.d.resourceIdentifierSummaries(ctx, o.s)
	if err != nil {
		if ctx.Err() != nil {
			return &cfntemplate.Object{}, err
		}
		if err := io.Warnf(ctx, "Could not retrieve resource identifiers for import: %s", errorMessage(err)); err != nil {
			return &cfntemplate.Object{}, err
		}
		return &cfntemplate.Object{}, nil
	}
	return orphan.ResourceMapping(summaries, logicalIDs, physical, deployed), nil
}

// physicalIDs returns the physical IDs of the stack's resources, by logical ID, from every page of ListStackResources; a resource without one is left out.
func physicalIDs(ctx context.Context, cfn cloudformation.ListStackResourcesAPIClient, stackName string) (map[string]string, error) {
	ids := map[string]string{}
	p := cloudformation.NewListStackResourcesPaginator(cfn, &cloudformation.ListStackResourcesInput{StackName: aws.String(stackName)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, r := range page.StackResourceSummaries {
			if r.LogicalResourceId != nil && aws.ToString(r.PhysicalResourceId) != "" {
				ids[*r.LogicalResourceId] = *r.PhysicalResourceId
			}
		}
	}
	return ids, nil
}

// resolve returns the values of the resources logicalIDs names: each one's physical ID, and the attributes the deployed template references, which step 1 resolves by deploying it with an output for each and reading the stack's outputs back: upstream's resolveGetAttValues.
// It fails with a [cdkerr.KindToolkit] error with Code "OrphanMissingPhysicalId", before anything changes, for a resource without a physical ID.
func (o *orphaning) resolve(ctx context.Context, cfn *cloudformation.Client, logicalIDs []string, deployed *cfntemplate.Object, physical map[string]string, operation string) (map[string]orphan.Values, error) {
	values := map[string]orphan.Values{}
	for _, id := range logicalIDs {
		p, ok := physical[id]
		if !ok {
			return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "OrphanMissingPhysicalId", Msg: fmt.Sprintf("Could not resolve physical resource ID for '%s'", id)}
		}
		values[id] = orphan.Values{Ref: p}
	}
	refs := orphan.AttributeRefs(deployed, logicalIDs)
	if len(refs) == 0 {
		return values, nil
	}
	if _, err := o.step(ctx, 1, orphan.ResolveTemplate(deployed, refs), operation); err != nil {
		return nil, err
	}
	out, err := cfn.DescribeStacks(ctx, &cloudformation.DescribeStacksInput{StackName: aws.String(o.s.StackName)})
	if err != nil {
		return nil, err
	}
	var outputs []types.Output
	if len(out.Stacks) > 0 {
		outputs = out.Stacks[0].Outputs
	}
	for _, output := range outputs {
		key, value := aws.ToString(output.OutputKey), aws.ToString(output.OutputValue)
		if key == "" || value == "" {
			continue
		}
		for _, r := range refs {
			if r.OutputKey == key {
				v := values[r.LogicalID]
				v.Attrs = append(v.Attrs, orphan.Attr{Name: r.Attr, Value: value})
				values[r.LogicalID] = v
			}
		}
	}
	return values, nil
}

// step deploys template as step n of the operation, and returns what it deployed, failing with a [cdkerr.KindToolkit] error with Code "OrphanDeployFailed" when it didn't deploy: upstream's deployStack and assertDeploySucceeded.
// Nothing starts once ctx is done.
func (o *orphaning) step(ctx context.Context, n int, template *cfntemplate.Object, operation string) (*deploy.Deployed, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r, err := o.deployStep(ctx, template, fmt.Sprintf("cdk-orphan-step%d-%s", n, operation))
	if err != nil {
		err = fmt.Errorf("orphan step %d: %w", n, err)
	}
	deployed, ok := r.(*deploy.Deployed)
	if r == nil || ok {
		if err != nil {
			return nil, err
		}
		return deployed, nil
	}
	// A result that didn't deploy fails the step even when deleting its unexecuted change set fails too, an error joined onto it.
	result := "replacement-requires-rollback"
	if _, ok := r.(*deploy.NeedsRollbackFirst); ok {
		result = "failpaused-need-rollback-first"
	}
	failed := &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "OrphanDeployFailed", Msg: fmt.Sprintf("Step %d: unexpected deployment result '%s'", n, result)}
	if err != nil {
		return nil, errors.Join(failed, err)
	}
	return nil, failed
}

// deployStep deploys template to the stack through the change set named changeSet, as upstream's Deployments.deployStack does with the change-set method, the template as its override, forceDeployment and usePreviousParameters: deploy's steps, through its facade, with no tags or notification ARNs, which leaves the stack's, and no approval (M.5-D2).
// The change set is deleted on every way out that leaves it unexecuted (G.1-D8).
func (o *orphaning) deployStep(ctx context.Context, template *cfntemplate.Object, changeSet string) (_ deploy.Result, err error) {
	d, s := o.d, o.s
	io := d.sv.io
	target, err := d.target(ctx, s)
	if err != nil {
		return nil, err
	}
	st := &stackDeployment{d: d, s: s, target: target}
	deployed, err := deploy.Lookup(ctx, st.target.cfn, io, s.StackName, 0)
	if err != nil {
		return nil, err
	}
	params, err := stepParameters(template, s.StackName, deployed.Parameters())
	if err != nil {
		return nil, err
	}
	opts := deploy.PrepareOptions{
		Target:      deploy.Target{CFN: st.target.cfn, IO: io, Deployed: deployed, Artifact: s, TerminationProtection: s.TerminationProtection, Diagnoser: st.target.diagnoser},
		StackInputs: deploy.StackInputs{Parameters: params.API, RoleARN: st.target.role},
		ChangeSet:   deploy.ChangeSetOptions{Name: changeSet},
		Force:       true,
	}
	// A forced deployment is never skipped; the check only says so, as upstream's canSkipDeploy does.
	if _, err := deploy.CanSkip(ctx, opts, template, params, deploy.SkipOptions{Environment: st.target.env}); err != nil {
		return nil, err
	}
	added := &assets.Manifest{}
	lookup := func(ctx context.Context) (cfnstack.ToolkitInfo, error) {
		return st.target.bootstrap.Toolkit(ctx)
	}
	if opts.Template, err = cfnstack.BodyParameter(ctx, io, s, st.target.env, added, lookup, template); err != nil {
		return nil, err
	}
	if err := st.publishAdded(ctx, added); err != nil {
		return nil, err
	}
	if err := st.invalidateHotswapCache(); err != nil {
		return nil, err
	}
	cs, err := deploy.Prepare(ctx, opts)
	if err != nil {
		return nil, err
	}
	defer func() {
		if cerr := cs.Cleanup(ctx); cerr != nil {
			err = errors.Join(err, cerr)
		}
	}()
	return st.execute(ctx, pass{cs: cs})
}

// refuseFailedCreation fails with a [cdkerr.KindToolkit] error when stack's creation failed, ROLLBACK_COMPLETE or ROLLBACK_FAILED, since there is nothing to orphan.
//
// The refusal comes after the plan, before CDK_TOOLKIT_I8810 and before anything changes, which fixes an upstream defect (M.5-D4, #97): upstream checks no status, so its first step's lookup deletes such a stack, as [deploy.Lookup] does for every deployment, and the step creates it afresh from the deployed template, with new resources to orphan, while the originals are gone or untouched.
func refuseFailedCreation(stack *cfnstack.Stack) error {
	if status := stack.Status(); status.IsCreationFailure() {
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("Stack %s failed creation and is in %s: there is nothing to orphan", stack.Name(), status.Name)}
	}
	return nil
}

// stepParameters returns the parameters a step that deploys template sends: those template declares, each keeping its deployed value.
//
// They come from the template the step deploys, which fixes an upstream defect (M.5-D3, #97): upstream's deployStack builds them from the stack artifact's template and the body from the override, the deployed template, so a parameter only the deployed template declares is left out and takes its default, updating what reads it, and one only the artifact's declares fails the step, with Code "MissingParameters" before the change set when it has no default, or at CloudFormation's rejection of the change set when it has.
func stepParameters(template *cfntemplate.Object, stackName string, deployed map[string]string) (deploy.ParameterValues, error) {
	return deploy.StackParameters{}.Resolve(deploy.NewTemplateParameters(template), stackName, nil, deployed)
}

// readCurrentTemplate returns the stack s deploys, as it is looked up, and its deployed template, empty when the stack doesn't exist, read through its lookup role, or through its deploy role when that fails, with a warning: upstream's Deployments.readCurrentTemplate (M.5-D8).
func (d *deployment) readCurrentTemplate(ctx context.Context, s *cloudassembly.Stack) (*cfnstack.Stack, *cfntemplate.Object, error) {
	if err := d.sv.io.Debugf(ctx, "Reading existing template for stack %s.", s.DisplayName); err != nil {
		return nil, nil, err
	}
	target, err := d.access.ForLookupBestEffort(ctx, s)
	if err != nil {
		return nil, nil, err
	}
	stack, err := cfnstack.Lookup(ctx, cloudformation.NewFromConfig(target.Config, awsauth.CloudFormationOptions), s.StackName, false)
	if err != nil {
		return nil, nil, err
	}
	template, err := stack.Template(ctx)
	if err != nil {
		return nil, nil, err
	}
	return stack, template, nil
}

// resourceIdentifierSummaries returns the import identifiers of the resource types of s's template: upstream's Deployments.resourceIdentifierSummaries, which G.13's import shares (M.5-D8).
// It reads through s's deploy role for reading, since the template may be in the staging bucket, encrypted with a key the lookup role can't use, as upstream says; publishes the templates s's asset manifests publish, as upstream's uploadStackTemplateAssets does; builds the template's body, publishing it first when it is too large to pass directly; and calls GetTemplateSummary.
func (d *deployment) resourceIdentifierSummaries(ctx context.Context, s *cloudassembly.Stack) ([]types.ResourceIdentifierSummary, error) {
	io := d.sv.io
	if err := io.Debugf(ctx, "Retrieving template summary for stack %s.", s.DisplayName); err != nil {
		return nil, err
	}
	target, err := d.access.ForStack(ctx, s, awsauth.ForReading)
	if err != nil {
		return nil, err
	}
	if err := d.steps.publishTemplates(ctx, s); err != nil {
		return nil, err
	}
	env := d.registry.For(target.Environment, target.Config)
	lookup := func(ctx context.Context) (cfnstack.ToolkitInfo, error) {
		return env.Toolkit(ctx)
	}
	added := &assets.Manifest{}
	body, err := cfnstack.BodyParameter(ctx, io, s, target.Environment, added, lookup, nil)
	if err != nil {
		return nil, err
	}
	st := &stackDeployment{d: d, s: s, target: stackTarget{env: target.Environment}}
	if err := st.publishAdded(ctx, added); err != nil {
		return nil, err
	}
	return cfnstack.ResourceIdentifierSummaries(ctx, cloudformation.NewFromConfig(target.Config, awsauth.CloudFormationOptions), io, body)
}
