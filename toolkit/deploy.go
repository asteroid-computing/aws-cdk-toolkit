// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsmiddleware "github.com/aws/aws-sdk-go-v2/aws/middleware"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/assets"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/bootstrap"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/deploy"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/diagnose"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/hotswap"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/logsmonitor"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/resourceimport"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/stackevents"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/validation"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/workgraph"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// DeployOptions are the options for [Toolkit.Deploy]: upstream's DeployOptions, without reuseAssets (K.3-D3).
type DeployOptions struct {
	// Stacks selects the stacks to deploy; the zero Selector selects every stack, those in nested assemblies included, with no expansion.
	// cdk deploy adds the stacks the ones named depend on, ExpandUpstream, which the default doesn't.
	Stacks cloudassembly.Selector

	// Method is how each stack is deployed: [*ChangeSetDeployment], [*DirectDeployment], [*ExecuteChangeSetDeployment] or [*HotswapDeployment]; nil means a change set, prepared and then executed, as cdk deploy does (EG-3).
	Method DeploymentMethod

	// RoleARN is the role CloudFormation deploys the stacks with, in place of each stack's execution role; placeholders such as ${AWS::AccountId} are replaced.
	RoleARN string

	// Force deploys a stack even when nothing changed: upstream's forceDeployment.
	Force bool

	// Rollback is whether a failed deployment rolls back.
	Rollback RollbackMode

	// OrphanFailedResourcesDuringRollback skips the resources that fail a rollback the deployment performs first, of a stack paused in a failed state: upstream's orphanFailedResourcesDuringRollback.
	// Upstream documents it as having no effect when rollback is off, but a stack paused in a failed state whose change set replaces a resource is rolled back first whatever the setting, and the option applies to that rollback too (K.3-D7).
	OrphanFailedResourcesDuringRollback bool

	// Concurrency is how many stacks are deployed at once; zero means 1, and a negative value is refused (G.8-D5).
	Concurrency int

	// Express deploys the stacks in CloudFormation's express mode.
	Express bool

	// StackEventPollingInterval is how long to wait between reads of a stack's events, and of its status; zero means each one's default, 2 s and 5 s.
	StackEventPollingInterval time.Duration

	// NotificationARNs are SNS topics to notify of the stacks' events, before each stack's own.
	NotificationARNs []string

	// ManageNotificationARNs sets each stack's topics to NotificationARNs and the stack's own even when both are empty, which removes every topic; otherwise a stack with neither keeps the topics it has (G.5-D4).
	ManageNotificationARNs bool

	// RollbackConfiguration is the CloudWatch alarms CloudFormation monitors while it deploys each stack, and for a time after, rolling the deployment back when one goes into the ALARM state: upstream's rollbackConfiguration.
	// Nil leaves each stack's triggers as they are, a configuration with no triggers removes them, and one with triggers sets them, as with NotificationARNs.
	RollbackConfiguration *RollbackConfiguration

	// Parameters are the stacks' parameter values; the zero value keeps every deployed value (G.5-D2).
	Parameters StackParameters

	// Tags are the stacks' tags, in place of each stack's own (EG-7).
	Tags []Tag

	// MigrateFile, when set, names a resources file `cdk migrate` wrote, such as the migrate.json beside the app it wrote: upstream's migrate.json, which upstream reads from the process's working directory.
	// When its Source is "localfile", or the ARN of a stack in the first selected stack's environment, that stack is first created by importing the resources the file names, and the file is deleted once they are imported; the deployment then deploys the stack as usual, adding its outputs and its CDKMetadata resource.
	// The import sends the role, the method and the rollback setting, keeps the deployed parameter values, and polls at StackEventPollingInterval; it sends none of the other options, such as the tags and the notification ARNs, which the deployment that follows applies, as upstream's sends none.
	// It isn't read for [ExecuteChangeSetDeployment], which upstream doesn't migrate for.
	MigrateFile string

	// OutputsFile, when set, is where the outputs of the stacks deployed are written, as JSON, in the format of the CDK CLI's --outputs-file (G.11).
	// The file is written once, when Deploy returns, however it returns, once the stacks are selected, with the outputs of the stacks that deployed.
	OutputsFile string

	// ForceAssetPublishing publishes every file asset, even those whose destinations have them already, without checking first: upstream's forceAssetPublishing.
	// A container image whose repository has its tag is still left as it is, as upstream's is, since the bootstrap repository's tags are immutable.
	ForceAssetPublishing bool

	// NoAssetParallelism builds and publishes one asset at a time: upstream's assetParallelism false.
	// Otherwise AssetBuildConcurrency assets are built at once, and 8 published at once, as upstream's are.
	NoAssetParallelism bool

	// AssetBuildConcurrency is how many assets are built at once, unless NoAssetParallelism is set; zero means 1, and a negative value is refused (I.1-D4).
	AssetBuildConcurrency int

	// AssetBuildTime is when the assets are built; the zero value builds every asset before any stack is deployed.
	AssetBuildTime AssetBuildTime

	// TraceLogs finds the CloudWatch Logs log groups of each stack deployed, once its deployment has started, and reports them as CDK_TOOLKIT_I5031, as upstream's traceLogs does; [Toolkit.WatchDeploy] tails them between deployments.
	TraceLogs bool
}

// AssetBuildTime is when [Toolkit.Deploy] builds the assets: upstream's AssetBuildTime.
type AssetBuildTime int

const (
	// AssetBuildAllBeforeDeploy builds every asset before any stack is deployed, so that a failed build fails the deployment before it changes anything: upstream's ALL_BEFORE_DEPLOY, its default.
	AssetBuildAllBeforeDeploy AssetBuildTime = iota

	// AssetBuildJustInTime builds each asset once the stacks its stack depends on are deployed, just before its stack needs it: upstream's JUST_IN_TIME.
	AssetBuildJustInTime
)

// DeploymentMethod is how a stack is deployed: [*ChangeSetDeployment], [*DirectDeployment], [*ExecuteChangeSetDeployment] or [*HotswapDeployment]: upstream's DeploymentMethod.
type DeploymentMethod interface {
	deploymentMethod()
}

// ChangeSetDeployment deploys a stack through a change set, which is prepared, approved and then executed: upstream's ChangeSetDeployment.
type ChangeSetDeployment struct {
	// Name is the change set's name; empty means cdk-deploy-change-set, the CDK CLI's.
	Name string

	// NoExecute prepares the change set and leaves it for someone to execute: upstream's execute false.
	NoExecute bool

	// ImportExistingResources has CloudFormation import resources that already exist, rather than fail to create them.
	ImportExistingResources bool

	// RevertDrift has CloudFormation bring resources that drifted back to the template.
	RevertDrift bool
}

// DirectDeployment deploys a stack without a change set, by CreateStack or UpdateStack: upstream's DirectDeployment.
type DirectDeployment struct{}

// ExecuteChangeSetDeployment executes a change set an earlier command prepared, as the CDK CLI's --method=execute-change-set does: upstream's ExecuteChangeSetDeployment.
// The stacks' assets are taken to be published already, as the command that prepared the change set publishes them.
type ExecuteChangeSetDeployment struct {
	// Name is the change set's name or ARN; empty means cdk-deploy-change-set.
	Name string
}

// HotswapDeployment deploys a stack's changes by updating the affected resources through their own APIs, short-circuiting CloudFormation, where it can: upstream's HotswapDeployment.
// It deliberately introduces drift, so it is for development only; see the toolkit's Hotswap section.
type HotswapDeployment struct {
	// Fallback deploys the stack when a change can't be hotswapped, or the template can't be resolved; nil skips such changes, leaving them undeployed: upstream's fallback.
	Fallback HotswapFallback

	// ECS is how an ECS service is redeployed when its task definition is hotswapped: upstream's properties.ecs.
	ECS ECSHotswapProperties
}

// ECSHotswapProperties are how an ECS service is redeployed when its task definition is hotswapped: upstream's EcsHotswapProperties.
// Their zero values are upstream's defaults, and a negative value is refused before the app is synthesized.
type ECSHotswapProperties struct {
	// MinimumHealthyPercent is the lower limit on the service's running tasks during the deployment, as a percentage of its desired count; zero, upstream's default, replaces every task at once.
	MinimumHealthyPercent int

	// MaximumHealthyPercent is the upper limit on the service's running and pending tasks during the deployment, as a percentage of its desired count; zero leaves the service's own.
	MaximumHealthyPercent int

	// StabilizationTimeout is how long each service is waited for to become stable; zero means 600 s.
	StabilizationTimeout time.Duration
}

// validate refuses negative properties, with upstream's codes.
func (p ECSHotswapProperties) validate() error {
	switch {
	case p.MinimumHealthyPercent < 0:
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "InvalidEcsMinHealthyPercent", Msg: "hotswap-ecs-minimum-healthy-percent can't be a negative number"}
	case p.MaximumHealthyPercent < 0:
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "InvalidEcsMaxHealthyPercent", Msg: "hotswap-ecs-maximum-healthy-percent can't be a negative number"}
	case p.StabilizationTimeout < 0:
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "InvalidEcsStabilizationTimeout", Msg: "hotswap-ecs-stabilization-timeout-seconds can't be a negative number"}
	}
	return nil
}

// HotswapFallback is how a [HotswapDeployment] deploys a stack it can't hotswap: [*ChangeSetDeployment] or [*DirectDeployment] (M.1-D4).
type HotswapFallback interface {
	DeploymentMethod
	hotswapFallback()
}

func (*ChangeSetDeployment) deploymentMethod()        {}
func (*DirectDeployment) deploymentMethod()           {}
func (*ExecuteChangeSetDeployment) deploymentMethod() {}
func (*HotswapDeployment) deploymentMethod()          {}

func (*ChangeSetDeployment) hotswapFallback() {}
func (*DirectDeployment) hotswapFallback()    {}

// RollbackMode is whether a failed deployment rolls back (G.1-D4).
type RollbackMode int

const (
	// RollbackDefault rolls back, except in express mode, where CloudFormation doesn't unless told to.
	RollbackDefault RollbackMode = iota

	// RollbackEnabled rolls back, in express mode too.
	RollbackEnabled

	// RollbackDisabled leaves a stack as the failure left it, the CLI's --no-rollback.
	RollbackDisabled
)

// rollback returns m as deploy's.
func (m RollbackMode) rollback() deploy.Rollback {
	switch m {
	case RollbackEnabled:
		return deploy.RollbackEnabled
	case RollbackDisabled:
		return deploy.RollbackDisabled
	}
	return deploy.RollbackDefault
}

// RollbackConfiguration is the CloudFormation rollback triggers of a deployment: upstream's RollbackConfiguration.
// See https://docs.aws.amazon.com/AWSCloudFormation/latest/UserGuide/using-cfn-rollback-triggers.html.
type RollbackConfiguration struct {
	// Triggers are the CloudWatch alarms CloudFormation monitors, at most 5.
	Triggers []RollbackTrigger

	// MonitoringTime is how long CloudFormation goes on monitoring the triggers once the stack's operation is complete, a whole number of minutes from 0 to 180; zero means only while the operation is in progress, CloudFormation's default.
	MonitoringTime time.Duration
}

// RollbackTrigger is a CloudWatch alarm CloudFormation monitors while it deploys a stack: upstream's RollbackTrigger.
type RollbackTrigger struct {
	// ARN is the alarm's ARN.
	ARN string

	// Type is the alarm's resource type; the zero value means [RollbackTriggerAlarm].
	// A composite alarm's ARN can't be told from a metric alarm's, so a composite alarm needs [RollbackTriggerCompositeAlarm].
	Type RollbackTriggerType
}

// RollbackTriggerType is the resource type of a rollback trigger's alarm: upstream's RollbackTriggerType.
type RollbackTriggerType string

const (
	// RollbackTriggerAlarm is a CloudWatch metric alarm, AWS::CloudWatch::Alarm.
	RollbackTriggerAlarm RollbackTriggerType = "AWS::CloudWatch::Alarm"

	// RollbackTriggerCompositeAlarm is a CloudWatch composite alarm, AWS::CloudWatch::CompositeAlarm.
	RollbackTriggerCompositeAlarm RollbackTriggerType = "AWS::CloudWatch::CompositeAlarm"
)

// maxRollbackTriggers and maxMonitoringTime are the limits CloudFormation sets on a rollback configuration.
const (
	maxRollbackTriggers = 5
	maxMonitoringTime   = 180 * time.Minute
)

// cloudFormation validates c and returns it as CloudFormation takes it, or nil when c is nil: upstream's toCloudFormationRollbackConfiguration.
// The triggers are never nil, so that a configuration with none removes the stack's, and the monitoring time is always sent, 0 included, where upstream sends none when none is given, since a zero Duration can't tell none from 0, and CloudFormation doesn't say that an omitted monitoring time replaces the stack's.
// It fails with a [cdkerr.KindToolkit] error with Code "InvalidRollbackConfiguration" when c has more than 5 triggers, a trigger's ARN isn't a CloudWatch alarm's, or the monitoring time isn't a whole number of minutes from 0 to 180.
func (c *RollbackConfiguration) cloudFormation() (*types.RollbackConfiguration, error) {
	if c == nil {
		return nil, nil
	}
	invalid := func(format string, args ...any) error {
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "InvalidRollbackConfiguration", Msg: fmt.Sprintf(format, args...)}
	}
	if len(c.Triggers) > maxRollbackTriggers {
		return nil, invalid("a maximum of %d rollback triggers can be specified, got %d", maxRollbackTriggers, len(c.Triggers))
	}
	out := &types.RollbackConfiguration{RollbackTriggers: make([]types.RollbackTrigger, 0, len(c.Triggers))}
	for _, tr := range c.Triggers {
		if !deploy.ValidateCloudWatchAlarmARN(tr.ARN) {
			return nil, invalid("rollback trigger arn %s is not a valid CloudWatch alarm arn", tr.ARN)
		}
		out.RollbackTriggers = append(out.RollbackTriggers, types.RollbackTrigger{Arn: aws.String(tr.ARN), Type: aws.String(string(cmp.Or(tr.Type, RollbackTriggerAlarm)))})
	}
	if t := c.MonitoringTime; t%time.Minute != 0 || t < 0 || t > maxMonitoringTime {
		return nil, invalid("monitoring time must be a whole number between 0 and %d minutes, got %v", int(maxMonitoringTime/time.Minute), t.Minutes())
	}
	out.MonitoringTimeInMinutes = aws.Int32(int32(c.MonitoringTime / time.Minute))
	return out, nil
}

// StackParameters are the parameter values a deployment sets, and what happens to the parameters it doesn't set: upstream's StackParameters (G.5-D3).
// The zero value keeps every parameter's deployed value, upstream's onlyExisting, which upstream documents as the default and the CDK CLI uses (G.5-D2).
type StackParameters struct {
	// Values are the values to set, keyed by "Param" for every stack, or "Stack:Param" for the stack named Stack, whose values override those for every stack.
	Values map[string]string

	// ReplaceExisting drops the deployed values of the parameters Values doesn't set, so that they take the template's defaults: with Values, upstream's exactly.
	ReplaceExisting bool
}

// DeployResult is what [Toolkit.Deploy] deployed: upstream's DeployResult.
type DeployResult struct {
	// Stacks are the stacks deployed, or left unchanged, in the order they finished; a stack with no resources has no entry.
	Stacks []DeployedStack
}

// DeployedStack is one stack [Toolkit.Deploy] deployed, or left unchanged: upstream's DeployedStack.
type DeployedStack struct {
	// StackName is the name the stack is deployed as.
	StackName string

	// HierarchicalID is the stack's hierarchical ID, such as "Stage/Stack".
	HierarchicalID string

	// Environment is the stack's environment, resolved, so that an environment-agnostic stack's names the account and region it was deployed to, where upstream's is the manifest's (G.8-D6).
	Environment cloudassembly.Environment

	// StackARN is the stack's ARN.
	StackARN string

	// Outputs are the stack's outputs, by key; empty, not nil, when it has none.
	Outputs map[string]string

	// DeleteFailures are the resources CloudFormation failed to delete during an update, and skipped.
	DeleteFailures []iohost.ResourceDeleteFailure
}

// Deploy produces the cloud assembly from src and deploys the selected stacks, each after the stacks it depends on, Concurrency at once: upstream's deploy.
//
// The selected stacks' validation findings are checked first, as [Toolkit.Synth] checks them; a selection of no stacks gets CDK_TOOLKIT_E5001 and an empty result.
//
// The stacks' assets, those of their asset manifests, the template asset aws-cdk-lib's default synthesizer gives every stack included, are built and published as [Toolkit.PublishAssets] builds and publishes them, each one before the stack that needs it: every build before any stack, unless AssetBuildTime says just in time, AssetBuildConcurrency builds and 8 publishes at once, or one of each with NoAssetParallelism.
// Unless ForceAssetPublishing is set, the destinations that have their assets already are left out first, as I.2's pruning leaves them out, following the cross-account rule of each stack's environment, read from its toolkit stack once per environment, so that where publishing to another account's bucket is forbidden an object in such a bucket isn't taken as published, where upstream's check reads no rule and takes it as published (H.2-D5).
// Each build and publish is a span, CDK_TOOLKIT_I5210 and CDK_TOOLKIT_I5220, around the publisher's messages, and container images are built and pushed with the docker CLI that CDK_DOCKER names, or docker, run with the process's environment (H.3-D2).
// [ExecuteChangeSetDeployment] builds and publishes nothing, as upstream's doesn't, since the command that prepared the change set published them; the destinations are still checked unless forced, as upstream's are.
// A template too large to pass to CloudFormation directly, from a stack that doesn't publish its template as an asset, is uploaded to the environment's staging bucket before its stack's change set is created, outside any span, unforced, with the cross-account rule of the stack's environment, as the CDK CLI uploads it.
// It is built and then published, as H.2 has it, so its messages are a build's and a publish's, where upstream's legacy publishAssets sends one start and one success for both; and the toolkit stack is read for the cross-account rule once per environment, when assets are checked or published or such a template is uploaded, where upstream reads it for every stack it deploys.
//
// Each stack is deployed as upstream's deploy action deploys it.
// A stack with no resources is skipped, with CDK_TOOLKIT_W5021, or, when it exists, deleted, with CDK_TOOLKIT_W5022, as [Toolkit.Destroy] deletes it, asking CDK_TOOLKIT_I7010, whose decline fails the stack with Code "DestroyAborted"; it is deleted with opts.RoleARN and StackEventPollingInterval, where upstream's polls at the defaults (K.3-D9).
// Otherwise the stack is looked up with its deploy role assumed, its bootstrap stack's version checked, and deployed with its execution role, or opts.RoleARN, both with their placeholders replaced, by the method opts.Method names.
// Its CreateStack, UpdateStack or CreateChangeSet call carries opts.RollbackConfiguration, unless that is nil, and a deployment whose configuration differs from the stack's isn't skipped, the triggers compared in any order and a missing monitoring time as 0.
// A change set is prepared first, unless the deployment would change nothing, which is skipped, unless forced; then CDK_TOOLKIT_I5060 asks to deploy it, unless it has no changes.
// Its question is the stack's diff, its nested stacks' included, through the change set and the change sets it created for them, then the motivation: the security diff and "Stack includes security-sensitive updates" when the diff changes permissions, and the stack diff and "Stack includes updates" otherwise, as upstream's are.
// Its payload carries the permission change, the diffs shown as a tree, their destructive changes and the change set; a host applies an approval policy, such as the CDK CLI's --require-approval, with [iohost.NeedsApproval].
// The deployed templates are read through the deploy role, once, after the skip check and before the change set is prepared.
// A direct deployment asks before it starts, with the diff of the templates, which it reads then, and no change set, as upstream's does.
// An existing change set, for [ExecuteChangeSetDeployment], is waited for and checked, then CDK_TOOLKIT_I5060 asks to deploy it even when it has no changes, and it is described again when it is executed, failing then unless it can be, as upstream's is.
// CDK_TOOLKIT_I5060 defaults to yes, so that a host that doesn't answer requests, console.Default() included, deploys without asking, as upstream's non-interactive host does; a decline fails the stack with a [cdkerr.KindAborted] error with Code "DeployAborted".
//
// [HotswapDeployment] sends CDK_TOOLKIT_W5400 once, before any stack, and asks CDK_TOOLKIT_I5060 for each stack before it starts, as a direct deployment does, and its fallback doesn't ask again (M.1-D5).
// Each stack is then looked up, its parameters resolved, and skipped when nothing changed, with "hotswap deployment skipped - no changes were detected (use --force to override)", its template body prepared and published as for any method, and its changes hotswapped, as the toolkit's Hotswap section describes.
// A stack hotswapped gets a recommendation to include --revert-drift in its next deployment that isn't a hotswap; one that can't be is deployed by the fallback, whose CloudFormation calls carry the user agent cdk-hotswap/fallback, or, without a fallback, left as it is, a no-op.
// A failed hotswap fails the stack, and isn't deployed by the fallback.
//
// With opts.MigrateFile, unless the method is [ExecuteChangeSetDeployment], the file is read and checked before any AWS call, failing with a [cdkerr.KindToolkit] error naming it when it is missing or malformed; then, when it applies to the first selected stack's environment, that stack is created by importing the resources it names, as upstream's migration creates it, before any asset is published: "<display name>: creating stack for resource migration..." and "...: importing resources into stack...", an IMPORT change set of a copy of the stack's template without its CDKMetadata resource and its Outputs, executed without asking CDK_TOOLKIT_I5060, "✅  <display name>", CDK_TOOLKIT_I5002 with the time it took, the file deleted, and "...: applying CDKMetadata and Outputs to stack (if applicable)...".
// The import keeps the deployed parameter values and is skipped when it would change nothing, as a deployment is; a failure sends CDK_TOOLKIT_E3900 and fails the deployment before anything else is deployed, and keeps the file.
// A direct method, or a hotswap one whose fallback is direct, fails the import with Code "ImportRequiresChangeSet", and a change set that isn't executed, or a hotswap method without a fallback, fails it naming the file, before the stack is looked up; a stack that must be rolled back first fails it with Code "ImportNeedsRollback", after its change set is removed.
//
// The deployment is a span, CDK_TOOLKIT_I5100 to CDK_TOOLKIT_I5001.
// A stack paused in a failed state is rolled back first, as [Toolkit.Rollback] rolls it back, with opts.RoleARN and the polling interval, once CDK_TOOLKIT_I5050 confirms it, and deployed again with rollback enabled: through a new change set, the deployment's or a hotswap's fallback's, which CDK_TOOLKIT_I5060 asks about again, with the rolled-back stack's diff, unless it has no changes, or directly or by a hotswap, without asking again.
// A change set that replaces a resource with rollback disabled, in express mode too, asks CDK_TOOLKIT_I5050 too, and a standard one is then executed again, the change set approved, with rollback enabled, where upstream prepares a new one and executes it.
// An express change set's rollback is fixed when it is created, so for one a new change set is prepared with rollback enabled, as upstream's is, and CDK_TOOLKIT_I5060 asks again before it is executed; an existing express change set, for [ExecuteChangeSetDeployment], can't be prepared again, so it fails at once, before CDK_TOOLKIT_I5050, with a [cdkerr.KindToolkit] error with Code "ExpressReplacementRequiresRollback" (K.3-D5, as amended).
// A stack an express deployment left UPDATE_FAILED refuses a change set that would roll back or replaces a resource, whatever mode is asked for, with upstream's [cdkerr.KindToolkit] error with Code "ExpressStackFailPaused", before anything is executed or rolled back.
// Declining CDK_TOOLKIT_I5050 fails the stack with Code "RollbackAborted", or "ReplacementRollbackAborted".
// Every message of the rollback carries the deploy action, its work's included, the event monitor's among them, where upstream's work sends its own with the rollback action (K.3-D8).
// A deployed stack gets CDK_TOOLKIT_I5900, with "(no changes)" when nothing changed, CDK_TOOLKIT_I5000, CDK_TOOLKIT_W5902 for the resources express mode left stabilizing, and CDK_TOOLKIT_I5901 with its outputs and its ARN.
// A change set that was executed, or a direct deployment that wasn't a no-op, also deletes the CDK CLI's hotswap cache for the stack, in the stack's assembly's directory (G.6-D5).
//
// A stack's error is "<stack name> failed: " and its cause, which errors.Is and errors.As find, as they do a cancellation's (K.3-D11); the errors of stacks that failed together are joined.
// A change set the deployment prepared and didn't execute is deleted on every way out, and with it a stack that was only its shell.
//
// It departs from upstream in twenty-five places:
//
//   - a negative Concurrency or AssetBuildConcurrency is refused before synthesis, and an AssetBuildConcurrency of zero means 1, where upstream's work graph never settles for either (G.8-D5, I.1-D4);
//   - an invalid RollbackConfiguration is refused before synthesis, with Code "InvalidRollbackConfiguration", where upstream refuses it as it deploys each stack with resources;
//   - a RollbackConfiguration's monitoring time is always sent, a zero MonitoringTime as 0, where upstream sends none when none is given;
//   - the migrate file is the one MigrateFile names, where upstream reads and deletes migrate.json in the process's working directory;
//   - a migrate file that is missing or malformed fails the deployment before any AWS call, where upstream deploys as if there were none;
//   - a migration through a change set that isn't executed, or a hotswap without a fallback, is refused before the stack is looked up, where upstream imports nothing and still deletes the file;
//   - the direct method is refused before the stack is looked up, where upstream refuses it after deleting a stack whose creation failed;
//   - the migration's import submits a copy of the stack's template, so that the deployment that follows, and its approval, see the synthesized template with its Outputs and CDKMetadata, where upstream strips the stack's own template and deploys a stack whose template isn't published from the stripped one;
//   - an import into a stack that must be rolled back first removes its change set and fails with Code "ImportNeedsRollback", where upstream leaves the change set and fails with an internal error;
//   - the migration's import polls at StackEventPollingInterval, where upstream's polls at the defaults, and CDK_TOOLKIT_I5002's text has no stray quotes;
//   - when a stack fails, the stacks deployed until then are returned beside the errors of every stack that failed, joined, where upstream rejects with the last error only (EI-1, EI-4);
//   - each result's environment is resolved (G.8-D6);
//   - the CDK_TOOLKIT_I5060 request carries the change set, which upstream's lacks, and its diffs as a tree of the stack and its nested stacks, where upstream's are a map by name;
//   - the approval's diff of a nested stack goes through the change set the stack's change set created for it, where upstream diffs nested stacks by their templates alone;
//   - after a rollback the deployment performs first, the new change set is approved again before it is executed, where upstream asks once, before the rollback, so that changes the approved diff didn't show are deployed unasked;
//   - a REVIEW_IN_PROGRESS stack's deployed template is empty, without a GetTemplate call, where upstream calls it, though such a stack has never been deployed;
//   - the deployed templates are read through the deploy role, and for a change set after the skip check, where upstream reads them through the lookup role before it;
//   - a stack's error wraps its cause, so that errors.As finds a deployment's or a bootstrap stack's error directly, where upstream's is a new error naming the cause's code (K.3-D11);
//   - the outputs file is written once, when Deploy returns, however it returns, where upstream writes it after each stack that gets far enough; a file that can't be written is joined with the deployment's error, or returned beside the result of a deployment that succeeded, where upstream's write error replaces the deployment's; and two selected stacks with one name fail the action before anything is deployed, where upstream writes the outputs of whichever finished last (G.11-D3, G.11-D4, G.11-D6);
//   - every message of a rollback the deployment performs first carries the deploy action, where upstream's work sends its own with the rollback action (K.3-D8);
//   - a stack's span ends when the stack fails, with its usual "Total time" text, where upstream leaves it open (K.3-D10), and so does an asset's when its build or publish fails;
//   - a standard change set that replaces a resource, in a deployment with rollback disabled, is executed again with rollback enabled once CDK_TOOLKIT_I5050 confirms it, so that the change set executed is the one approved, where upstream removes it and executes a new one nobody approved; an express one, whose rollback can't change, is replaced by a new one that CDK_TOOLKIT_I5060 asks about again, and an existing express one fails at once, where upstream describes it again and fails with DeployLoopUnstable (K.3-D5, as amended);
//   - a stack with no resources is deleted polling at StackEventPollingInterval, where upstream polls at the defaults whatever the option says (K.3-D9);
//   - leaving out the destinations that have their assets already follows the cross-account rule, as publishing does, where upstream's check doesn't (H.2-D5);
//   - each asset event's payload carries its asset, the entry's own progress and the stack name of the call's own entry, where upstream's carries no asset, a percentage that passes 100, and the first caller's stack name (H.2-D8).
//
// Cancelling ctx stops new deployments, builds and publishes; a CloudFormation operation already started goes on, and an upload already started is stopped, as the toolkit's Cancellation section says.
func (t *Toolkit) Deploy(ctx context.Context, src Source, opts DeployOptions) (*DeployResult, error) {
	if opts.Concurrency < 0 {
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("the deploy concurrency must not be negative, got %d", opts.Concurrency)}
	}
	if opts.AssetBuildConcurrency < 0 {
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("the asset build concurrency must not be negative, got %d", opts.AssetBuildConcurrency)}
	}
	if m, ok := opts.Method.(*HotswapDeployment); ok {
		if err := m.ECS.validate(); err != nil {
			return nil, err
		}
	}
	if _, err := opts.RollbackConfiguration.cloudFormation(); err != nil {
		return nil, err
	}
	start := time.Now()
	sv := t.services(iohost.ActionDeploy)
	a, err := synthAndMeasure(ctx, sv, src, opts.Stacks)
	if err != nil {
		return nil, err
	}
	defer a.Close()
	return t.deploy(ctx, sv, a.Assembly, time.Since(start), opts, deployExtras{})
}

// deployExtras are what a deployment a watch makes adds to [DeployOptions].
type deployExtras struct {
	// cfn are options for the CloudFormation clients of the stacks' deployments, such as watch's user agent.
	cfn []func(*cloudformation.Options)

	// monitor is the watch's log monitor, which TraceLogs adds each stack's log groups to; nil means a monitor of the deployment's own, which is never started.
	monitor *logsmonitor.Monitor
}

// deployment is what the deployments of one deploy action's stacks share.
type deployment struct {
	t             *Toolkit
	sv            services
	a             *cloudassembly.Assembly
	opts          DeployOptions
	method        DeploymentMethod
	stacks        []*cloudassembly.Stack // the selection, which gives each stack's place
	access        *awsauth.Access
	registry      *bootstrap.Registry
	steps         *assetSteps
	outputs       *deploy.OutputsFile // nil without an outputs file
	rollbackConf  *types.RollbackConfiguration
	synthDuration time.Duration
	extra         deployExtras
}

// deploy deploys the selected stacks of a: upstream's _deploy.
func (t *Toolkit) deploy(ctx context.Context, sv services, a *cloudassembly.Assembly, synthDuration time.Duration, opts DeployOptions, extra deployExtras) (res *DeployResult, err error) {
	io := sv.io
	selection, err := selectStacks(a, opts.Stacks)
	if err != nil {
		return nil, err
	}
	if err := validation.Check(ctx, io, a, selection.Stacks, t.failAt); err != nil {
		return nil, err
	}
	d := &deployment{t: t, sv: sv, a: a, opts: opts, method: opts.Method, stacks: selection.Stacks, synthDuration: synthDuration, extra: extra}
	if d.rollbackConf, err = opts.RollbackConfiguration.cloudFormation(); err != nil {
		return nil, err
	}
	if opts.TraceLogs && d.extra.monitor == nil {
		d.extra.monitor = logsmonitor.New(io, time.Time{})
	}
	if d.method == nil {
		d.method = &ChangeSetDeployment{}
	}
	if opts.OutputsFile != "" {
		if err := outputsFileClash(selection.Stacks); err != nil {
			return nil, err
		}
		d.outputs = deploy.NewOutputsFile(opts.OutputsFile)
		// Written on every way out, after the stacks have finished (G.11-D3); Write takes no context, so a cancelled one can't stop it.
		defer func() {
			if werr := d.outputs.Write(); werr != nil {
				err = errors.Join(err, werr)
			}
		}()
	}
	if len(selection.Stacks) == 0 {
		if err := io.Notify(ctx, iohost.ToolkitE5001.Msg("This app contains no stacks", nil)); err != nil {
			return nil, err
		}
		return &DeployResult{Stacks: []DeployedStack{}}, nil
	}

	// The migrate file is read and checked before any AWS call, as a file the caller names.
	var migrateFile *resourceimport.MigrateFile
	if _, ok := d.method.(*ExecuteChangeSetDeployment); !ok && opts.MigrateFile != "" {
		if migrateFile, err = resourceimport.ReadMigrateFile(opts.MigrateFile); err != nil {
			return nil, err
		}
	}

	g, err := workgraph.Build(selection.Stacks, workgraph.BuildOptions{JustInTime: opts.AssetBuildTime == AssetBuildJustInTime})
	if err != nil {
		return nil, err
	}
	p, err := sv.aws(ctx)
	if err != nil {
		return nil, err
	}
	d.registry = t.newRegistry(io)
	d.access = awsauth.NewAccess(p, io, d.registry)
	d.steps = newAssetSteps(io, d.access, d.registry)
	if migrateFile != nil {
		if err := d.migrate(ctx, selection.Stacks[0], migrateFile); err != nil {
			return nil, err
		}
	}
	if _, ok := d.method.(*HotswapDeployment); ok {
		if err := io.Notify(ctx, iohost.ToolkitW5400.Msg("⚠️ Hotswap deployments deliberately introduce CloudFormation drift to speed up deployments\n⚠️ They should only be used for development - never use them for your production Stacks!", nil)); err != nil {
			return nil, err
		}
	}
	// The published assets are left out for every method, the execute-change-set method's included, as upstream's are.
	if !opts.ForceAssetPublishing {
		if err := g.RemovePublished(ctx, io, d.steps.isPublished); err != nil {
			return nil, err
		}
	}
	actions := workgraph.Actions[*DeployedStack]{
		Stack: func(ctx context.Context, n *workgraph.StackNode) (*DeployedStack, error) {
			r, err := d.deployStack(ctx, n.Stack)
			if err != nil {
				// The error names the stack and wraps its cause, so that errors.As finds a deployment's or a bootstrap stack's error, where upstream's is a new error naming the cause's code (K.3-D11).
				return nil, fmt.Errorf("%s failed: %w", n.Stack.StackName, err)
			}
			return r, nil
		},
	}
	// The execute-change-set method's asset nodes have no action, as upstream's are NOOP: the command that prepared the change set published the assets.
	// The markers have none either way.
	if _, ok := d.method.(*ExecuteChangeSetDeployment); !ok {
		actions.AssetBuild = d.steps.build
		actions.AssetPublish = func(ctx context.Context, n *workgraph.AssetPublishNode) error {
			return d.steps.publish(ctx, n, opts.ForceAssetPublishing)
		}
	}
	results, runErr := workgraph.Run(ctx, io, g, deployLimits(opts), actions)
	res = &DeployResult{Stacks: []DeployedStack{}}
	for _, r := range results {
		// A stack with no resources has no entry.
		if r != nil {
			res.Stacks = append(res.Stacks, *r)
		}
	}
	return res, runErr
}

// outputsFileClash fails when two of the stacks have one name, so that the outputs file would hold one's outputs only (G.11-D6).
func outputsFileClash(stacks []*cloudassembly.Stack) error {
	seen := map[string]*cloudassembly.Stack{}
	for _, s := range stacks {
		if other, ok := seen[s.StackName]; ok {
			return &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("Stacks %s (%s) and %s (%s) are both named %s, so the outputs file can't hold the outputs of both; deploy them separately", other.HierarchicalID(), other.Environment.Name, s.HierarchicalID(), s.Environment.Name, s.StackName)}
		}
		seen[s.StackName] = s
	}
	return nil
}

// deployLimits returns the work graph's limits for opts, which Deploy has checked aren't negative: upstream's graphConcurrency, with zero meaning each default (G.8-D5, I.1-D4).
// Stacks are deployed Concurrency at once, or one; assets are built AssetBuildConcurrency at once, or one, and published 8 at once, or one of each without asset parallelism.
func deployLimits(opts DeployOptions) workgraph.Limits {
	limits := workgraph.Limits{Stack: cmp.Or(opts.Concurrency, 1), AssetBuild: 1, AssetPublish: 1}
	if !opts.NoAssetParallelism {
		limits.AssetBuild = cmp.Or(opts.AssetBuildConcurrency, 1)
		limits.AssetPublish = 8
	}
	return limits
}

// deployStack deploys one stack: upstream's deployStack callback.
// A stack with no resources returns no result.
func (d *deployment) deployStack(ctx context.Context, s *cloudassembly.Stack) (*DeployedStack, error) {
	io := d.sv.io
	if len(d.stacks) != 1 {
		if err := io.Infof(ctx, "%s", s.DisplayName); err != nil {
			return nil, err
		}
	}
	template, err := cfntemplate.ReadTemplateFile(s.TemplatePath())
	if err != nil {
		return nil, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: "reading the template of stack " + s.DisplayName, Err: err}
	}
	resources := 0
	if r, ok := template.Get("Resources"); ok {
		if r, ok := r.(*cfntemplate.Object); ok {
			resources = r.Len()
		}
	}
	if resources == 0 {
		return nil, d.deployEmptyStack(ctx, s)
	}
	arns, err := deploy.NotificationARNs(d.opts.NotificationARNs, d.opts.ManageNotificationARNs, s.NotificationARNs)
	if err != nil {
		return nil, err
	}
	target, err := d.target(ctx, s)
	if err != nil {
		return nil, err
	}
	st := &stackDeployment{d: d, s: s, target: target, template: template, arns: arns}
	return st.run(ctx, resources)
}

// deployEmptyStack skips a stack with no resources, or deletes it when it exists, as the destroy action does.
func (d *deployment) deployEmptyStack(ctx context.Context, s *cloudassembly.Stack) error {
	io := d.sv.io
	target, err := d.access.ForStack(ctx, s, awsauth.ForReading)
	if err != nil {
		return err
	}
	existing, err := cfnstack.Lookup(ctx, cloudformation.NewFromConfig(target.Config, awsauth.CloudFormationOptions), s.StackName, false)
	if err != nil {
		return err
	}
	if !existing.Exists() {
		return io.Notify(ctx, iohost.ToolkitW5021.Msg(s.DisplayName+": stack has no resources, skipping deployment.", nil))
	}
	if err := io.Notify(ctx, iohost.ToolkitW5022.Msg(s.DisplayName+": stack has no resources, deleting existing stack.", nil)); err != nil {
		return err
	}
	// The deployment's polling interval is passed with the role, which fixes an upstream defect (K.3-D9, #82): upstream passes only the role, so the stack is deleted polling at the defaults, whatever stackEventPollingInterval says.
	// Express isn't passed, as upstream doesn't pass it.
	_, err = d.t.destroy(ctx, d.sv, d.a, "deploy", DestroyOptions{
		Stacks:                    cloudassembly.Selector{Strategy: cloudassembly.StrategyPatternMustMatchSingle, Patterns: []string{s.HierarchicalID()}},
		RoleARN:                   d.opts.RoleARN,
		StackEventPollingInterval: d.opts.StackEventPollingInterval,
	})
	return err
}

// stackTarget is a stack's environment, accessed for deploying it: what upstream's Deployments.deployStack prepares on every call, here once per stack (G.1-D2).
type stackTarget struct {
	env       cloudassembly.Environment
	bootstrap *bootstrap.Environment // the environment's bootstrap stack, read through the deploy role
	cfn       *cloudformation.Client
	role      string // the execution role, its placeholders replaced
	diagnoser *diagnose.Diagnoser
}

// target accesses the stack's environment with its deploy role, checks the bootstrap stack's version, and replaces the execution role's placeholders.
func (d *deployment) target(ctx context.Context, s *cloudassembly.Stack) (stackTarget, error) {
	io := d.sv.io
	t, err := d.access.ForStack(ctx, s, awsauth.ForWriting)
	if err != nil {
		return stackTarget{}, err
	}
	env := d.registry.For(t.Environment, t.Config)
	var required *int
	if s.RequiresBootstrapStackVersion > 0 {
		required = &s.RequiresBootstrapStackVersion
	}
	if err := env.ValidateStackVersion(ctx, s.StackName, required, s.BootstrapStackVersionSSMParameter); err != nil {
		return stackTarget{}, err
	}
	role, err := cloudassembly.ResolvePlaceholders(ctx, cmp.Or(d.opts.RoleARN, s.CloudFormationExecutionRoleARN), d.access.Placeholders(t.Environment))
	if err != nil {
		return stackTarget{}, err
	}
	cfn := cloudformation.NewFromConfig(t.Config, append([]func(*cloudformation.Options){awsauth.CloudFormationOptions}, d.extra.cfn...)...)
	toolkitVersion := func(ctx context.Context) (int, error) {
		info, err := env.Toolkit(ctx)
		if err != nil {
			return 0, err
		}
		return info.Version()
	}
	// The investigations read through the lookup role, or the deploy role when the lookup role can't be used, reached only once a deployment fails.
	exploration := func(ctx context.Context) (aws.Config, error) {
		lookup, err := d.access.ForLookupBestEffort(ctx, s)
		return lookup.Config, err
	}
	diagnoser := diagnose.New(diagnose.Options{CFN: cfn, IO: io, Tracer: diagnose.NewStackTracer(s), TopLevelStackHierarchicalID: s.HierarchicalID(), ToolkitVersion: toolkitVersion, Exploration: exploration})
	return stackTarget{env: t.Environment, bootstrap: env, cfn: cfn, role: role, diagnoser: diagnoser}, nil
}

// stackDeployment is the deployment of one stack.
type stackDeployment struct {
	d        *deployment
	s        *cloudassembly.Stack
	target   stackTarget
	template *cfntemplate.Object
	arns     []string

	cs   *deploy.ChangeSet // the change set prepared or found last, which Cleanup removes unless kept
	keep bool              // the change set is the deployment's result, as with NoExecute

	approvedTemplate *cfntemplate.Object // the deployed template an existing change set's approval read, which the first pass reuses
}

// pass is what one pass of the deploy loop deploys: a result already final, such as a skip's or a hotswap's; a change set to execute; or a direct deployment.
type pass struct {
	final  *deploy.Deployed
	cs     *deploy.ChangeSet
	direct *deploy.DirectOptions

	// noExecute leaves the change set for someone to execute, as the method that prepared it says: the deployment's, or a hotswap's fallback.
	noExecute bool

	// approval is what CDK_TOOLKIT_I5060's diff of the pass's change set is computed from, for a change-set deployment, and nil for any other.
	approval *approval
}

// approval is what CDK_TOOLKIT_I5060's diff is computed from besides the change set: the stack's deployed template and its CDK-managed nested stacks', deployed and synthesized.
type approval struct {
	deployed *cfntemplate.Object
	nested   map[string]cfnstack.NestedStack
}

// readApproval reads what CDK_TOOLKIT_I5060's diff is computed from, for deployed, the stack as it was looked up: its deployed template, as a change set's description is checked against it, and its nested stacks', through the deploy role.
func (st *stackDeployment) readApproval(ctx context.Context, deployed *cfnstack.Stack) (*approval, error) {
	template, err := deploy.DeployedTemplate(ctx, deployed)
	if err != nil {
		return nil, err
	}
	nested, err := cfnstack.LoadNested(ctx, st.target.cfn, st.s, st.template)
	if err != nil {
		return nil, err
	}
	return &approval{deployed: template, nested: nested}, nil
}

// lookupApproval looks the stack up and reads what CDK_TOOLKIT_I5060's diff is computed from, for an approval whose pass read nothing: a direct or hotswap deployment's, or a hotswap's fallback change set's.
func (st *stackDeployment) lookupApproval(ctx context.Context) (*approval, error) {
	existing, err := cfnstack.Lookup(ctx, st.target.cfn, st.s.StackName, false)
	if err != nil {
		return nil, err
	}
	return st.readApproval(ctx, existing)
}

// run deploys the stack, which has resources resources.
func (st *stackDeployment) run(ctx context.Context, resources int) (_ *DeployedStack, err error) {
	d, s := st.d, st.s
	// The change set left unexecuted is removed on every way out (G.1-D8, G.10).
	defer func() {
		if st.cs != nil && !st.keep {
			if cerr := st.cs.Cleanup(ctx); cerr != nil {
				err = errors.Join(err, cerr)
			}
		}
	}()
	rollback := d.opts.Rollback.rollback()

	// A change set is prepared before approval, so that the request carries it; a direct deployment does all its work after (EG-3).
	// An existing change set is waited for and checked before approval, and always approved, then described again, without waiting, when it is executed, as upstream's is.
	var first pass
	var cs *cloudformation.DescribeChangeSetOutput
	var a *approval
	switch m := d.method.(type) {
	case *ExecuteChangeSetDeployment:
		// The change set is checked against the deployed template and the stack's, as upstream's is since aws-cdk-cli#2045.
		// The deployed template is read here, through the deploy role, and the first pass checks the change set's description against it again, so that the path costs one GetTemplate, as upstream adds one, where upstream reads it here through the lookup role.
		// So the template is from before approval, while the stack's state, which the execution reads, such as its status, termination protection and outputs, is from a lookup after it, as upstream reads it.
		existing, err := cfnstack.Lookup(ctx, st.target.cfn, s.StackName, false)
		if err != nil {
			return nil, err
		}
		if a, err = st.readApproval(ctx, existing); err != nil {
			return nil, err
		}
		st.approvedTemplate = a.deployed
		r, err := diagnose.NewDescriber(st.target.cfn, d.sv.io, s.StackName, cmp.Or(m.Name, deploy.DefaultChangeSetName), diagnose.Templates{Deployed: a.deployed, Generated: st.template}).WaitAndCheck(ctx, st.target.diagnoser)
		if err != nil {
			return nil, err
		}
		cs = r.ChangeSet
	case *ChangeSetDeployment:
		if first, err = st.prepare(ctx, rollback); err != nil {
			return nil, err
		}
		if first.cs != nil {
			cs = first.cs.Description()
		}
		a = first.approval
	default:
		// A direct or hotswap deployment is approved before its first pass is prepared, as upstream's is, since a hotswap's preparation deploys it, so its templates are read through a lookup of their own.
		var err error
		if a, err = st.lookupApproval(ctx); err != nil {
			return nil, err
		}
	}
	unchanged := first.final != nil || (first.cs != nil && first.cs.HasNoChanges())
	if !unchanged {
		if err := st.approve(ctx, d.sv.io, a, cs); err != nil {
			return nil, err
		}
	}

	current := slices.Index(d.stacks, s) + 1
	span, err := iohelper.BeginText(ctx, d.sv.io, iohelper.SpanDeployStack, fmt.Sprintf("%s: deploying... [%d/%d]", s.DisplayName, current, len(d.stacks)), iohost.StackDeployProgress{Total: len(d.stacks), Current: current, Stack: s})
	if err != nil {
		return nil, err
	}
	span.IncCounter("resources", resources)
	result, err := st.deploy(ctx, span.Helper(), first, rollback)
	var deployDuration time.Duration
	if err == nil {
		deployDuration, err = st.report(ctx, span, result)
	}
	// The log groups are found however the deployment ended, as upstream finds them in its finally; a failure to find them is reported, and never the stack's result.
	if d.opts.TraceLogs {
		if terr := d.extra.monitor.AddStack(ctx, d.access, s); terr != nil && err == nil {
			err = terr
		}
	}
	endCtx := ctx
	if err != nil {
		deployDuration = span.Elapsed()
		// The span ends when the stack fails too, under WithoutCancel, since it is cleanup, which fixes an upstream defect (K.3-D10, #82): upstream ends it only on success, so a host timing the stack waits for an end that never comes.
		endCtx = context.WithoutCancel(ctx)
	}
	if _, eerr := span.EndText(endCtx, fmt.Sprintf("\n✨  Total time: %ss\n", formatSeconds(d.synthDuration+deployDuration)), iohost.SpanEnd{}); err == nil {
		err = eerr
	}
	if err != nil {
		return nil, err
	}
	return &DeployedStack{
		StackName:      s.StackName,
		HierarchicalID: s.HierarchicalID(),
		Environment:    st.target.env,
		StackARN:       result.StackARN,
		Outputs:        outputsOf(result),
		DeleteFailures: result.DeleteFailures,
	}, nil
}

// deploy runs the deploy loop: at most two passes, the second after the stack is rolled back, or its deployment turned to roll back; first is the first pass, prepared before approval, or the zero pass when the first is prepared here.
func (st *stackDeployment) deploy(ctx context.Context, sio *iohelper.Helper, first pass, rollback deploy.Rollback) (*deploy.Deployed, error) {
	d := st.d
	p := first
	reexecute := false // the pass's change set is executed again, with rollback enabled (K.3-D5)
	reapprove := false // the pass's new change set is approved before it is executed, after the rollback or an express replacement
	for iteration := 1; ; iteration++ {
		if iteration > 2 {
			return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "DeployLoopUnstable", Msg: "This loop should have stabilized in 2 iterations, but didn't. If you are seeing this error, please report it at https://github.com/aws/aws-cdk/issues/new/choose"}
		}
		// A retry after a rollback starts again from Lookup, since the stack has changed, and creates a new change set.
		if !reexecute && (iteration > 1 || p == (pass{})) {
			var err error
			if p, err = st.prepare(ctx, rollback); err != nil {
				return nil, err
			}
		}
		if reapprove && p.cs != nil && p.final == nil && !p.noExecute && !p.cs.HasNoChanges() {
			a := p.approval
			if a == nil {
				var err error
				if a, err = st.lookupApproval(ctx); err != nil {
					return nil, err
				}
			}
			if err := st.approve(ctx, sio, a, p.cs.Description()); err != nil {
				return nil, err
			}
		}
		if p.final != nil {
			return p.final, nil
		}
		if p.noExecute {
			st.keep = true
			return p.cs.Unexecuted(), nil
		}
		r, err := st.execute(ctx, p)
		if err != nil {
			return nil, err
		}
		concurrency := cmp.Or(d.opts.Concurrency, 1)
		switch r := r.(type) {
		case *deploy.Deployed:
			return r, nil
		case *deploy.NeedsRollbackFirst:
			// The change set can't be executed on the stack as it is, so it goes before the rollback.
			if p.cs != nil {
				if err := p.cs.Cleanup(ctx); err != nil {
					return nil, err
				}
			}
			motivation := fmt.Sprintf(`Stack is in a paused fail state (%s) and command line arguments do not include "--no-rollback"`, r.Status)
			if r.Reason == deploy.NeedsRollbackForReplacement {
				motivation = fmt.Sprintf(`Stack is in a paused fail state (%s) and change includes a replacement which cannot be deployed with "--no-rollback"`, r.Status)
			}
			if err := confirmRollback(ctx, sio, motivation, concurrency, "RollbackAborted"); err != nil {
				return nil, err
			}
			if _, err := d.t.rollback(ctx, d.sv, d.a, RollbackOptions{
				Stacks:                    cloudassembly.Selector{Strategy: cloudassembly.StrategyPatternMustMatchSingle, Patterns: []string{st.s.HierarchicalID()}},
				RoleARN:                   d.opts.RoleARN,
				OrphanFailedResources:     d.opts.OrphanFailedResourcesDuringRollback,
				StackEventPollingInterval: d.opts.StackEventPollingInterval,
			}); err != nil {
				return nil, err
			}
			rollback = deploy.RollbackEnabled
			// The retry's change set, the deployment's or a hotswap's fallback's, goes from the rolled-back stack, so it can hold changes the approved diff didn't show, and it is approved again, where upstream asks once, before the rollback; a direct retry, and a hotswap the retry attempts again that succeeds, have no change set and aren't asked again, as upstream's aren't, and an existing change set is the one approved.
			_, existing := d.method.(*ExecuteChangeSetDeployment)
			reapprove = !existing
		case *deploy.ReplacementRequiresRollback:
			// Only a change set can need this, since a direct deployment can't see a replacement.
			_, existing := d.method.(*ExecuteChangeSetDeployment)
			if existing && p.cs.RollbackFixed() {
				// An express change set's rollback can't be changed, and this deployment can't create another, so no retry can deploy it, where upstream asks CDK_TOOLKIT_I5050, describes the change set again and fails with DeployLoopUnstable (K.3-D5, as amended).
				return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "ExpressReplacementRequiresRollback", Msg: fmt.Sprintf("Change set %s includes a replacement, which cannot be deployed while rollback is disabled, and it was created in express mode with rollback disabled, which can't be changed when it is executed. Create a change set with rollback enabled, as `cdk deploy --express --rollback` does, and deploy that", p.cs.ARN())}
			}
			if err := confirmRollback(ctx, sio, "Change includes a replacement which cannot be deployed while rollback is disabled", concurrency, "ReplacementRollbackAborted"); err != nil {
				return nil, err
			}
			rollback = deploy.RollbackEnabled
			if p.cs.RollbackFixed() {
				// An express change set's rollback is fixed when it is created, so a new change set is created with rollback enabled, as upstream's is, and approved again, since it isn't the one approved, as after the loop's rollback (K.3-D5, as amended; J.7-D5).
				if err := p.cs.Cleanup(ctx); err != nil {
					return nil, err
				}
				reapprove = true
				break
			}
			// The approved change set is executed again, with rollback enabled, which fixes an upstream defect (K.3-D5, #82): upstream removes it and executes a new one with rollback enabled, which nobody approved, though rollback is a parameter of a standard change set's execution, not of the change set, and nothing on the stack has changed.
			p.cs.EnableRollback()
			reexecute = true
		}
	}
}

// approve asks CDK_TOOLKIT_I5060 whether to deploy the stack, and fails with a [cdkerr.KindAborted] error with Code "DeployAborted" when it is declined, as upstream's deploy does.
// The question shows the diff of a's deployed templates against the new ones, with the change set cs, if any, and its nested stacks' change sets: the security diff when permissions change, and the stack diff otherwise, without strictness, an environment or moves, as upstream's does.
func (st *stackDeployment) approve(ctx context.Context, io *iohelper.Helper, a *approval, cs *cloudformation.DescribeChangeSetOutput) error {
	s := st.s
	root := &diffNode{name: cmp.Or(s.DisplayName, s.StackName), stackName: s.StackName, old: a.deployed, new: st.template, changeSet: cs, paths: logicalIDPaths(s, st.template), nested: newNestedNodes(st.template, a.nested)}
	if cs != nil {
		// The nested stacks' change sets, which the stack's change set created, give their diffs, where upstream diffs nested stacks by their templates alone.
		if err := attachNested(ctx, io, st.target.cfn, cs, root.nested); err != nil {
			return err
		}
	}
	f := &diffFormatter{root: root}
	security, err := f.formatSecurityDiff(false)
	if err != nil {
		return err
	}
	stack, err := f.formatStackDiff(diffFormatOptions{contextLines: 3})
	if err != nil {
		return err
	}
	motivation, text := "Stack includes updates", stack.text
	if security.permissionChange != cfndiff.PermissionChangeNone {
		motivation, text = "Stack includes security-sensitive updates", security.text
	}
	answer, err := io.Request(ctx, iohost.ToolkitI5060.Req(text+"\n\n"+motivation+". Do you wish to deploy these changes?", iohost.DeployConfirmationRequest{
		ConfirmationRequest:  iohost.ConfirmationRequest{Motivation: motivation, Concurrency: cmp.Or(st.d.opts.Concurrency, 1)},
		PermissionChangeType: security.permissionChange,
		TemplateDiffs:        stack.diffs,
		DestructiveChanges:   stack.destructiveChanges,
		ChangeSet:            cs,
	}))
	if err != nil {
		return err
	}
	if confirmed, _ := answer.(bool); !confirmed {
		return &cdkerr.Error{Kind: cdkerr.KindAborted, Code: "DeployAborted", Msg: "Deployment cancelled"}
	}
	// A cancellation while the host was asked executes nothing (G.10).
	return ctx.Err()
}

// confirmRollback asks CDK_TOOLKIT_I5050 whether to deploy with rollback enabled, and fails with a [cdkerr.KindAborted] error with code when it is declined.
func confirmRollback(ctx context.Context, io *iohelper.Helper, motivation string, concurrency int, code string) error {
	answer, err := io.Request(ctx, iohost.ToolkitI5050.Req(motivation+". Perform a deployment with rollback enabled", iohost.ConfirmationRequest{Motivation: motivation, Concurrency: concurrency}))
	if err != nil {
		return err
	}
	if confirmed, _ := answer.(bool); !confirmed {
		return &cdkerr.Error{Kind: cdkerr.KindAborted, Code: code, Msg: "Rollback cancelled"}
	}
	return nil
}

// prepare runs a pass's steps up to execution: for a change set, Lookup, the parameters, the skip check, the template body and Prepare; for a direct deployment, the same but Prepare; and for an existing change set, a plain lookup, which deletes no failed creation, and DescribeExisting.
func (st *stackDeployment) prepare(ctx context.Context, rollback deploy.Rollback) (pass, error) {
	d, s := st.d, st.s
	io := d.sv.io
	target := func(deployed *cfnstack.Stack) deploy.Target {
		return deploy.Target{
			CFN:                   st.target.cfn,
			IO:                    io,
			Deployed:              deployed,
			Artifact:              s,
			TerminationProtection: s.TerminationProtection,
			Diagnoser:             st.target.diagnoser,
			PollingInterval:       d.opts.StackEventPollingInterval,
			Express:               d.opts.Express,
			Rollback:              rollback,
		}
	}
	if m, ok := d.method.(*ExecuteChangeSetDeployment); ok {
		// Every pass looks the stack up, so that the execution reads its state as it is now; the first reuses the deployed template the approval read, and a pass after a rollback reads it again.
		deployed, err := cfnstack.Lookup(ctx, st.target.cfn, s.StackName, false)
		if err != nil {
			return pass{}, err
		}
		template := st.approvedTemplate
		st.approvedTemplate = nil
		if template == nil {
			if template, err = deploy.DeployedTemplate(ctx, deployed); err != nil {
				return pass{}, err
			}
		}
		cs, err := deploy.DescribeExisting(ctx, target(deployed), cmp.Or(m.Name, deploy.DefaultChangeSetName), diagnose.Templates{Deployed: template, Generated: st.template})
		if err != nil {
			return pass{}, err
		}
		st.cs = cs
		return pass{cs: cs}, nil
	}

	deployed, err := deploy.Lookup(ctx, st.target.cfn, io, s.StackName, d.opts.StackEventPollingInterval)
	if err != nil {
		return pass{}, err
	}
	params, err := deploy.StackParameters{Values: d.opts.Parameters.Values, ReplaceExisting: d.opts.Parameters.ReplaceExisting}.Resolve(deploy.NewTemplateParameters(st.template), s.StackName, nil, deployed.Parameters())
	if err != nil {
		return pass{}, err
	}
	opts := deploy.PrepareOptions{
		Target:      target(deployed),
		StackInputs: deploy.StackInputs{Parameters: params.API, Tags: deploy.StackTags(sdkTags(d.opts.Tags), s.Tags), NotificationARNs: st.arns, RollbackConfiguration: d.rollbackConf, RoleARN: st.target.role},
		Force:       d.opts.Force,
	}
	// The method is the deployment's on every pass, so that a pass after a rollback attempts the hotswap again, as upstream's does.
	method := d.method
	changeSet := func() {
		if m, ok := method.(*ChangeSetDeployment); ok {
			opts.ChangeSet = deploy.ChangeSetOptions{Name: m.Name, ImportExistingResources: m.ImportExistingResources, RevertDrift: m.RevertDrift}
			opts.NoExecute = m.NoExecute
		}
	}
	changeSet()
	hotswapMethod, isHotswap := method.(*HotswapDeployment)
	skip, err := deploy.CanSkip(ctx, opts, st.template, params, deploy.SkipOptions{Environment: st.target.env, Hotswap: isHotswap})
	if err != nil {
		return pass{}, err
	}
	if skip != nil {
		return pass{final: skip}, nil
	}
	var a *approval
	if _, ok := d.method.(*ChangeSetDeployment); ok {
		// Read after the skip check, which reads the root's template, so that the root costs no call of its own, and before the change set is prepared, which makes a new stack a REVIEW_IN_PROGRESS shell.
		if a, err = st.readApproval(ctx, deployed); err != nil {
			return pass{}, err
		}
	}
	added := &assets.Manifest{}
	lookup := func(ctx context.Context) (cfnstack.ToolkitInfo, error) {
		return st.target.bootstrap.Toolkit(ctx)
	}
	if opts.Template, err = cfnstack.BodyParameter(ctx, io, s, st.target.env, added, lookup, nil); err != nil {
		return pass{}, err
	}
	if err := st.publishAdded(ctx, added); err != nil {
		return pass{}, err
	}
	if isHotswap {
		r, fallback, err := st.hotswap(ctx, hotswapMethod, deployed, params.Values)
		if err != nil {
			return pass{}, err
		}
		if r != nil {
			return pass{final: r}, nil
		}
		// The fallback's calls carry the user agent cdk-hotswap/fallback, as upstream adds it to the stack's SDK before the full deployment (M.1-D12).
		method = fallback
		changeSet()
		opts.Target.CFN = cloudformation.New(st.target.cfn.Options(), func(o *cloudformation.Options) {
			o.APIOptions = append(slices.Clip(o.APIOptions), awsmiddleware.AddUserAgentKeyValue("cdk-hotswap", "fallback"))
		})
	}
	if _, ok := method.(*DirectDeployment); ok {
		return pass{direct: &deploy.DirectOptions{Target: opts.Target, StackInputs: opts.StackInputs}}, nil
	}
	cs, err := deploy.Prepare(ctx, opts)
	if err != nil {
		return pass{}, err
	}
	st.cs = cs
	return pass{cs: cs, noExecute: opts.NoExecute, approval: a}, nil
}

// hotswap attempts a hotswap deployment of the stack, deployed as it is, with the parameter values: upstream's deployStack, from its attempt to short-circuit the deployment.
// It returns the hotswap's result, or the method to fall back to; without a fallback, a stack that can't be hotswapped is left as it is, with a no-op result.
// The changes are applied with the base credentials for writing, not the deploy role's, which can't update the resources, as upstream's are.
func (st *stackDeployment) hotswap(ctx context.Context, m *HotswapDeployment, deployed *cfnstack.Stack, params map[string]string) (*deploy.Deployed, DeploymentMethod, error) {
	d, s := st.d, st.s
	io := d.sv.io
	env := st.target.env
	mode := iohost.HotswapOnly
	if m.Fallback != nil {
		mode = iohost.HotswapFallBack
	}
	r, err := hotswap.Try(ctx, hotswap.Options{
		IO:          io,
		Stack:       s,
		Template:    st.template,
		Environment: env,
		Deployed:    deployed,
		Parameters:  params,
		Mode:        mode,
		ECS:         hotswap.ECSProperties{MinimumHealthyPercent: m.ECS.MinimumHealthyPercent, MaximumHealthyPercent: m.ECS.MaximumHealthyPercent, StabilizationTimeout: m.ECS.StabilizationTimeout},
		Credentials: func(ctx context.Context) (aws.Config, string, error) {
			p := d.access.Provider()
			cfg, _, err := p.ForEnvironment(ctx, env, awsauth.ForWriting, nil)
			if err != nil {
				return aws.Config{}, "", err
			}
			a, err := p.CurrentAccount(ctx, cfg)
			return cfg, a.Partition, err
		},
	})
	evalErr, isEval := errors.AsType[*hotswap.EvaluationError](err)
	switch {
	case err != nil && !isEval:
		return nil, nil, err
	case r != nil:
		if err := io.Infof(ctx, "Your next non-hotswap deployment with %s should include '--revert-drift' to resolve the drift that was introduced while hotswapping.", env.Name); err != nil {
			return nil, nil, err
		}
		return r, nil, nil
	}
	// A cancelled deployment neither failed to resolve the template nor found changes it can't hotswap, so it falls back to nothing (G.10).
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if isEval {
		if err := io.Infof(ctx, "Could not perform a hotswap deployment, because the CloudFormation template could not be resolved: %s", evalErr.Msg); err != nil {
			return nil, nil, err
		}
	} else if err := io.Infof(ctx, "Could not perform a hotswap deployment, as the stack %s contains non-Asset changes", s.DisplayName); err != nil {
		return nil, nil, err
	}
	if m.Fallback != nil {
		return nil, m.Fallback, io.Infof(ctx, "Falling back to doing a full deployment")
	}
	stackARN, _ := deployed.StackID()
	return &deploy.Deployed{NoOp: true, StackARN: stackARN, Outputs: deployed.Outputs()}, nil, nil
}

// publishAdded builds and then publishes each asset the deployment added to m, the template too large to pass directly, before the change set is created, as [assetSteps.publishAdded] does, in the stack's environment.
func (st *stackDeployment) publishAdded(ctx context.Context, m *assets.Manifest) error {
	return st.d.steps.publishAdded(ctx, st.s, st.target.env, m)
}

// execute executes a pass's change set, or deploys it directly.
// A change set whose execution was sent, or a direct deployment that wasn't a no-op, deletes the CDK CLI's hotswap cache for the stack, in the stack's own assembly's directory, whatever came of it, since either can replace the stack's template (G.6-D5).
func (st *stackDeployment) execute(ctx context.Context, p pass) (deploy.Result, error) {
	var r deploy.Result
	var err error
	invalidate := false
	if p.direct != nil {
		r, err = deploy.Direct(ctx, *p.direct)
		d, ok := r.(*deploy.Deployed)
		invalidate = !ok || !d.NoOp
	} else {
		r, err = p.cs.Execute(ctx)
		switch r.(type) {
		case *deploy.NeedsRollbackFirst, *deploy.ReplacementRequiresRollback:
		default:
			invalidate = !p.cs.HasNoChanges()
		}
	}
	if invalidate {
		// The stack's own assembly's directory, a nested assembly's for a stack in a stage, is where the cache is read and written, as upstream's stackArtifact.assembly.directory is.
		if ierr := deploy.InvalidateHotswapCache(st.s.Assembly.Dir, st.s.StackName, st.target.env.Account, st.target.env.Region); ierr != nil {
			err = errors.Join(err, ierr)
		}
	}
	return r, err
}

// report sends the messages of a stack deployed, and adds its outputs to the outputs file; it returns how long the deployment took, which its span's end reports.
func (st *stackDeployment) report(ctx context.Context, span *iohelper.Span[iohost.SpanEnd, *iohost.SpanEnd], r *deploy.Deployed) (time.Duration, error) {
	d, s := st.d, st.s
	sio := span.Helper()
	msg := "✅  " + s.DisplayName
	if r.NoOp {
		msg += " (no changes)"
	}
	outputs := outputsOf(r)
	if err := sio.Notify(ctx, iohost.ToolkitI5900.Msg("\n"+msg, iohost.DeployStackResult{NoOp: r.NoOp, StackARN: r.StackARN, Outputs: outputs, ChangeSet: r.ChangeSet, DeleteFailures: r.DeleteFailures, StabilizingResources: r.StabilizingResources})); err != nil {
		return 0, err
	}
	deployDuration, err := span.Timing(ctx, iohost.ToolkitI5000, "")
	if err != nil {
		return 0, err
	}
	if d.opts.Express {
		if w := expressDeployWarning(r.StabilizingResources); w != "" {
			if err := sio.Notify(ctx, iohost.ToolkitW5902.Msg(w, nil)); err != nil {
				return 0, err
			}
		}
	}
	if d.outputs != nil {
		d.outputs.Add(s.StackName, outputs)
	}
	if text := deploy.OutputsText(s.ID, outputs); text != "" {
		if err := sio.Notify(ctx, iohost.ToolkitI5901.Msg(text, nil)); err != nil {
			return 0, err
		}
	}
	if err := sio.Notify(ctx, iohost.ToolkitI5901.Msg("Stack ARN:\n"+r.StackARN, nil)); err != nil {
		return 0, err
	}
	return deployDuration, nil
}

// outputsOf returns a deployment's outputs, empty rather than nil.
func outputsOf(r *deploy.Deployed) map[string]string {
	if r.Outputs == nil {
		return map[string]string{}
	}
	return r.Outputs
}

// formatSeconds writes d in seconds as upstream's formatTime does: rounded to two decimal places, without trailing zeros.
func formatSeconds(d time.Duration) string {
	return strconv.FormatFloat(math.Round(float64(d.Milliseconds())/1000*100)/100, 'f', -1, 64)
}

// expressDeployWarning is the warning for resources that express mode left stabilizing, or "" for none: upstream's formatExpressStabilizationWarning for a deployment, without colour.
func expressDeployWarning(resources []stackevents.StabilizingResource) string {
	if list := stabilizingList(resources); list != "" {
		return "⚠️  Stack deployed using Express Mode. Resources still stabilizing: " + list + "\n"
	}
	return ""
}

// sdkTags returns tags as the SDK's.
func sdkTags(tags []Tag) []types.Tag {
	var out []types.Tag
	for _, tag := range tags {
		out = append(out, types.Tag{Key: aws.String(tag.Key), Value: aws.String(tag.Value)})
	}
	return out
}
