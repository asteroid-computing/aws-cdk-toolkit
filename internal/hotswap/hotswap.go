// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package hotswap deploys a stack's changes by updating the affected resources through their own APIs instead of through CloudFormation, where it can: upstream's api/hotswap, with the template evaluator of api/cloudformation that it alone uses (M.1-D3).
//
// [Try] is upstream's tryHotswapDeployment.
// It diffs the stack's synthesized template against the templates deployed, which the CDK CLI's hotswap template cache holds when a hotswap deployed last, and CloudFormation otherwise; classifies each change as hotswappable or not; and, unless fall-back mode finds a change it can't hotswap, applies the hotswappable ones and writes the cache.
// The deploy action calls it after the stack's skip check and template body, as upstream's deployStack does, and reports what came of it.
//
// # Classification
//
// As upstream's, in its order:
//
//   - every changed output can't be hotswapped;
//   - an added resource and a removed one of the same type with the same properties are one resource renamed, whose change has no property changes;
//   - a changed CDK-managed nested stack is classified by its own diff, recursively, with an evaluator of its own, or can't be hotswapped when it isn't deployed yet;
//   - a resource created, deleted or whose type changed can't be hotswapped;
//   - any other resource goes to the detector for its type, at most ten at once, and a type with no detector can't be hotswapped.
//
// Nested stacks' results come first, then the detectors', each in the template's order.
// The detectors are the extension point for each service: a detector returns the operations that hotswap a change and the changes it rejects, and an operation's apply gets the configuration to make its clients from.
// There are Lambda's, for functions, versions and aliases; AppSync's, for resolvers, functions, schemas and API keys; ECS's, for task definitions and the services that use them; CodeBuild's, for projects; S3 bucket deployments', with AWS::IAM::Policy's, which ignores a change to a policy used only by bucket deployments; Cloud Control's, for the types upstream hotswaps through it; and AWS::CDK::Metadata's, which ignores every change.
//
// # Applying
//
// The operations are applied at most ten at once, after "✨ hotswapping resources:", each with CDK_TOOLKIT_I5402 before it and CDK_TOOLKIT_I5403 after, in the order they finish, and an operation's error is prefixed with its service.
// Each operation's calls carry the user agent cdk-hotswap/success-<service>, added to its own configuration, where upstream adds it to the configuration every call shares while operations run at once, so their calls carry each other's (M.1-D12).
// Every operation runs to its end before Try returns, the failed ones' included.
// A wait that fails or times out, such as Lambda's for a function to finish updating, fails its operation with Code "HotswapWaiterFailed".
// Evaluated values are decoded into the SDK's typed inputs, members matched by name ignoring case and unknown ones dropped, where upstream passes them to the JavaScript SDK untyped; a value whose type doesn't fit fails its operation before anything is sent.
// The deployment is the HOTSWAP span, CDK_TOOLKIT_I5400 to CDK_TOOLKIT_I5410, ended with the result before an error applying is returned, and with the error itself when the deployment fails before applying, such as on an expression that can't be evaluated, where upstream leaves it open.
//
// # The cache
//
// After applying, the synthesized templates are written to the cache as the new deployed ones, as upstream writes them, including in hotswap-only mode the changes it skipped, so that the next hotswap doesn't see them (M.1-D9, mirrored as a limit of hotswap-only mode).
// A cancelled deployment writes no cache, and its cancellation escapes Try, even from a read an expression needed, rather than reject the change that needed it.
// See internal/deploy for the cache itself.
//
// # The evaluator
//
// Template expressions are evaluated as upstream's EvaluateCloudFormationTemplate evaluates them, its limit included: the string form of Fn::GetAtt isn't known, an [*EvaluationError].
// Any value but null is a value, so an empty parameter value or default, 0 and false are taken as they are; the exception is an export's empty value, which Fn::ImportValue reads as missing, as upstream's does.
// A failed Cloud Control lookup is an [*EvaluationError] that wraps the failure, as upstream's keeps it as the cause.
// A stack's resources are listed once, every page, however many of the evaluators of the root stack and its nested stacks read them, and the region's exports read a page at a time, remembered.
// AWS::URLSuffix is the domain of the CloudFormation endpoint the SDK resolves for the region.
// Attributes are built from physical IDs for the eleven types upstream knows the ARN formats of, and otherwise read with Cloud Control's GetResource.
// For a resource without a physical ID, two of those built attributes depart from upstream's: an ARN ends in an empty name, such as "…:role/", where upstream's template literal writes "…:role/undefined"; and AppSync's ApiId, FunctionId and DataSource Name can't be found, an [*EvaluationError] that rejects the change, where upstream's undefined.split throws a TypeError that fails the hotswap.
// Every resource's metadata is the root stack's, nested stacks' included, as upstream reads it.
package hotswap

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsmiddleware "github.com/aws/aws-sdk-go-v2/aws/middleware"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"golang.org/x/sync/errgroup"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/deploy"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/jsonjs"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// icon is upstream's ICON.
const icon = "✨"

// concurrency is how many detectors, and how many operations, run at once, as upstream limits them.
const concurrency = 10

// Options are the options for [Try].
type Options struct {
	// IO is where the deployment sends its messages.
	IO *iohelper.Helper

	// Stack is the stack's cloud assembly artifact.
	Stack *cloudassembly.Stack

	// Template is the stack's synthesized template, read with [cfntemplate.ReadTemplateFile].
	Template *cfntemplate.Object

	// Environment is the stack's environment, resolved.
	Environment cloudassembly.Environment

	// Credentials returns the configuration of the base credentials for writing in the environment, not the deploy role's, which can't update the resources, and their partition.
	// It is called once the deployment's span has begun, where upstream resolves them.
	Credentials func(ctx context.Context) (aws.Config, string, error)

	// Deployed is the stack as the deployment looked it up, whose ARN and outputs a hotswap's result carries.
	Deployed *cfnstack.Stack

	// Parameters are the stack's parameter values.
	Parameters map[string]string

	// Mode is whether changes that can't be hotswapped are skipped, or make the deployment go through CloudFormation instead.
	Mode iohost.HotswapMode

	// ECS is how an ECS service whose task definition is hotswapped is redeployed.
	ECS ECSProperties
}

// ECSProperties are how an ECS service whose task definition is hotswapped is redeployed: upstream's EcsHotswapProperties.
type ECSProperties struct {
	// MinimumHealthyPercent is the service's minimum healthy percent during the deployment.
	MinimumHealthyPercent int

	// MaximumHealthyPercent is the service's maximum percent during the deployment; zero leaves the service's own.
	MaximumHealthyPercent int

	// StabilizationTimeout is how long the service is waited for to become stable; zero means 600 s.
	StabilizationTimeout time.Duration
}

// Try attempts a hotswap deployment of opts.Stack: upstream's tryHotswapDeployment.
//
// It returns the deployment's result: a no-op when nothing could be hotswapped, with the looked-up stack's ARN and outputs.
// It returns nil when, in fall-back mode, some change can't be hotswapped, so that the caller deploys through CloudFormation, and an error wrapping an [*EvaluationError] when an expression the classification needed can't be evaluated, which the caller reports and treats as nil.
// Hotswap-only mode returns a result even when every change was skipped.
func Try(ctx context.Context, opts Options) (*deploy.Deployed, error) {
	span, err := iohelper.Begin(ctx, opts.IO, iohelper.SpanHotswap, iohost.HotswapDeploymentAttempt{Stack: opts.Stack, Mode: opts.Mode})
	if err != nil {
		return nil, err
	}
	result, err := hotswapDeployment(ctx, span.Helper(), opts)
	if err != nil {
		// The span ends however the deployment ends, as every action's span does; the deployment's error is the one returned.
		_, _ = span.End(context.WithoutCancel(ctx), iohost.HotswapResult{HotswapDeploymentDetails: iohost.HotswapDeploymentDetails{Stack: opts.Stack, Mode: opts.Mode, HotswappableChanges: []iohost.HotswappableChange{}, NonHotswappableChanges: []iohost.NonHotswappableChange{}}, Err: err})
		return nil, err
	}
	if _, err := span.End(ctx, result); err != nil {
		return nil, err
	}
	// An error applying is returned once the span ends with it.
	if result.Err != nil {
		return nil, result.Err
	}
	if !result.Hotswapped {
		return nil, nil
	}
	stackARN, _ := opts.Deployed.StackID()
	return &deploy.Deployed{NoOp: len(result.HotswappableChanges) == 0, StackARN: stackARN, Outputs: opts.Deployed.Outputs()}, nil
}

// hotswapDeployment classifies the stack's changes and applies the hotswappable ones, unless in fall-back mode some aren't: upstream's hotswapDeployment.
// An error applying them, or writing the cache, is in the result's Err.
func hotswapDeployment(ctx context.Context, io *iohelper.Helper, opts Options) (iohost.HotswapResult, error) {
	cfg, partition, err := opts.Credentials(ctx)
	if err != nil {
		return iohost.HotswapResult{}, err
	}
	cfn := cloudformation.NewFromConfig(cfg, awsauth.CloudFormationOptions)
	env := opts.Environment
	s := opts.Stack

	// A hotswap's cache is what the resources were left as, so it is read in place of the stack's templates.
	var deployedRoot *cfntemplate.Object
	var nested map[string]cfnstack.NestedStack
	if c := deploy.ReadHotswapCache(s.Assembly.Dir, s.StackName, env.Account, env.Region, opts.Template); c != nil {
		deployedRoot, nested = c.Root, c.Nested
	} else {
		if deployedRoot, nested, err = cfnstack.LoadWithNestedStacks(ctx, cfn, s, false); err != nil {
			return iohost.HotswapResult{}, err
		}
	}

	params := make(map[string]any, len(opts.Parameters))
	for k, v := range opts.Parameters {
		params[k] = v
	}
	ev := newEvaluator(evaluatorOptions{
		artifact:   s,
		stackName:  s.StackName,
		template:   opts.Template,
		parameters: params,
		account:    env.Account,
		region:     env.Region,
		partition:  partition,
		cfn:        cfn,
		cc:         cloudcontrol.NewFromConfig(cfg),
		nested:     nested,
		ecs:        opts.ECS,
	})
	ops, rejected, err := classify(ctx, cfndiff.FullDiff(deployedRoot, opts.Template, cfndiff.Options{}), ev, nested)
	if err != nil {
		return iohost.HotswapResult{}, err
	}
	if err := logRejected(ctx, io, rejected, opts.Mode); err != nil {
		return iohost.HotswapResult{}, err
	}

	details := iohost.HotswapDeploymentDetails{Stack: s, Mode: opts.Mode, HotswappableChanges: []iohost.HotswappableChange{}, NonHotswappableChanges: []iohost.NonHotswappableChange{}}
	for _, op := range ops {
		details.HotswappableChanges = append(details.HotswappableChanges, op.change)
	}
	for _, r := range rejected {
		details.NonHotswappableChanges = append(details.NonHotswappableChanges, r.change)
	}
	if err := io.Notify(ctx, iohost.ToolkitI5401.Msg("Hotswap plan created", details)); err != nil {
		return iohost.HotswapResult{}, err
	}
	if opts.Mode == iohost.HotswapFallBack && len(rejected) > 0 {
		return iohost.HotswapResult{HotswapDeploymentDetails: details, HotswapFallback: true}, nil
	}

	applyErr := applyAll(ctx, io, cfg, ops)
	if applyErr == nil {
		// A cancelled deployment didn't establish what its changes left deployed, so it writes no cache.
		applyErr = ctx.Err()
	}
	if applyErr == nil {
		// The synthesized templates are the next hotswap's baseline (M.1-D9).
		applyErr = deploy.WriteHotswapCache(s.Assembly.Dir, s.StackName, env.Account, env.Region, opts.Template, nested)
	}
	return iohost.HotswapResult{HotswapDeploymentDetails: details, Hotswapped: applyErr == nil, Err: applyErr}, nil
}

// resourceChange is a resource's change that a detector judges: upstream's ResourceChange.
type resourceChange struct {
	logicalID string
	diff      *cfndiff.ResourceDifference
	updates   *cfndiff.Collection[*cfndiff.Difference] // the properties that changed, in the template's order
	metadata  *cloudassembly.ResourceMetadata
}

// resourceType returns the resource's new type.
func (c *resourceChange) resourceType() string {
	return c.diff.NewType
}

// updateNames returns the names of the properties that changed, in the template's order.
func (c *resourceChange) updateNames() []string {
	var names []string
	for name := range c.updates.All() {
		names = append(names, name)
	}
	return names
}

// payload returns the change as its payload.
func (c *resourceChange) payload() iohost.ResourceChange {
	oldValue, _ := c.diff.Old.(*cfndiff.Object)
	newValue, _ := c.diff.New.(*cfndiff.Object)
	return iohost.ResourceChange{LogicalID: c.logicalID, OldValue: oldValue, NewValue: newValue, PropertyUpdates: c.updates, Metadata: c.metadata}
}

// operation is a hotswappable change and how to apply it: upstream's HotswapOperation.
type operation struct {
	// service names the service the operation calls, for the user agent of its calls and the prefix of its errors.
	service string

	change iohost.HotswappableChange

	// apply applies the change, making its clients from cfg, which carries the operation's user agent.
	apply func(ctx context.Context, cfg aws.Config) error
}

// rejection is a change that can't be hotswapped: upstream's RejectedChange.
type rejection struct {
	change iohost.NonHotswappableChange

	// visible shows the change in hotswap-only mode's list of the changes skipped: upstream's hotswapOnlyVisible, which only upstream's nonHotswappableChange sets, and which is otherwise undefined and so hidden.
	visible bool
}

// detector judges a change to a resource of the type it is registered for, returning the operations that hotswap it and the parts of it that can't be hotswapped: upstream's HotswapDetector.
// An [*EvaluationError] it returns escapes the deployment.
type detector func(ctx context.Context, logicalID string, c *resourceChange, ev *evaluator) ([]operation, []rejection, error)

// detectors are the detectors by resource type: upstream's RESOURCE_DETECTORS.
var detectors = map[string]detector{
	lambdaFunction:     lambdaDetector,
	lambdaVersion:      lambdaDetector,
	lambdaAlias:        lambdaDetector,
	appSyncResolver:    appSyncDetector,
	appSyncFunction:    appSyncDetector,
	appSyncSchema:      appSyncDetector,
	appSyncAPIKey:      appSyncDetector,
	ecsTaskDefinition:  ecsDetector,
	codeBuildProject:   codeBuildDetector,
	bucketDeployment:   bucketDeploymentDetector,
	"AWS::IAM::Policy": iamPolicyDetector,

	// Changes to the CDK's metadata resource are ignored.
	"AWS::CDK::Metadata": func(context.Context, string, *resourceChange, *evaluator) ([]operation, []rejection, error) {
		return nil, nil, nil
	},
}

func init() {
	for _, t := range cloudControlTypes {
		detectors[t] = cloudControlDetector
	}
}

// classify classifies every change of a stack's diff as hotswappable or not, with ev the stack's evaluator and nested its nested stacks: upstream's classifyResourceChanges.
func classify(ctx context.Context, diff *cfndiff.TemplateDiff, ev *evaluator, nested map[string]cfnstack.NestedStack) ([]operation, []rejection, error) {
	var ops []operation
	var rejected []rejection
	for id := range diff.Outputs.Changes() {
		rejected = append(rejected, rejection{change: iohost.NonHotswappableChange{Reason: iohost.ReasonOutput, Description: "output was changed", Subject: iohost.RejectionSubject{Type: "Output", LogicalID: id, Metadata: ev.metadataFor(id)}}})
	}

	type task struct {
		id     string
		change *resourceChange
		detect detector
	}
	var nestedIDs []string
	var nestedChanges []*cfndiff.ResourceDifference
	var tasks []task
	ids, changes := resourceDifferences(diff)
	for _, id := range ids {
		change := changes[id]
		if change.NewType == "AWS::CloudFormation::Stack" && change.OldType == "AWS::CloudFormation::Stack" {
			nestedIDs = append(nestedIDs, id)
			nestedChanges = append(nestedChanges, change)
			continue
		}
		candidate, r := candidateForHotswapping(id, change, ev)
		if candidate == nil {
			rejected = append(rejected, *r)
			continue
		}
		if detect, ok := detectors[candidate.resourceType()]; ok {
			tasks = append(tasks, task{id, candidate, detect})
		} else {
			rejected = append(rejected, nonHotswappableResource(candidate))
		}
	}

	// The nested stacks are classified first, then the detectors run, each at most ten at once, and their results are taken in order.
	type outcome struct {
		ops      []operation
		rejected []rejection
	}
	nestedResults := make([]outcome, len(nestedIDs))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(concurrency)
	for i, id := range nestedIDs {
		g.Go(func() error {
			o, r, err := nestedChangesOf(gctx, id, nestedChanges[i], nested, ev)
			nestedResults[i] = outcome{o, r}
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, nil, err
	}
	for _, r := range nestedResults {
		ops = append(ops, r.ops...)
		rejected = append(rejected, r.rejected...)
	}

	detected := make([]outcome, len(tasks))
	g, gctx = errgroup.WithContext(ctx)
	g.SetLimit(concurrency)
	for i, t := range tasks {
		g.Go(func() error {
			o, r, err := t.detect(gctx, t.id, t.change, ev)
			detected[i] = outcome{o, r}
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, nil, err
	}
	for _, r := range detected {
		ops = append(ops, r.ops...)
		rejected = append(rejected, r.rejected...)
	}
	return ops, rejected, nil
}

// resourceDifferences returns the changed resources of diff, by logical ID, with each pair of an added resource and a removed one of the same type with the same properties made one renamed resource, and the logical IDs in the order of a JavaScript object holding the removals and then the rest: upstream's getStackResourceDifferences.
func resourceDifferences(diff *cfndiff.TemplateDiff) ([]string, map[string]*cfndiff.ResourceDifference) {
	var removalIDs, otherIDs []string
	all := map[string]*cfndiff.ResourceDifference{}
	for id, r := range diff.Resources.Changes() {
		all[id] = r
		if r.IsRemoval() {
			removalIDs = append(removalIDs, id)
		} else {
			otherIDs = append(otherIDs, id)
		}
	}
	for _, id := range otherIDs {
		added := all[id]
		if !added.IsAddition() {
			continue
		}
		i := slices.IndexFunc(removalIDs, func(rid string) bool { return sameResource(all[rid], added) })
		if i < 0 {
			continue
		}
		removed := all[removalIDs[i]]
		delete(all, removalIDs[i])
		removalIDs = slices.Delete(removalIDs, i, i+1)
		// The old value is the removed resource's, so that the rename isn't taken for a creation; the added resource has no property differences, so neither has the rename.
		all[id] = &cfndiff.ResourceDifference{Old: removed.Old, HasOld: true, New: added.New, HasNew: true, OldType: removed.OldType, NewType: added.NewType, Properties: added.Properties, Other: added.Other}
	}
	return jsonjs.Order(append(removalIDs, otherIDs...)), all
}

// sameResource reports whether a removed resource and an added one are the same resource: the same type, and the same properties as JSON.stringify writes them.
func sameResource(removed, added *cfndiff.ResourceDifference) bool {
	if removed.OldType != added.NewType {
		return false
	}
	a, aok := propertiesJSON(removed.Old)
	b, bok := propertiesJSON(added.New)
	return aok == bok && a == b
}

// propertiesJSON returns a resource's Properties as JSON.stringify writes them, and false when it has none, which JSON.stringify writes as undefined.
func propertiesJSON(resource any) (string, bool) {
	o, ok := resource.(*cfntemplate.Object)
	if !ok {
		return "", false
	}
	p, ok := o.Get("Properties")
	if !ok {
		return "", false
	}
	b, err := cfntemplate.FormatJSON(p, "")
	if err != nil {
		return "", false
	}
	return string(b), true
}

// nestedChangesOf classifies the changes of the nested stack with the logical ID, whose change in its parent is change: upstream's findNestedHotswappableChanges.
// A nested stack that isn't deployed, or whose template isn't known, can't be hotswapped.
func nestedChangesOf(ctx context.Context, logicalID string, change *cfndiff.ResourceDifference, nested map[string]cfnstack.NestedStack, ev *evaluator) ([]operation, []rejection, error) {
	n, ok := nested[logicalID]
	if !ok {
		// Only the templates of nested stacks with 'aws:asset:path' metadata are read, which a CfnStack, or a NestedStack synthesized without asset metadata, doesn't have.
		return nil, []rejection{{visible: true, change: iohost.NonHotswappableChange{Reason: iohost.ReasonResourceUnsupported, Description: "nested stacks without 'aws:asset:path' metadata cannot be hotswapped", Subject: iohost.RejectionSubject{Type: "Resource", LogicalID: logicalID, ResourceType: "AWS::CloudFormation::Stack", Metadata: ev.metadataFor(logicalID)}}}}, nil
	}
	if n.PhysicalName == "" {
		return nil, []rejection{{change: iohost.NonHotswappableChange{Reason: iohost.ReasonNestedStackCreation, Description: "newly created nested stacks cannot be hotswapped", Subject: iohost.RejectionSubject{Type: "Resource", LogicalID: logicalID, ResourceType: "AWS::CloudFormation::Stack", Metadata: ev.metadataFor(logicalID)}}}}, nil
	}
	nestedEv, err := ev.nestedEvaluator(ctx, n.PhysicalName, n.Generated, member(change.New, "Properties", "Parameters"))
	if err != nil {
		return nil, nil, err
	}
	return classify(ctx, cfndiff.FullDiff(n.Deployed, n.Generated, cfndiff.Options{}), nestedEv, n.Nested)
}

// candidateForHotswapping returns the change for a detector to judge, or the rejection of a resource created, deleted or whose type changed: upstream's isCandidateForHotswapping.
func candidateForHotswapping(logicalID string, change *cfndiff.ResourceDifference, ev *evaluator) (*resourceChange, *rejection) {
	reject := func(reason iohost.NonHotswappableReason, description, resourceType string) (*resourceChange, *rejection) {
		return nil, &rejection{change: iohost.NonHotswappableChange{Reason: reason, Description: description, Subject: iohost.RejectionSubject{Type: "Resource", LogicalID: logicalID, ResourceType: resourceType, Metadata: ev.metadataFor(logicalID)}}}
	}
	switch {
	case !change.HasOld:
		return reject(iohost.ReasonResourceCreation, fmt.Sprintf("resource '%s' was created by this deployment", logicalID), change.NewType)
	case !change.HasNew:
		return reject(iohost.ReasonResourceDeletion, fmt.Sprintf("resource '%s' was destroyed by this deployment", logicalID), change.OldType)
	case change.NewType != change.OldType:
		return reject(iohost.ReasonResourceTypeChanged, fmt.Sprintf("resource '%s' had its type changed from '%s' to '%s'", logicalID, change.OldType, change.NewType), change.NewType)
	}
	return &resourceChange{logicalID: logicalID, diff: change, updates: change.Properties.Filter(func(*cfndiff.Difference) bool { return true }), metadata: ev.metadataFor(logicalID)}, nil
}

// nonHotswappableChange returns the rejection of change for reason, naming the properties in rejected, or every property that changed when rejected is nil: upstream's nonHotswappableChange, whose rejections hotswap-only mode lists.
func nonHotswappableChange(c *resourceChange, reason iohost.NonHotswappableReason, description string, rejected []string) rejection {
	if rejected == nil {
		rejected = c.updateNames()
	}
	return rejection{visible: true, change: iohost.NonHotswappableChange{Reason: reason, Description: description, Subject: iohost.RejectionSubject{Type: "Resource", LogicalID: c.logicalID, ResourceType: c.resourceType(), RejectedProperties: nonNil(rejected), Metadata: c.metadata}}}
}

// nonHotswappableResource returns the rejection of a change to a resource whose type can't be hotswapped: upstream's nonHotswappableResource, which hotswap-only mode doesn't list.
func nonHotswappableResource(c *resourceChange) rejection {
	return rejection{change: iohost.NonHotswappableChange{Reason: iohost.ReasonResourceUnsupported, Description: "This resource type is not supported for hotswap deployments", Subject: iohost.RejectionSubject{Type: "Resource", LogicalID: c.logicalID, ResourceType: c.resourceType(), RejectedProperties: nonNil(c.updateNames()), Metadata: c.metadata}}}
}

// nonNil returns s, or an empty slice for nil, as upstream's Object.keys gives an empty array.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// classifiedChanges are a change's properties, split into those a detector can hotswap and those it can't: upstream's ClassifiedChanges.
type classifiedChanges struct {
	change         *resourceChange
	hotswappable   []string
	unhotswappable []string
}

// classifyChanges splits the properties that changed into those named in hotswappable and the rest: upstream's classifyChanges.
func classifyChanges(c *resourceChange, hotswappable []string) classifiedChanges {
	cc := classifiedChanges{change: c}
	for _, name := range c.updateNames() {
		if slices.Contains(hotswappable, name) {
			cc.hotswappable = append(cc.hotswappable, name)
		} else {
			cc.unhotswappable = append(cc.unhotswappable, name)
		}
	}
	return cc
}

// reportUnhotswappable returns the rejection of the properties that can't be hotswapped, if there are any: one of Tags alone, or of the properties, by name: upstream's reportNonHotswappablePropertyChanges.
func (cc classifiedChanges) reportUnhotswappable() []rejection {
	if len(cc.unhotswappable) == 0 {
		return nil
	}
	if len(cc.unhotswappable) == 1 && cc.unhotswappable[0] == "Tags" {
		return []rejection{nonHotswappableChange(cc.change, iohost.ReasonTags, "Tags are not hotswappable", cc.unhotswappable)}
	}
	return []rejection{nonHotswappableChange(cc.change, iohost.ReasonProperties, fmt.Sprintf("resource properties '%s' are not hotswappable on this resource type", strings.Join(cc.unhotswappable, ",")), cc.unhotswappable)}
}

// applyAll applies the operations, at most ten at once, and returns the first error, once every operation has finished: upstream's applyAllHotswapOperations, which doesn't wait for the others.
func applyAll(ctx context.Context, io *iohelper.Helper, cfg aws.Config, ops []operation) error {
	if len(ops) == 0 {
		return nil
	}
	if err := io.Infof(ctx, "\n%s hotswapping resources:", icon); err != nil {
		return err
	}
	var g errgroup.Group
	g.SetLimit(concurrency)
	for _, op := range ops {
		g.Go(func() error {
			return apply(ctx, io, cfg, op)
		})
	}
	return g.Wait()
}

// apply applies one operation, with the user agent cdk-hotswap/success-<service> on its calls alone (M.1-D12): upstream's applyHotswapOperation.
func apply(ctx context.Context, io *iohelper.Helper, cfg aws.Config, op operation) error {
	cfg = cfg.Copy()
	cfg.APIOptions = append(slices.Clip(cfg.APIOptions), awsmiddleware.AddUserAgentKeyValue("cdk-hotswap", "success-"+op.service))
	lines := func(suffix string) string {
		var out []string
		for _, r := range op.change.Resources {
			out = append(out, fmt.Sprintf("   %s %s%s", icon, resourceText(r), suffix))
		}
		return strings.Join(out, "\n")
	}
	if err := io.Notify(ctx, iohost.ToolkitI5402.Msg(lines(""), op.change)); err != nil {
		return err
	}
	if err := op.apply(ctx, cfg); err != nil {
		if w, ok := errors.AsType[*waiterError](err); ok {
			return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "HotswapWaiterFailed", Msg: "[" + op.service + "] " + w.Error(), Err: w}
		}
		// The service is prefixed to every other error, as upstream prefixes it.
		return &serviceError{service: op.service, err: err}
	}
	return io.Notify(ctx, iohost.ToolkitI5403.Msg(lines(" hotswapped!"), op.change))
}

// serviceError is an operation's error, prefixed with its service.
type serviceError struct {
	service string
	err     error
}

func (e *serviceError) Error() string { return "[" + e.service + "] " + e.err.Error() }
func (e *serviceError) Unwrap() error { return e.err }

// resourceText names a resource in the messages of an operation: its description, or its type and physical name, or logical ID.
func resourceText(r iohost.AffectedResource) string {
	if r.Description != "" {
		return r.Description
	}
	name := r.PhysicalName
	if name == "" {
		name = r.LogicalID
	}
	return fmt.Sprintf("%s '%s'", r.ResourceType, name)
}

// logRejected reports the changes that can't be hotswapped, as one info message; hotswap-only mode lists only those a detector rejected, as upstream's does: upstream's logRejectedChanges.
func logRejected(ctx context.Context, io *iohelper.Helper, rejected []rejection, mode iohost.HotswapMode) error {
	if mode == iohost.HotswapOnly {
		rejected = slices.DeleteFunc(slices.Clone(rejected), func(r rejection) bool { return !r.visible })
	}
	if len(rejected) == 0 {
		return nil
	}
	messages := []string{""}
	if mode == iohost.HotswapOnly {
		messages = append(messages, "⚠️ The following non-hotswappable changes were found. To reconcile these using CloudFormation, specify --hotswap-fallback")
	} else {
		messages = append(messages, "⚠️ The following non-hotswappable changes were found:")
	}
	for _, r := range rejected {
		messages = append(messages, "    "+rejectedText(r.change))
	}
	messages = append(messages, "")
	return io.Infof(ctx, "%s", strings.Join(messages, "\n"))
}

// rejectedText describes a change that can't be hotswapped: upstream's nonHotswappableChangeMessage.
func rejectedText(c iohost.NonHotswappableChange) string {
	reason := c.Description
	if reason == "" {
		reason = string(c.Reason)
	}
	s := c.Subject
	switch {
	case s.Type == "Output":
		return fmt.Sprintf("output: %s, reason: %s", s.LogicalID, reason)
	case len(s.RejectedProperties) > 0:
		return fmt.Sprintf("resource: %s, type: %s, rejected changes: %s, reason: %s", s.LogicalID, s.ResourceType, strings.Join(s.RejectedProperties, ","), reason)
	}
	return fmt.Sprintf("resource: %s, type: %s, reason: %s", s.LogicalID, s.ResourceType, reason)
}

// IsEvaluationError reports whether err is, or wraps, an [*EvaluationError].
func IsEvaluationError(err error) bool {
	_, ok := errors.AsType[*EvaluationError](err)
	return ok
}
