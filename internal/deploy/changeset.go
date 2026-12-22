// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package deploy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/diagnose"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/stackevents"
)

// DefaultChangeSetName is the name of the change set a deployment creates when its options don't name one, the CDK CLI's.
// A deployment deletes any change set of that name on the stack before it creates its own, so two deployments of one stack at once delete each other's change set, as the CLI's do.
const DefaultChangeSetName = "cdk-deploy-change-set"

// CloudFormation is the part of the CloudFormation API a deployment uses.
type CloudFormation interface {
	cfnstack.CloudFormation
	diagnose.CloudFormation
	CreateStack(ctx context.Context, in *cloudformation.CreateStackInput, opts ...func(*cloudformation.Options)) (*cloudformation.CreateStackOutput, error)
	UpdateStack(ctx context.Context, in *cloudformation.UpdateStackInput, opts ...func(*cloudformation.Options)) (*cloudformation.UpdateStackOutput, error)
	CreateChangeSet(ctx context.Context, in *cloudformation.CreateChangeSetInput, opts ...func(*cloudformation.Options)) (*cloudformation.CreateChangeSetOutput, error)
	ExecuteChangeSet(ctx context.Context, in *cloudformation.ExecuteChangeSetInput, opts ...func(*cloudformation.Options)) (*cloudformation.ExecuteChangeSetOutput, error)
	DeleteChangeSet(ctx context.Context, in *cloudformation.DeleteChangeSetInput, opts ...func(*cloudformation.Options)) (*cloudformation.DeleteChangeSetOutput, error)
	RollbackStack(ctx context.Context, in *cloudformation.RollbackStackInput, opts ...func(*cloudformation.Options)) (*cloudformation.RollbackStackOutput, error)
	ContinueUpdateRollback(ctx context.Context, in *cloudformation.ContinueUpdateRollbackInput, opts ...func(*cloudformation.Options)) (*cloudformation.ContinueUpdateRollbackOutput, error)
	DeleteStack(ctx context.Context, in *cloudformation.DeleteStackInput, opts ...func(*cloudformation.Options)) (*cloudformation.DeleteStackOutput, error)
	UpdateTerminationProtection(ctx context.Context, in *cloudformation.UpdateTerminationProtectionInput, opts ...func(*cloudformation.Options)) (*cloudformation.UpdateTerminationProtectionOutput, error)
}

// Rollback is whether a failed deployment rolls back (G.1-D4).
type Rollback int

const (
	// RollbackDefault rolls back, except in express mode, where CloudFormation doesn't unless told to.
	RollbackDefault Rollback = iota

	// RollbackEnabled rolls back, in express mode too.
	RollbackEnabled

	// RollbackDisabled leaves the stack as the failure left it.
	RollbackDisabled
)

// enabled reports whether a deployment rolls back, in express mode or not.
func (r Rollback) enabled(express bool) bool {
	switch r {
	case RollbackEnabled:
		return true
	case RollbackDisabled:
		return false
	}
	return !express
}

// Target is the stack a deployment acts on, and how.
type Target struct {
	// CFN is the CloudFormation client of the stack's environment, with the credentials to deploy it.
	CFN CloudFormation

	// IO is where the deployment sends its messages.
	IO *iohelper.Helper

	// Deployed is the stack as [Lookup] returned it; its Name is the name the stack is deployed as.
	Deployed *cfnstack.Stack

	// Artifact is the stack's cloud assembly artifact, whose metadata names each event's construct, and whose template a change set's description is checked against; it may be nil, and then the description isn't checked.
	Artifact *cloudassembly.Stack

	// TerminationProtection is whether the stack should have termination protection.
	// It is set when the change set is executed.
	TerminationProtection bool

	// Diagnoser diagnoses a change set that can't be executed and a deployment that failed.
	Diagnoser *diagnose.Diagnoser

	// PollingInterval is how long to wait between reads of the stack's events, and of its status; zero means each one's default, 2 s and 5 s.
	PollingInterval time.Duration

	// Express deploys in CloudFormation's express mode.
	Express bool

	// Rollback is whether a failed deployment rolls back.
	Rollback Rollback
}

// ChangeSetOptions are the options for the change set [Prepare] creates (G.1-D3).
type ChangeSetOptions struct {
	// Name is the change set's name; empty means [DefaultChangeSetName].
	Name string

	// ImportExistingResources has CloudFormation import resources that already exist, rather than fail to create them.
	ImportExistingResources bool

	// RevertDrift has CloudFormation bring resources that drifted back to the template.
	RevertDrift bool

	// ResourcesToImport, when set, makes the change set an import of these resources.
	ResourcesToImport []types.ResourceToImport
}

// PrepareOptions are the options for [Prepare].
type PrepareOptions struct {
	Target
	StackInputs

	// ChangeSet are the change set's options.
	ChangeSet ChangeSetOptions

	// NoExecute says the change set won't be executed: it is announced as waiting for someone to execute it, and kept even when it has no changes.
	NoExecute bool

	// Force says the deployment was forced, for the warning when the change set has no changes.
	Force bool
}

// StackInputs are what a deployment sends CloudFormation for the stack, whichever way it deploys: upstream's commonPrepareOptions (G.2-D1).
type StackInputs struct {
	// Template is the template to deploy, from [cfnstack.BodyParameter], published already if it was uploaded.
	Template cfnstack.TemplateBody

	// Parameters are the stack's parameters, as [ParameterValues] gives them to send.
	Parameters []types.Parameter

	// Tags are the stack's tags, from [StackTags].
	Tags []types.Tag

	// NotificationARNs are the stack's notification topics, from [NotificationARNs]; nil leaves them as they are.
	NotificationARNs []string

	// RollbackConfiguration is the stack's rollback triggers and monitoring time; nil leaves them as they are, and a configuration with no triggers removes the stack's.
	RollbackConfiguration *types.RollbackConfiguration

	// RoleARN is the role CloudFormation deploys the stack with; empty means the stack's, or the caller's credentials.
	RoleARN string
}

// Lookup looks up the stack to deploy as name, and returns it as the deployment will find it: upstream's lookup at the start of deployStack (G.1-D1, as amended).
//
// A stack whose creation failed, ROLLBACK_COMPLETE or ROLLBACK_FAILED, can't be updated, so it is deleted, and the result is a stack that doesn't exist.
// It fails with a [cdkerr.KindDeployment] error with DeploymentCode "FailedStackCleanupFailed" when the stack isn't then deleted.
//
// A stack being deleted is waited for, and the result is a stack that doesn't exist, where upstream treats it as one to update, which CloudFormation refuses (G.1-D9).
//
// The stack's parameters, the decision to skip the deployment and the template body all depend on the stack as this returns it, which is why it is a step of its own.
func Lookup(ctx context.Context, cfn CloudFormation, io *iohelper.Helper, name string, pollingInterval time.Duration) (*cfnstack.Stack, error) {
	stack, err := cfnstack.Lookup(ctx, cfn, name, false)
	if err != nil {
		return nil, err
	}
	status := stack.Status()
	switch {
	case status.IsCreationFailure():
		id, _ := stack.StackID()
		if err := io.Debugf(ctx, "Found existing stack %s that had previously failed creation. Deleting it before attempting to re-create it.", name); err != nil {
			return nil, err
		}
		startCtx, err := startContext(ctx)
		if err != nil {
			return nil, err
		}
		if _, err := cfn.DeleteStack(startCtx, &cloudformation.DeleteStackInput{StackName: aws.String(id), ClientRequestToken: aws.String(uuid.NewV4().String())}); err != nil {
			return nil, err
		}
		deleted, err := cfnstack.WaitForDelete(ctx, io, cfn, id, pollingInterval)
		if err != nil {
			return nil, err
		}
		if deleted != nil && deleted.Status().Name != "DELETE_COMPLETE" {
			return nil, deploymentError(fmt.Sprintf("Failed deleting stack %s that had previously failed creation (current state: %s)", name, deleted.Status()), "FailedStackCleanupFailed")
		}
		return cfnstack.DoesNotExist(cfn, name), nil
	case status.Name == "DELETE_IN_PROGRESS":
		id, _ := stack.StackID()
		if err := io.Debugf(ctx, "Stack %s is being deleted. Waiting for the deletion to finish before re-creating it.", name); err != nil {
			return nil, err
		}
		if _, err := cfnstack.WaitForDelete(ctx, io, cfn, id, pollingInterval); err != nil {
			return nil, err
		}
		return cfnstack.DoesNotExist(cfn, name), nil
	}
	return stack, nil
}

// ChangeSet is a change set a deployment prepared, or found, and can execute: the state upstream's FullCloudFormationDeployment keeps between creating a change set and executing it (G.1-D1).
type ChangeSet struct {
	t           Target
	id          string // names the deployment in its client tokens, as upstream's uuid does
	description *cloudformation.DescribeChangeSetOutput
	noChanges   bool
	update      bool // the stack existed, other than as a REVIEW_IN_PROGRESS shell
	owned       bool // this deployment created the change set, so it may delete it
	created     bool // the change set created the stack, as a REVIEW_IN_PROGRESS shell
	executed    bool
	deleted     bool
}

// StackARN returns the ARN of the change set's stack.
func (c *ChangeSet) StackARN() string {
	return aws.ToString(c.description.StackId)
}

// ARN returns the change set's ARN.
func (c *ChangeSet) ARN() string {
	return aws.ToString(c.description.ChangeSetId)
}

// Description returns the change set as CloudFormation described it, with every page of its changes.
func (c *ChangeSet) Description() *cloudformation.DescribeChangeSetOutput {
	return c.description
}

// HasNoChanges reports whether the change set would change nothing.
// [Prepare] has then deleted it, unless the deployment won't execute it.
func (c *ChangeSet) HasNoChanges() bool {
	return c.noChanges
}

// EnableRollback has the next [ChangeSet.Execute] roll back on failure, for the change set Execute returned as [*ReplacementRequiresRollback], so that the change set approved is the one executed (K.3-D5).
// For a standard change set, rollback is a parameter of ExecuteChangeSet, not of the change set, so the change set needs nothing else; an express one's can't be changed, as [ChangeSet.RollbackFixed] reports, and EnableRollback doesn't change whether it rolls back.
func (c *ChangeSet) EnableRollback() {
	c.t.Rollback = RollbackEnabled
}

// RollbackFixed reports whether the change set's rollback setting was fixed when it was created, as an express-mode change set's is, which ExecuteChangeSet can't change: rolling back then needs a new change set, created with rollback enabled.
func (c *ChangeSet) RollbackFixed() bool {
	dc := c.description.DeploymentConfig
	return dc != nil && dc.Mode == types.DeploymentConfigModeExpress
}

// Unexecuted returns the result of a deployment that leaves the change set unexecuted, as with NoExecute: no change, with the stack as it was, and the change set unless it has no changes.
func (c *ChangeSet) Unexecuted() *Deployed {
	d := &Deployed{NoOp: c.noChanges, StackARN: c.StackARN(), Outputs: c.t.Deployed.Outputs()}
	if !c.noChanges {
		d.ChangeSet = c.description
	}
	return d
}

// Prepare creates the change set that deploys opts.Template to the stack, waits for CloudFormation to compute it, and has it diagnosed: the change-set half of upstream's changeSetDeployment.
//
// Any change set of the same name is deleted first, and waited for, as the CDK CLI does; one that fails to delete fails the deployment (G.1-D5).
// The change set is an IMPORT when opts.ChangeSet.ResourcesToImport is set, an UPDATE when the stack exists, and a CREATE otherwise, including for a REVIEW_IN_PROGRESS stack.
//
// A change set that can't be executed fails with its diagnosis' error, a [cdkerr.KindDeployment] error carrying the diagnosis; Prepare then deletes it, and the stack when it was only the change set's (G.1-D8).
// A change set with no changes is deleted unless opts.NoExecute is set, and the returned change set says so.
//
// Termination protection isn't changed until the change set is executed (G.1-D7).
//
// A stack that describes assets in its metadata, as CDK v1 apps do, fails with a [cdkerr.KindToolkit] error with Code "LegacyAssetsNotSupported" before anything is sent, because publishing such assets isn't ported; the CDK CLI deploys it (EE-3).
func Prepare(ctx context.Context, opts PrepareOptions) (*ChangeSet, error) {
	t := opts.Target
	if err := t.refuseLegacyAssets(); err != nil {
		return nil, err
	}
	name := t.Deployed.Name()
	csName := cmp.Or(opts.ChangeSet.Name, DefaultChangeSetName)
	status := t.Deployed.Status()
	update := t.Deployed.Exists() && !status.IsReviewInProgress()
	id := uuid.NewV4().String()

	if t.Deployed.Exists() {
		if err := t.IO.Debugf(ctx, "Removing existing change set with name %s if it exists", csName); err != nil {
			return nil, err
		}
		if _, err := t.CFN.DeleteChangeSet(ctx, &cloudformation.DeleteChangeSetInput{StackName: aws.String(name), ChangeSetName: aws.String(csName)}); err != nil {
			return nil, err
		}
		if err := diagnose.NewDescriber(t.CFN, t.IO, name, csName, diagnose.Templates{}).WaitForGone(ctx); err != nil {
			return nil, err
		}
	}

	verb := "create"
	csType := types.ChangeSetTypeCreate
	if update {
		verb = "update"
		csType = types.ChangeSetTypeUpdate
	}
	if opts.ChangeSet.ResourcesToImport != nil {
		csType = types.ChangeSetTypeImport
	}
	if err := t.IO.Debugf(ctx, "Attempting to create ChangeSet with name %s to %s stack %s", csName, verb, name); err != nil {
		return nil, err
	}
	if err := t.IO.Infof(ctx, "%s: creating CloudFormation changeset...", name); err != nil {
		return nil, err
	}
	in := &cloudformation.CreateChangeSetInput{
		StackName:               aws.String(name),
		ChangeSetName:           aws.String(csName),
		ChangeSetType:           csType,
		ResourcesToImport:       opts.ChangeSet.ResourcesToImport,
		Description:             aws.String("CDK Changeset for execution " + id),
		ClientToken:             aws.String("create" + id),
		ImportExistingResources: aws.Bool(opts.ChangeSet.ImportExistingResources),
		Capabilities:            Capabilities(),
		NotificationARNs:        opts.NotificationARNs,
		RollbackConfiguration:   opts.RollbackConfiguration,
		Parameters:              opts.Parameters,
		Tags:                    opts.Tags,
		DeploymentConfig:        t.deploymentConfig(),
	}
	if opts.ChangeSet.RevertDrift {
		in.DeploymentMode = types.DeploymentModeRevertDrift
	}
	if opts.ChangeSet.ResourcesToImport == nil && !opts.ChangeSet.RevertDrift {
		in.IncludeNestedStacks = aws.Bool(true)
	}
	if opts.RoleARN != "" {
		in.RoleARN = aws.String(opts.RoleARN)
	}
	if opts.Template.Body != "" {
		in.TemplateBody = aws.String(opts.Template.Body)
	}
	if opts.Template.URL != "" {
		in.TemplateURL = aws.String(opts.Template.URL)
	}
	// The templates are read before the change set is created, so that a failure to read them leaves nothing to clean up.
	templates, err := t.changeSetTemplates(ctx)
	if err != nil {
		return nil, err
	}
	startCtx, err := startContext(ctx)
	if err != nil {
		return nil, err
	}
	out, err := t.CFN.CreateChangeSet(startCtx, in)
	if err != nil {
		return nil, err
	}
	c := &ChangeSet{t: t, id: id, update: update, owned: true, description: &cloudformation.DescribeChangeSetOutput{StackId: out.StackId, ChangeSetId: out.Id}}
	// Every way out from here that returns no change set cleans it up, unless NoExecute keeps it, as when the host fails a message on cancellation (G.10).
	fail := func(err error) (*ChangeSet, error) {
		if !opts.NoExecute {
			c.cleanupAfterFailure(ctx)
		}
		return nil, err
	}
	if err := t.IO.Debugf(ctx, "Initiated creation of changeset: %s; waiting for it to finish creating...", aws.ToString(out.Id)); err != nil {
		return fail(err)
	}

	report, err := diagnose.NewDescriber(t.CFN, t.IO, aws.ToString(out.StackId), aws.ToString(out.Id), templates).WaitAndCheck(ctx, t.Diagnoser)
	if err != nil {
		c.cleanupAfterFailure(ctx)
		return nil, err
	}
	c.description = report.ChangeSet
	c.noChanges = diagnose.HasNoChanges(diagnose.ChangeSetFromDescription(report.ChangeSet))

	if c.noChanges {
		if err := t.IO.Debugf(ctx, "No changes are to be performed on %s.", name); err != nil {
			return fail(err)
		}
		if !opts.NoExecute {
			if err := t.IO.Debugf(ctx, "Deleting empty change set %s", c.ARN()); err != nil {
				return fail(err)
			}
			if err := c.Cleanup(ctx); err != nil {
				return nil, err
			}
		}
		if opts.Force {
			if err := t.IO.Warnf(ctx, "%s", forcedNoChanges); err != nil {
				return nil, err
			}
		}
		return c, nil
	}
	if opts.NoExecute {
		if err := t.IO.Infof(ctx, "Changeset %s created and waiting in review for manual execution (--no-execute)", c.ARN()); err != nil {
			return nil, err
		}
	}
	return c, nil
}

const forcedNoChanges = "You used the --force flag, but CloudFormation reported that the deployment would not make any changes.\n" +
	"According to CloudFormation, all resources are already up-to-date with the state in your CDK app.\n" +
	"\n" +
	"You cannot use the --force flag to get rid of changes you made in the console. Try using\n" +
	"CloudFormation drift detection instead: https://docs.aws.amazon.com/AWSCloudFormation/latest/UserGuide/using-cfn-stack-drift.html"

// DescribeExisting describes the change set named nameOrARN, which an earlier command created, maybe not this toolkit, for [ChangeSet.Execute]: upstream's executeExistingChangeSet.
//
// It doesn't wait for the change set: one still being created, or that failed, or that can't otherwise be executed, fails with its diagnosis' error, because blocking on someone else's change set would be worse than saying it isn't ready.
// [ChangeSet.Cleanup] leaves the change set alone, since this deployment didn't create it.
//
// The templates are the ones the change set's description is checked against: the deployed template, as [DeployedTemplate] reads it, and the stack's, upstream's changeSetTemplates.
// The caller passes them so that a deployed template it already read, as for the approval of the change set, isn't read again.
func DescribeExisting(ctx context.Context, t Target, nameOrARN string, templates diagnose.Templates) (*ChangeSet, error) {
	report, err := diagnose.NewDescriber(t.CFN, t.IO, t.Deployed.Name(), nameOrARN, templates).DescribeForExecution(ctx, t.Diagnoser)
	if err != nil {
		return nil, err
	}
	update := t.Deployed.Exists() && !t.Deployed.Status().IsReviewInProgress()
	return &ChangeSet{t: t, id: uuid.NewV4().String(), description: report.ChangeSet, update: update, noChanges: diagnose.HasNoChanges(diagnose.ChangeSetFromDescription(report.ChangeSet))}, nil
}

// DeployedTemplate returns the deployed template a change set on stack goes from, which the change set's description is checked against: the stack's template, as [cfnstack.Stack.Template] reads it, or an empty one, without GetTemplate, when the stack is being deleted.
// The case of a stack being deleted follows upstream's validation (cfn-api.ts's prepareChangeSetEnv and createValidationChangeSet), not its deployment, which reads such a stack's template.
func DeployedTemplate(ctx context.Context, stack *cfnstack.Stack) (*cfntemplate.Object, error) {
	if stack.Status().Name == "DELETE_IN_PROGRESS" {
		return &cfntemplate.Object{}, nil
	}
	return stack.Template(ctx)
}

// changeSetTemplates returns the templates a change set on the stack goes from and to, which its description is checked against: the deployed template, as [DeployedTemplate] reads it, and the artifact's: upstream's changeSetTemplates.
func (t Target) changeSetTemplates(ctx context.Context) (diagnose.Templates, error) {
	deployed, err := DeployedTemplate(ctx, t.Deployed)
	if err != nil {
		return diagnose.Templates{}, err
	}
	generated, err := t.generatedTemplate()
	if err != nil {
		return diagnose.Templates{}, err
	}
	return diagnose.Templates{Deployed: deployed, Generated: generated}, nil
}

// generatedTemplate returns the template of the stack's artifact, the one a change set on the stack is created from, as upstream's stackArtifact.template is, or an empty one without an artifact.
func (t Target) generatedTemplate() (*cfntemplate.Object, error) {
	if t.Artifact == nil {
		return &cfntemplate.Object{}, nil
	}
	template, err := cfntemplate.ReadTemplateFile(t.Artifact.TemplatePath())
	if err != nil {
		return nil, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: "reading the template of stack " + t.Artifact.DisplayName, Err: err}
	}
	return template, nil
}

// Result is the outcome of [ChangeSet.Execute]: [*Deployed], [*NeedsRollbackFirst] or [*ReplacementRequiresRollback].
type Result interface {
	isResult()
}

// Deployed is a stack deployed, or left as it was: upstream's SuccessfulDeployStackResult.
type Deployed struct {
	// NoOp says nothing changed.
	NoOp bool

	// StackARN is the stack's ARN.
	StackARN string

	// Outputs are the stack's outputs, by key, as deployed; for a result that changed nothing, such as a no-op or an unexecuted change set, they are the stack's from before the deployment, as upstream's are, and an outputs file records them (G.11).
	// A nested stack's outputs aren't included.
	Outputs map[string]string

	// ChangeSet is the change set, when it was prepared and not executed.
	ChangeSet *cloudformation.DescribeChangeSetOutput

	// DeleteFailures are the resources that failed to delete during an update, which CloudFormation skipped.
	DeleteFailures []stackevents.DeleteFailure

	// StabilizingResources are the resources that express mode reported complete while they were still settling.
	StabilizingResources []stackevents.StabilizingResource
}

// NeedsRollbackReason is why a stack must be rolled back before it is deployed.
type NeedsRollbackReason string

const (
	// NeedsRollbackForReplacement means the change set replaces a resource, which a stack paused in a failed state can't do.
	NeedsRollbackForReplacement NeedsRollbackReason = "replacement"

	// NeedsRollbackForRollback means the deployment would roll back on failure, which a stack paused in a failed state can't do until it is rolled back.
	NeedsRollbackForRollback NeedsRollbackReason = "not-norollback"
)

// NeedsRollbackFirst is a stack paused in a failed state, which must be rolled back before the change set can be executed: upstream's failpaused-need-rollback-first.
type NeedsRollbackFirst struct {
	Reason NeedsRollbackReason

	// Status is the stack's status.
	Status string
}

// ReplacementRequiresRollback is a change set that replaces a resource, in a deployment that wouldn't roll back: upstream's replacement-requires-rollback.
// The deployment must roll back for the replacement to be safe.
type ReplacementRequiresRollback struct{}

func (*Deployed) isResult()                    {}
func (*NeedsRollbackFirst) isResult()          {}
func (*ReplacementRequiresRollback) isResult() {}

// Execute executes the change set, and monitors and waits for the deployment: upstream's checkAndExecuteChangeSet and monitorDeployment.
//
// Whether it rolls back is the change set's own setting for an express change set, which is fixed when it is created, and otherwise the deployment's Rollback, where only RollbackDisabled turns it off, as upstream reads it.
// It executes nothing, and:
//
//   - fails with a [cdkerr.KindToolkit] error with Code "ExpressStackFailPaused", upstream's, when the stack is UPDATE_FAILED after an express deployment and the change set would roll back or replaces a resource, which CloudFormation refuses on such a stack, whatever mode the deployment asks for;
//   - outside express mode, returns [*NeedsRollbackFirst] for a stack paused in a failed state (CREATE_FAILED, UPDATE_FAILED or UPDATE_ROLLBACK_FAILED) unless the change set doesn't roll back and replaces nothing;
//   - in either mode, returns [*ReplacementRequiresRollback] for a change set that replaces a resource and doesn't roll back.
//
// Replacements are those of the stack's own resources; one inside a nested stack isn't seen (G.1-D9).
//
// It sets the stack's termination protection just before executing (G.1-D7).
// A change set with no changes isn't executed: only the termination protection is set, and the result is a no-op.
//
// A deployment that fails is diagnosed: the error is the diagnosis' when it finds the problem, a [cdkerr.KindDeployment] error carrying it, and otherwise the deployment's.
// Waiting is bounded by ctx, not by a timeout.
func (c *ChangeSet) Execute(ctx context.Context) (Result, error) {
	if c.executed {
		return nil, errors.New("change set " + c.ARN() + " was already executed")
	}
	t := c.t
	name := t.Deployed.Name()
	if c.noChanges {
		startCtx, err := startContext(ctx)
		if err != nil {
			return nil, err
		}
		if err := t.updateTerminationProtection(startCtx); err != nil {
			return nil, err
		}
		c.executed = true
		return &Deployed{NoOp: true, StackARN: c.StackARN(), Outputs: t.Deployed.Outputs()}, nil
	}
	if c.deleted {
		return nil, errors.New("change set " + c.ARN() + " was deleted")
	}

	replacement := c.hasReplacement()
	status := t.Deployed.Status()
	rollback := c.rollbackEnabled()
	// No option or retry gets this change set through, so it is an error rather than a result.
	if status.Name == "UPDATE_FAILED" && t.Deployed.DeploymentMode() == types.DeploymentConfigModeExpress && (rollback || replacement) {
		return nil, expressStackFailPaused(name, replacement)
	}
	// A stack last deployed in express mode can't be rolled back with RollbackStack, so an express deployment never asks for a rollback first.
	if !t.Express {
		paused := status.IsRollbackable()
		switch {
		case paused && replacement:
			return &NeedsRollbackFirst{Reason: NeedsRollbackForReplacement, Status: status.Name}, nil
		case paused && rollback:
			return &NeedsRollbackFirst{Reason: NeedsRollbackForRollback, Status: status.Name}, nil
		}
	}
	// Express mode too: CloudFormation refuses a replacement while rollback is disabled, and nothing says when it lifts that for express mode.
	if !rollback && replacement {
		return &ReplacementRequiresRollback{}, nil
	}

	// The termination protection and the execution are sent as one unit, so that a cancellation can't protect a new stack's empty shell, which Cleanup then couldn't delete (G.10-D4).
	startCtx, err := startContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := t.updateTerminationProtection(startCtx); err != nil {
		return nil, err
	}
	if err := t.IO.Debugf(startCtx, "Initiating execution of changeset %s on stack %s", c.ARN(), name); err != nil {
		return nil, err
	}
	in := &cloudformation.ExecuteChangeSetInput{StackName: aws.String(name), ChangeSetName: aws.String(c.ARN()), ClientRequestToken: aws.String("exec" + c.id)}
	if t.Rollback == RollbackDisabled {
		in.DisableRollback = aws.Bool(true)
	}
	if _, err := t.CFN.ExecuteChangeSet(startCtx, in); err != nil {
		return nil, err
	}
	c.executed = true
	if err := t.IO.Debugf(ctx, "Execution of changeset %s on stack %s has started; waiting for the update to complete...", c.ARN(), name); err != nil {
		return nil, err
	}

	// One more for the event an update adds.
	expected := len(c.description.Changes)
	if c.update {
		expected++
	}
	return t.monitor(ctx, monitorOptions{stackARN: c.StackARN(), since: aws.ToTime(c.description.CreationTime), expected: expected, update: c.update})
}

// monitorOptions say what [Target.monitor] monitors.
type monitorOptions struct {
	stackARN  string
	since     time.Time // when the deployment started; the events from then on are reported
	fromStart bool      // every event of the stack is reported, for a stack the deployment created
	expected  int       // the number of resources the deployment touches, or 0 when that isn't known
	update    bool      // the deployment updates a stack, rather than creating it
}

// monitor monitors the deployment of the stack and waits for it: upstream's monitorDeployment.
func (t Target) monitor(ctx context.Context, o monitorOptions) (Result, error) {
	stackARN := o.stackARN
	m := stackevents.NewMonitor(t.CFN, t.IO, stackevents.MonitorOptions{Stack: t.Artifact, StackARN: stackARN, ResourcesTotal: o.expected, Since: o.since, FromStart: o.fromStart, PollingInterval: t.PollingInterval, IsStackUpdate: o.update})
	if err := m.Start(ctx); err != nil {
		return nil, err
	}
	final, err := cfnstack.WaitForDeploy(ctx, t.IO, t.CFN, stackARN, t.PollingInterval)
	if err == nil && final == nil {
		err = deploymentError("Stack deploy failed (the stack disappeared while we were deploying it)", cdkerr.DeploymentStackDisappeared)
	}
	// The monitor is stopped before diagnosing, so that its result has every event (G.4-D5).
	res, stopErr := m.Stop(ctx)
	if err != nil {
		if errors.Is(err, cdkerr.ErrDeployment) {
			if diagErr := t.diagnose(ctx, stackARN, res); diagErr != nil {
				return nil, diagErr
			}
		}
		return nil, err
	}
	if stopErr != nil {
		return nil, stopErr
	}
	if err := t.IO.Debugf(ctx, "Stack %s has completed updating", t.Deployed.Name()); err != nil {
		return nil, err
	}
	id, _ := final.StackID()
	d := &Deployed{StackARN: id, Outputs: final.Outputs(), StabilizingResources: res.StabilizingResources}
	if o.update {
		d.DeleteFailures = res.DeleteFailures
	}
	return d, nil
}

// diagnose returns the error that says why the deployment failed, or nil when no cause was found and the deployment's own error is the better one: upstream's diagnoseDeploymentFailure.
func (t Target) diagnose(ctx context.Context, stackARN string, res stackevents.Result) error {
	// The stack as it is now: the description from before the deployment is of a state it has left, or of no stack.
	out, err := t.CFN.DescribeStacks(ctx, &cloudformation.DescribeStacksInput{StackName: aws.String(stackARN)})
	if err != nil || len(out.Stacks) == 0 {
		if err == nil {
			err = errors.New("no stack described")
		}
		return t.IO.Debugf(ctx, "Could not describe %s to diagnose the failure: %v", stackARN, err)
	}
	var errs []stackevents.ResourceError
	var principals []stackevents.OperationPrincipal
	if res.Errors != nil {
		errs, principals = res.Errors.All(), res.Errors.Principals()
	}
	diag := t.Diagnoser.FromErrors(ctx, errs, out.Stacks[0], diagnose.ErrorsOptions{AllowFallback: true, RollbackEnabled: t.Rollback.enabled(t.Express), Principals: principals})
	return diag.Err()
}

// rollbackEnabled reports whether executing the change set rolls back on failure.
// An express change set's setting is fixed when it is created, and ExecuteChangeSet refuses another, so it is the change set's; a standard change set always records rollback enabled, and its setting is ExecuteChangeSet's DisableRollback, sent only when rollback is disabled, as upstream's is.
func (c *ChangeSet) rollbackEnabled() bool {
	if c.RollbackFixed() {
		dc := c.description.DeploymentConfig
		return dc.DisableRollback != nil && !*dc.DisableRollback
	}
	return c.t.Rollback != RollbackDisabled
}

// expressStackFailPaused is the error for a change set that can't be executed on a stack an express deployment left UPDATE_FAILED, with upstream's advice.
func expressStackFailPaused(name string, replacement bool) error {
	msg := "Stack " + name + " is in UPDATE_FAILED after an express deployment, and CloudFormation will not execute a change set with rollback enabled on it. Run `cdk deploy --express --no-rollback` to deploy this change without rollback."
	if replacement {
		msg = "Stack " + name + " is in UPDATE_FAILED after an express deployment, and CloudFormation cannot replace a resource on it or roll it back until it is recovered. To recover: (1) revert your app to the last configuration that deployed successfully; (2) run `cdk deploy --express --method=direct --no-rollback`; (3) re-apply your changes and run `cdk deploy --express --rollback`."
	}
	return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "ExpressStackFailPaused", Msg: msg}
}

// hasReplacement reports whether the change set replaces one of the stack's own resources.
func (c *ChangeSet) hasReplacement() bool {
	for _, ch := range c.description.Changes {
		if ch.ResourceChange == nil {
			continue
		}
		switch ch.ResourceChange.PolicyAction {
		case types.PolicyActionReplaceAndDelete, types.PolicyActionReplaceAndRetain, types.PolicyActionReplaceAndSnapshot:
			return true
		}
	}
	return false
}

// updateTerminationProtection sets the stack's termination protection, if it changes.
func (t Target) updateTerminationProtection(ctx context.Context) error {
	deployed := t.Deployed.TerminationProtection()
	if !TerminationProtectionChanged(deployed, t.TerminationProtection) {
		return nil
	}
	name := t.Deployed.Name()
	if err := t.IO.Debugf(ctx, "Updating termination protection from %s to %t for stack %s", jsBool(deployed), t.TerminationProtection, name); err != nil {
		return err
	}
	if _, err := t.CFN.UpdateTerminationProtection(ctx, &cloudformation.UpdateTerminationProtectionInput{StackName: aws.String(name), EnableTerminationProtection: aws.Bool(t.TerminationProtection)}); err != nil {
		return err
	}
	state := "disabled"
	if t.TerminationProtection {
		state = "enabled"
	}
	// The host is told, rather than a debug log, because this can be the only change the deployment makes.
	return t.IO.Infof(ctx, "%s: termination protection %s", name, state)
}

// jsBool writes an optional boolean as util.format writes it.
func jsBool(b *bool) string {
	if b == nil {
		return "undefined"
	}
	return fmt.Sprint(*b)
}

// Cleanup deletes the change set, if this deployment created it and it wasn't executed, and waits for it to go; then, if the stack is a REVIEW_IN_PROGRESS shell with no change sets left, it deletes the stack and waits for that (G.1-D8).
// It runs to the end even when ctx is cancelled, so that a cancelled deployment leaves nothing behind (EG-5), once CloudFormation has finished computing the change set: one still being created can't be deleted, and Cleanup then fails.
//
// The caller calls it on every way out that leaves the change set unexecuted, such as a declined approval or a result asking for a rollback first; after Execute, or a second time, it does nothing.
func (c *ChangeSet) Cleanup(ctx context.Context) error {
	if !c.owned || c.executed || c.deleted {
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	t := c.t
	stackARN, arn := c.StackARN(), c.ARN()
	if _, err := t.CFN.DeleteChangeSet(ctx, &cloudformation.DeleteChangeSetInput{StackName: aws.String(stackARN), ChangeSetName: aws.String(arn)}); err != nil {
		return err
	}
	if err := diagnose.NewDescriber(t.CFN, t.IO, stackARN, arn, diagnose.Templates{}).WaitForGone(ctx); err != nil {
		return err
	}
	c.deleted = true

	stack, err := cfnstack.Lookup(ctx, t.CFN, stackARN, false)
	if err != nil || !stack.Status().IsReviewInProgress() {
		return err
	}
	p := cloudformation.NewListChangeSetsPaginator(t.CFN, &cloudformation.ListChangeSetsInput{StackName: aws.String(stackARN)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return err
		}
		if len(page.Summaries) > 0 {
			// Someone else's change sets are on the stack, so it stays.
			return nil
		}
	}
	if err := t.IO.Debugf(ctx, "Deleting stack %s, which only held the change set", t.Deployed.Name()); err != nil {
		return err
	}
	if _, err := t.CFN.DeleteStack(ctx, &cloudformation.DeleteStackInput{StackName: aws.String(stackARN), ClientRequestToken: aws.String(uuid.NewV4().String())}); err != nil {
		return err
	}
	_, err = cfnstack.WaitForDelete(ctx, t.IO, t.CFN, stackARN, t.PollingInterval)
	return err
}

// cleanupAfterFailure cleans up after Prepare failed, telling the host when that fails too, since Prepare's error is the one to report.
// A change set CloudFormation is still computing can't be deleted, so it is left, and the warning says so and how it goes (G.10-D5).
func (c *ChangeSet) cleanupAfterFailure(ctx context.Context) {
	if err := c.Cleanup(ctx); err != nil {
		_ = c.t.IO.Warnf(context.WithoutCancel(ctx), "Could not delete change set %s, so it is left on stack %s; delete it, or it goes when a change set is next executed on the stack: %v", c.ARN(), c.t.Deployed.Name(), err)
	}
}

// refuseLegacyAssets fails for a stack that describes its assets in its metadata, as CDK v1 apps do, because publishing those assets isn't ported (EE-3).
func (t Target) refuseLegacyAssets() error {
	if t.Artifact != nil && len(t.Artifact.Assets) > 0 {
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "LegacyAssetsNotSupported", Msg: fmt.Sprintf("Stack %s describes its assets in its metadata, as CDK v1 apps do, which this toolkit can't publish; deploy it with the CDK CLI", t.Artifact.DisplayName)}
	}
	return nil
}

// deploymentConfig is the DeploymentConfig every change set and direct deployment is created with: express mode or standard, and express mode's rollback when it is turned on explicitly.
func (t Target) deploymentConfig() *types.DeploymentConfig {
	dc := &types.DeploymentConfig{Mode: types.DeploymentConfigModeStandard}
	if t.Express {
		dc.Mode = types.DeploymentConfigModeExpress
		if t.Rollback == RollbackEnabled {
			dc.DisableRollback = aws.Bool(false)
		}
	}
	return dc
}

func deploymentError(msg, code string) error {
	return &cdkerr.Error{Kind: cdkerr.KindDeployment, Code: "DeploymentError", Msg: msg, DeploymentCode: code}
}
