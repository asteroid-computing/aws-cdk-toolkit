package toolkit

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/bootstrap"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/deploy"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/diagnose"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/stackevents"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/validation"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/workgraph"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// DeployOptions are the options for [Toolkit.Deploy]: upstream's DeployOptions, as far as the deployment without asset publishing reads them (K.3-D1, K.3-D3).
// The asset options arrive with asset publishing.
type DeployOptions struct {
	// Stacks selects the stacks to deploy; the zero Selector selects every stack, those in nested assemblies included, with no expansion.
	// cdk deploy adds the stacks the ones named depend on, ExpandUpstream, which the default doesn't.
	Stacks cloudassembly.Selector

	// Method is how each stack is deployed: [*ChangeSetDeployment], [*DirectDeployment] or [*ExecuteChangeSetDeployment]; nil means a change set, prepared and then executed, as cdk deploy does (EG-3).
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

	// Parameters are the stacks' parameter values; the zero value keeps every deployed value (G.5-D2).
	Parameters StackParameters

	// Tags are the stacks' tags, in place of each stack's own (EG-7).
	Tags []Tag

	// OutputsFile, when set, is where the outputs of the stacks deployed are written, as JSON, in the format of the CDK CLI's --outputs-file (G.11).
	// The file is written once, when Deploy returns, however it returns, once the stacks are selected, with the outputs of the stacks that deployed.
	OutputsFile string
}

// DeploymentMethod is how a stack is deployed: [*ChangeSetDeployment], [*DirectDeployment] or [*ExecuteChangeSetDeployment]: upstream's DeploymentMethod, without its hotswap method, which isn't ported yet.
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

func (*ChangeSetDeployment) deploymentMethod()        {}
func (*DirectDeployment) deploymentMethod()           {}
func (*ExecuteChangeSetDeployment) deploymentMethod() {}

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
// Publishing assets isn't built yet, so a stack with assets to publish, the template asset included that aws-cdk-lib's default synthesizer gives every stack, fails the action with a [cdkerr.KindToolkit] error before anything is deployed, as does a template too large to pass to CloudFormation directly, before its stack is deployed; the CDK CLI deploys them, or prepares their change sets for [ExecuteChangeSetDeployment], which publishes nothing (K.3-D2).
//
// Each stack is deployed as upstream's deploy action deploys it.
// A stack with no resources is skipped, with CDK_TOOLKIT_W5021, or, when it exists, deleted, with CDK_TOOLKIT_W5022, as [Toolkit.Destroy] deletes it, asking CDK_TOOLKIT_I7010, whose decline fails the stack with Code "DestroyAborted"; it is deleted with opts.RoleARN and StackEventPollingInterval, where upstream's polls at the defaults (K.3-D9).
// Otherwise the stack is looked up with its deploy role assumed, its bootstrap stack's version checked, and deployed with its execution role, or opts.RoleARN, both with their placeholders replaced, by the method opts.Method names.
// A change set is prepared first, unless the deployment would change nothing, which is skipped, unless forced; then CDK_TOOLKIT_I5060 asks to deploy it, unless it has no changes; its payload carries the change set, but no diff yet.
// A direct deployment asks before it starts, with no change set, as upstream's does.
// An existing change set, for [ExecuteChangeSetDeployment], is waited for and checked, then CDK_TOOLKIT_I5060 asks to deploy it even when it has no changes, and it is described again when it is executed, failing then unless it can be, as upstream's is.
// CDK_TOOLKIT_I5060 defaults to yes, so that a host that doesn't answer requests, console.Default() included, deploys without asking, as upstream's non-interactive host does; a decline fails the stack with a [cdkerr.KindAborted] error with Code "DeployAborted".
//
// The deployment is a span, CDK_TOOLKIT_I5100 to CDK_TOOLKIT_I5001.
// A stack paused in a failed state is rolled back first, as [Toolkit.Rollback] rolls it back, with opts.RoleARN and the polling interval, once CDK_TOOLKIT_I5050 confirms it, and deployed again with rollback enabled, without asking CDK_TOOLKIT_I5060 again (K.3-D6); a deployment with rollback disabled whose change set replaces a resource asks CDK_TOOLKIT_I5050 too, then executes the change set approved, with rollback enabled, where upstream prepares a new one and executes it (K.3-D5).
// Declining CDK_TOOLKIT_I5050 fails the stack with Code "RollbackAborted", or "ReplacementRollbackAborted".
// Every message of the rollback carries the deploy action, its work's included, the event monitor's among them, where upstream's work sends its own with the rollback action (K.3-D8).
// A deployed stack gets CDK_TOOLKIT_I5900, with "(no changes)" when nothing changed, CDK_TOOLKIT_I5000, CDK_TOOLKIT_W5902 for the resources express mode left stabilizing, and CDK_TOOLKIT_I5901 with its outputs and its ARN.
// A change set that was executed, or a direct deployment that wasn't a no-op, also deletes the CDK CLI's hotswap cache for the stack, in the assembly's directory (G.6-D5).
//
// A stack's error is "<stack name> failed: " and its cause, which errors.Is and errors.As find, as they do a cancellation's (K.3-D11); the errors of stacks that failed together are joined.
// A change set the deployment prepared and didn't execute is deleted on every way out, and with it a stack that was only its shell.
//
// It departs from upstream in ten places:
//
//   - a negative Concurrency is refused before synthesis, where upstream's work graph never settles (G.8-D5);
//   - when a stack fails, the stacks deployed until then are returned beside the errors of every stack that failed, joined, where upstream rejects with the last error only (EI-1, EI-4);
//   - each result's environment is resolved (G.8-D6);
//   - the CDK_TOOLKIT_I5060 request carries the change set, which upstream's lacks (K.3-D12);
//   - a stack's error wraps its cause, so that errors.As finds a deployment's or a bootstrap stack's error directly, where upstream's is a new error naming the cause's code (K.3-D11);
//   - the outputs file is written once, when Deploy returns, however it returns, where upstream writes it after each stack that gets far enough; a file that can't be written is joined with the deployment's error, or returned beside the result of a deployment that succeeded, where upstream's write error replaces the deployment's; and two selected stacks with one name fail the action before anything is deployed, where upstream writes the outputs of whichever finished last (G.11-D3, G.11-D4, G.11-D6);
//   - every message of a rollback the deployment performs first carries the deploy action, where upstream's work sends its own with the rollback action (K.3-D8);
//   - a stack's span ends when the stack fails, with its usual "Total time" text, where upstream leaves it open (K.3-D10);
//   - a change set that replaces a resource, in a deployment with rollback disabled, is executed again with rollback enabled once CDK_TOOLKIT_I5050 confirms it, so that the change set executed is the one approved, where upstream removes it and executes a new one nobody approved (K.3-D5);
//   - a stack with no resources is deleted polling at StackEventPollingInterval, where upstream polls at the defaults whatever the option says (K.3-D9).
//
// Cancelling ctx stops new deployments; a CloudFormation operation already started goes on, as the toolkit's Cancellation section says.
func (t *Toolkit) Deploy(ctx context.Context, src Source, opts DeployOptions) (*DeployResult, error) {
	if opts.Concurrency < 0 {
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("the deploy concurrency must not be negative, got %d", opts.Concurrency)}
	}
	start := time.Now()
	sv := t.services(iohost.ActionDeploy)
	a, err := synthAndMeasure(ctx, sv, src, opts.Stacks)
	if err != nil {
		return nil, err
	}
	defer a.Close()
	return t.deploy(ctx, sv, a.Assembly, time.Since(start), opts)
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
	outputs       *deploy.OutputsFile // nil without an outputs file
	synthDuration time.Duration
}

// deploy deploys the selected stacks of a: upstream's _deploy.
func (t *Toolkit) deploy(ctx context.Context, sv services, a *cloudassembly.Assembly, synthDuration time.Duration, opts DeployOptions) (res *DeployResult, err error) {
	io := sv.io
	selection, err := selectStacks(a, opts.Stacks)
	if err != nil {
		return nil, err
	}
	if err := validation.Check(ctx, io, a, selection.Stacks, t.failAt); err != nil {
		return nil, err
	}
	d := &deployment{t: t, sv: sv, a: a, opts: opts, method: opts.Method, stacks: selection.Stacks, synthDuration: synthDuration}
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

	g, err := workgraph.Build(selection.Stacks, workgraph.BuildOptions{})
	if err != nil {
		return nil, err
	}
	if _, ok := d.method.(*ExecuteChangeSetDeployment); !ok {
		if err := refuseAssets(g); err != nil {
			return nil, err
		}
	}
	p, err := sv.aws(ctx)
	if err != nil {
		return nil, err
	}
	d.registry = bootstrap.NewRegistry(t.toolkitStackName, io)
	d.access = awsauth.NewAccess(p, io, d.registry)
	// The asset nodes, which only an execute-change-set deployment has, and the markers have no action: the assets are published already.
	results, runErr := workgraph.Run(ctx, io, g, workgraph.Limits{Stack: cmp.Or(opts.Concurrency, 1), AssetBuild: 1, AssetPublish: 8}, workgraph.Actions[*DeployedStack]{
		Stack: func(ctx context.Context, n *workgraph.StackNode) (*DeployedStack, error) {
			r, err := d.deployStack(ctx, n.Stack)
			if err != nil {
				// The error names the stack and wraps its cause, so that errors.As finds a deployment's or a bootstrap stack's error, where upstream's is a new error naming the cause's code (K.3-D11).
				return nil, fmt.Errorf("%s failed: %w", n.Stack.StackName, err)
			}
			return r, nil
		},
	})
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

// refuseAssets fails when the graph has assets to publish, because publishing isn't built yet, naming the stacks and their assets (K.3-D2).
func refuseAssets(g *workgraph.Graph) error {
	var order []string
	assets := map[string][]string{}
	for n := range g.Nodes() {
		p, ok := n.(*workgraph.AssetPublishNode)
		if !ok {
			continue
		}
		name := p.ParentStack.DisplayName
		if _, ok := assets[name]; !ok {
			order = append(order, name)
		}
		if label := p.Entry.Label(false); !slices.Contains(assets[name], label) {
			assets[name] = append(assets[name], label)
		}
	}
	if len(order) == 0 {
		return nil
	}
	var stacks []string
	for _, name := range order {
		stacks = append(stacks, name+" ("+strings.Join(assets[name], ", ")+")")
	}
	return &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: "These stacks have assets to publish, which this toolkit can't publish yet: " + strings.Join(stacks, "; ") + ". Deploy them with the CDK CLI, or prepare their change sets with its --method=prepare-change-set, which publishes the assets, and deploy those with ExecuteChangeSetDeployment"}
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
	cfn := cloudformation.NewFromConfig(t.Config, awsauth.CloudFormationOptions)
	toolkitVersion := func(ctx context.Context) (int, error) {
		info, err := env.Toolkit(ctx)
		if err != nil {
			return 0, err
		}
		return info.Version()
	}
	diagnoser := diagnose.New(diagnose.Options{CFN: cfn, IO: io, Tracer: diagnose.NewStackTracer(s), TopLevelStackHierarchicalID: s.HierarchicalID(), ToolkitVersion: toolkitVersion})
	return stackTarget{env: t.Environment, cfn: cfn, role: role, diagnoser: diagnoser}, nil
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
}

// pass is what one pass of the deploy loop deploys: a result already final, such as a skip's; a change set to execute; or a direct deployment.
type pass struct {
	final  *deploy.Deployed
	cs     *deploy.ChangeSet
	direct *deploy.DirectOptions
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
	switch m := d.method.(type) {
	case *ExecuteChangeSetDeployment:
		r, err := diagnose.NewDescriber(st.target.cfn, d.sv.io, s.StackName, cmp.Or(m.Name, deploy.DefaultChangeSetName)).WaitAndCheck(ctx, st.target.diagnoser)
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
	}
	unchanged := first.final != nil || (first.cs != nil && first.cs.HasNoChanges())
	if !unchanged {
		concurrency := cmp.Or(d.opts.Concurrency, 1)
		const motivation = "Stack includes updates"
		answer, err := d.sv.io.Request(ctx, iohost.ToolkitI5060.Req(motivation+". Do you wish to deploy these changes?", iohost.DeployConfirmationRequest{ConfirmationRequest: iohost.ConfirmationRequest{Motivation: motivation, Concurrency: concurrency}, ChangeSet: cs}))
		if err != nil {
			return nil, err
		}
		if confirmed, _ := answer.(bool); !confirmed {
			return nil, &cdkerr.Error{Kind: cdkerr.KindAborted, Code: "DeployAborted", Msg: "Deployment cancelled"}
		}
		// A cancellation while the host was asked executes nothing (G.10).
		if err := ctx.Err(); err != nil {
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
	for iteration := 1; ; iteration++ {
		if iteration > 2 {
			return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "DeployLoopUnstable", Msg: "This loop should have stabilized in 2 iterations, but didn't. If you are seeing this error, please report it at https://github.com/aws/aws-cdk/issues/new/choose"}
		}
		// A retry after a rollback starts again from Lookup, since the stack has changed, and creates a new change set, which isn't approved again (K.3-D6).
		if !reexecute && (iteration > 1 || p == (pass{})) {
			var err error
			if p, err = st.prepare(ctx, rollback); err != nil {
				return nil, err
			}
		}
		if p.final != nil {
			return p.final, nil
		}
		if m, ok := d.method.(*ChangeSetDeployment); ok && m.NoExecute {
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
		case *deploy.ReplacementRequiresRollback:
			if err := confirmRollback(ctx, sio, `Change includes a replacement which cannot be deployed with "--no-rollback"`, concurrency, "ReplacementRollbackAborted"); err != nil {
				return nil, err
			}
			// The approved change set is executed again, with rollback enabled, which fixes an upstream defect (K.3-D5, #82): upstream removes it and executes a new one with rollback enabled, which nobody approved, though rollback is a parameter of the execution, not of the change set, and nothing on the stack has changed.
			// Only a change set can need this, since a direct deployment can't see a replacement.
			p.cs.EnableRollback()
			rollback = deploy.RollbackEnabled
			reexecute = true
		}
	}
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
		deployed, err := cfnstack.Lookup(ctx, st.target.cfn, s.StackName, false)
		if err != nil {
			return pass{}, err
		}
		cs, err := deploy.DescribeExisting(ctx, target(deployed), cmp.Or(m.Name, deploy.DefaultChangeSetName))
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
		StackInputs: deploy.StackInputs{Parameters: params.API, Tags: deploy.StackTags(sdkTags(d.opts.Tags), s.Tags), NotificationARNs: st.arns, RoleARN: st.target.role},
		Force:       d.opts.Force,
	}
	if m, ok := d.method.(*ChangeSetDeployment); ok {
		opts.ChangeSet = deploy.ChangeSetOptions{Name: m.Name, ImportExistingResources: m.ImportExistingResources, RevertDrift: m.RevertDrift}
		opts.NoExecute = m.NoExecute
	}
	skip, err := deploy.CanSkip(ctx, opts, st.template, params)
	if err != nil {
		return pass{}, err
	}
	if skip != nil {
		return pass{final: skip}, nil
	}
	if opts.Template, err = cfnstack.BodyParameter(ctx, io, s, st.target.env, nil, refuseLargeTemplate(s), nil); err != nil {
		return pass{}, err
	}
	if _, ok := d.method.(*DirectDeployment); ok {
		return pass{direct: &deploy.DirectOptions{Target: opts.Target, StackInputs: opts.StackInputs}}, nil
	}
	cs, err := deploy.Prepare(ctx, opts)
	if err != nil {
		return pass{}, err
	}
	st.cs = cs
	return pass{cs: cs}, nil
}

// refuseLargeTemplate is BodyParameter's bootstrap stack lookup, which it calls only for a template too large to pass directly, which must be published, as this toolkit can't yet (K.3-D2).
func refuseLargeTemplate(s *cloudassembly.Stack) func(context.Context) (cfnstack.ToolkitInfo, error) {
	return func(context.Context) (cfnstack.ToolkitInfo, error) {
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("The template of stack %s is too large to pass to CloudFormation directly, so it must be published as an asset, which this toolkit can't do yet; deploy it with the CDK CLI", s.DisplayName)}
	}
}

// execute executes a pass's change set, or deploys it directly.
// A change set whose execution was sent, or a direct deployment that wasn't a no-op, deletes the CDK CLI's hotswap cache for the stack, whatever came of it, since either can replace the stack's template (G.6-D5).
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
		if ierr := deploy.InvalidateHotswapCache(st.d.a.Dir, st.s.StackName, st.target.env.Account, st.target.env.Region); ierr != nil {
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
