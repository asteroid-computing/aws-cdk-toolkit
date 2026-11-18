// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"golang.org/x/sync/errgroup"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/bootstrap"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/stackevents"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// Tag is a tag to apply to a stack (EG-7).
type Tag struct {
	Key   string
	Value string
}

// BootstrapEnvironments are the environments [Toolkit.Bootstrap] bootstraps: upstream's BootstrapEnvironments.
// Make them with [BootstrapEnvironmentsFromList] or [BootstrapEnvironmentsFromSource].
type BootstrapEnvironments struct {
	list   []cloudassembly.Environment
	source Source
}

// BootstrapEnvironmentsFromList returns the environments named, each in the form aws://<account>/<region>, or <account>/<region>.
// The account or region may be unknown-account or unknown-region, which bootstrapping resolves to the default account or region.
//
// It fails with a [cdkerr.KindToolkit] error with Code "InvalidEnvironmentFormat" for a name in another form.
func BootstrapEnvironmentsFromList(envs ...string) (BootstrapEnvironments, error) {
	var list []cloudassembly.Environment
	for _, spec := range envs {
		parts := strings.Split(strings.TrimPrefix(spec, "aws://"), "/")
		if len(parts) != 2 {
			return BootstrapEnvironments{}, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "InvalidEnvironmentFormat", Msg: "Expected environment name in format 'aws://<account>/<region>', got: " + spec}
		}
		list = append(list, cloudassembly.Environment{Name: spec, Account: parts[0], Region: parts[1]})
	}
	return BootstrapEnvironments{list: list}, nil
}

// BootstrapEnvironmentsFromSource returns the environments of every stack in the cloud assembly src produces, which it produces when [Toolkit.Bootstrap] is called.
// An environment that several stacks share is bootstrapped once, where upstream bootstraps it once for each stack, concurrently.
func BootstrapEnvironmentsFromSource(src Source) BootstrapEnvironments {
	return BootstrapEnvironments{source: src}
}

// environments returns the environments, producing the assembly of a source to find them.
func (e BootstrapEnvironments) environments(ctx context.Context, t *Toolkit) ([]cloudassembly.Environment, error) {
	if e.source == nil {
		return e.list, nil
	}
	a, err := e.source.produce(ctx, t.services(iohost.ActionBootstrap))
	if err != nil {
		return nil, err
	}
	defer a.Close()
	selection, err := selectStacks(a.Assembly, cloudassembly.Selector{})
	if err != nil {
		return nil, err
	}
	var list []cloudassembly.Environment
	seen := map[string]bool{}
	for _, s := range selection.Stacks {
		if !seen[s.Environment.Name] {
			seen[s.Environment.Name] = true
			list = append(list, s.Environment)
		}
	}
	return list, nil
}

// BootstrapOptions are the options for [Toolkit.Bootstrap].
// The zero value is upstream's default.
type BootstrapOptions struct {
	// Parameters are the bootstrap template's parameters; the zero value keeps every deployed value.
	Parameters BootstrapStackParameters

	// TemplateFile is a bootstrap template of one's own, in YAML or JSON; empty means the template the CDK CLI at the pinned commit deploys.
	// A template without a bootstrap version is a legacy template, which the toolkit can't deploy (EE-3).
	TemplateFile string

	// NoExecute creates the change set and leaves it for someone to execute: upstream's execute false.
	NoExecute bool

	// Tags are the bootstrap stack's tags.
	Tags []Tag

	// TerminationProtection, when set, turns the bootstrap stack's termination protection on or off; nil keeps the deployed stack's, or off for a new stack.
	TerminationProtection *bool

	// ForceDeployment deploys over a bootstrap stack of another variant, or of a higher version, which bootstrapping otherwise leaves alone.
	ForceDeployment bool

	// Express deploys in CloudFormation's express mode.
	Express bool
}

// BootstrapParameters are the bootstrap template's parameters that bootstrapping sets: upstream's BootstrapParameters.
// A nil list leaves the deployed stack's value as it is, where an empty one sets none.
type BootstrapParameters struct {
	// BucketName is the name of the staging bucket; empty means one the template generates.
	BucketName string

	// KMSKeyID is the KMS key that encrypts the staging bucket.
	KMSKeyID string

	// CreateCustomerMasterKey, when set, creates a customer managed key for the staging bucket, or uses the AWS managed key; nil keeps the deployed stack's choice, or the AWS managed key for a new stack.
	// It can't be set with KMSKeyID.
	CreateCustomerMasterKey *bool

	// TrustedAccounts may deploy to the environment, and TrustedAccountsForLookup may look values up in it.
	TrustedAccounts          []string
	TrustedAccountsForLookup []string

	// UntrustedAccounts are removed from the trusted accounts.
	UntrustedAccounts []string

	// CloudFormationExecutionPolicies are the ARNs of the managed policies CloudFormation deploys with; they are required with TrustedAccounts.
	CloudFormationExecutionPolicies []string

	// Qualifier tells apart several bootstrap stacks in one environment; empty means the deployed stack's, or the template's default.
	Qualifier string

	// NoPublicAccessBlockConfiguration turns off the staging bucket's public access block, which is on unless this is set: upstream's publicAccessBlockConfiguration false.
	NoPublicAccessBlockConfiguration bool

	// ExamplePermissionsBoundary applies the example permissions boundary, cdk-<qualifier>-permissions-boundary, to the bootstrap roles, creating it if it doesn't exist.
	// The boundary created is upstream's, which denies creating roles and users without the boundary, as the bootstrap template's copy of it does (E.2-D3).
	ExamplePermissionsBoundary bool

	// CustomPermissionsBoundary is the name of a permissions boundary of one's own to apply to the bootstrap roles.
	CustomPermissionsBoundary string

	// ApplyPermissionsBoundaryToAllRoles, when set, applies the permissions boundary to every bootstrap role, not only the CloudFormation execution role, or to that one alone; nil keeps the deployed stack's choice, except that [ExactParameters] resets it to the template's default, off, as upstream's exactly does; a new stack takes that default too.
	// Setting it, either way, needs a template that declares the ApplyPermissionsBoundaryToAllRoles parameter, as bootstrap templates from version 33 do; with one that doesn't, bootstrapping fails with a [cdkerr.KindToolkit] error with Code "PermissionsBoundaryAllRolesNotSupported", before any boundary is created.
	// Turned on with no boundary given, and none deployed or the deployed one dropped by [ExactParameters], it has no effect, and bootstrapping warns so.
	ApplyPermissionsBoundaryToAllRoles *bool
}

// BootstrapStackParameters say which parameters bootstrapping sets, and what happens to the others: upstream's BootstrapStackParameters.
// The zero value sets none, and keeps every deployed value, as [OnlyExistingParameters].
type BootstrapStackParameters struct {
	parameters      BootstrapParameters
	replaceExisting bool
}

// OnlyExistingParameters keeps every deployed value: upstream's onlyExisting.
func OnlyExistingParameters() BootstrapStackParameters {
	return BootstrapStackParameters{}
}

// ExactParameters sets p, and gives every other parameter the template's default: upstream's exactly.
func ExactParameters(p BootstrapParameters) BootstrapStackParameters {
	return BootstrapStackParameters{parameters: p, replaceExisting: true}
}

// ParametersWithExisting sets p, and keeps the deployed values of the others: upstream's withExisting.
func ParametersWithExisting(p BootstrapParameters) BootstrapStackParameters {
	return BootstrapStackParameters{parameters: p}
}

// BootstrapStatus is what bootstrapping did to an environment.
type BootstrapStatus string

const (
	// BootstrapSuccess means the bootstrap stack was deployed.
	BootstrapSuccess BootstrapStatus = "success"

	// BootstrapNoOp means nothing changed: the stack was up to date, or of another variant or a higher version.
	BootstrapNoOp BootstrapStatus = "no-op"
)

// BootstrapResult is what [Toolkit.Bootstrap] did: upstream's BootstrapResult.
type BootstrapResult struct {
	// Environments are the environments bootstrapped, in the order given.
	Environments []EnvironmentBootstrapResult

	// Duration is how long bootstrapping took.
	Duration time.Duration
}

// EnvironmentBootstrapResult is what bootstrapping did to one environment: upstream's EnvironmentBootstrapResult.
type EnvironmentBootstrapResult struct {
	// Environment is the environment, as given.
	Environment cloudassembly.Environment

	Status   BootstrapStatus
	Duration time.Duration
}

// bootstrapConcurrency is how many environments are bootstrapped at once, as upstream's.
const bootstrapConcurrency = 20

// Bootstrap deploys the bootstrap stack to each environment, up to 20 at once: upstream's bootstrap action.
//
// For each environment, the parameters are merged with the deployed stack's and validated, and the template is deployed through a change set, as the CDK CLI's cdk bootstrap does, so that either can bootstrap again what the other bootstrapped (E.2-D2).
// Each environment is a span, CDK_TOOLKIT_I9100 to CDK_TOOLKIT_I9000, and ends with CDK_TOOLKIT_I9900 on success or CDK_TOOLKIT_E9900 on failure, and CDK_TOOLKIT_W9902 when express mode left resources stabilizing.
// The span ends on failure too, after CDK_TOOLKIT_E9900, where upstream's is left open (K.3-D10).
// The first environment to fail fails the action, once the others have finished.
//
// Validation fails with a [cdkerr.KindToolkit] error whose Code is upstream's, such as "MissingExecutionPoliciesForTrust" or "AccountBothTrustedAndUntrusted".
// A legacy template, one without a bootstrap version, fails with Code "LegacyBootstrapNotSupported", because bootstrapping with it needs the CDK CLI (EE-3).
func (t *Toolkit) Bootstrap(ctx context.Context, envs BootstrapEnvironments, opts BootstrapOptions) (*BootstrapResult, error) {
	start := time.Now()
	io := iohelper.New(t.host, iohost.ActionBootstrap)
	list, err := envs.environments(ctx, t)
	if err != nil {
		return nil, err
	}
	template, err := bootstrapTemplate(opts.TemplateFile)
	if err != nil {
		return nil, err
	}
	if opts.TemplateFile != "" && bootstrap.TemplateVersion(template) == 0 {
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "LegacyBootstrapNotSupported", Msg: fmt.Sprintf("The bootstrap template %s has no bootstrap version, so it is a legacy template, which this toolkit can't deploy; bootstrap with it using the CDK CLI", opts.TemplateFile)}
	}
	p, err := t.awsProvider(ctx, io)
	if err != nil {
		return nil, err
	}

	results := make([]EnvironmentBootstrapResult, len(list))
	var g errgroup.Group
	g.SetLimit(bootstrapConcurrency)
	for i, env := range list {
		g.Go(func() error {
			// An environment still queued when ctx is done isn't started (G.10).
			if err := ctx.Err(); err != nil {
				return err
			}
			r, err := t.bootstrapEnvironment(ctx, io, p, template, env, i, len(list), opts)
			results[i] = r
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return &BootstrapResult{Environments: results, Duration: time.Since(start)}, nil
}

// bootstrapEnvironment bootstraps one environment, the current'th of total, in its own span.
func (t *Toolkit) bootstrapEnvironment(ctx context.Context, io *iohelper.Helper, p *awsauth.Provider, template *cfntemplate.Object, env cloudassembly.Environment, current, total int, opts BootstrapOptions) (EnvironmentBootstrapResult, error) {
	span, err := iohelper.BeginText(ctx, io, iohelper.SpanBootstrapSingle, env.Name+": bootstrapping...", iohost.BootstrapEnvironmentProgress{Total: total, Current: current + 1, Environment: env})
	if err != nil {
		return EnvironmentBootstrapResult{}, err
	}
	sio := span.Helper()
	res, err := t.deployBootstrap(ctx, sio, p, template, env, opts)
	if err != nil {
		nerr := sio.Notify(ctx, iohost.ToolkitE9900.Msg(fmt.Sprintf("\n ❌  %s failed: %s", env.Name, err), iohost.ErrorPayload{Err: err}))
		// The span ends when the environment fails too, under WithoutCancel, since it is cleanup, which fixes an upstream defect (K.3-D10, #82): upstream ends it only on success, so a host timing the environment waits for an end that never comes.
		// Its own error is dropped, as the environment's is returned.
		_, _ = span.End(context.WithoutCancel(ctx), iohost.SpanEnd{})
		if nerr != nil {
			return EnvironmentBootstrapResult{}, nerr
		}
		return EnvironmentBootstrapResult{}, err
	}

	msg := "✅  " + env.Name
	if res.NoOp {
		msg += " (no changes)"
	}
	if err := sio.Notify(ctx, iohost.ToolkitI9900.Msg("\n"+msg, iohost.EnvironmentPayload{Environment: env})); err != nil {
		return EnvironmentBootstrapResult{}, err
	}
	if opts.Express {
		if w := expressBootstrapWarning(res.StabilizingResources); w != "" {
			if err := sio.Notify(ctx, iohost.ToolkitW9902.Msg(w, nil)); err != nil {
				return EnvironmentBootstrapResult{}, err
			}
		}
	}
	d, err := span.End(ctx, iohost.SpanEnd{})
	if err != nil {
		return EnvironmentBootstrapResult{}, err
	}
	status := BootstrapSuccess
	if res.NoOp {
		status = BootstrapNoOp
	}
	return EnvironmentBootstrapResult{Environment: env, Status: status, Duration: d}, nil
}

// deployBootstrap deploys the bootstrap stack to env with the credentials for writing to it: upstream's Bootstrapper.bootstrapEnvironment.
func (t *Toolkit) deployBootstrap(ctx context.Context, io *iohelper.Helper, p *awsauth.Provider, template *cfntemplate.Object, env cloudassembly.Environment, opts BootstrapOptions) (bootstrap.Result, error) {
	resolved, err := p.ResolveEnvironment(ctx, env)
	if err != nil {
		return bootstrap.Result{}, err
	}
	cfg, _, err := p.ForEnvironment(ctx, resolved, awsauth.ForWriting, nil)
	if err != nil {
		return bootstrap.Result{}, err
	}
	partition, ok, err := p.BaseCredentialsPartition(ctx, resolved, awsauth.ForWriting)
	if err != nil {
		return bootstrap.Result{}, err
	}
	if !ok {
		partition = "aws"
	}
	var tags []types.Tag
	for _, tag := range opts.Tags {
		tags = append(tags, types.Tag{Key: aws.String(tag.Key), Value: aws.String(tag.Value)})
	}
	bp := opts.Parameters.parameters
	return bootstrap.Deploy(ctx, bootstrap.DeployOptions{
		CFN:              cloudformation.NewFromConfig(cfg, awsauth.CloudFormationOptions),
		IAM:              iam.NewFromConfig(cfg),
		IO:               io,
		Environment:      resolved,
		Partition:        partition,
		ToolkitStackName: t.toolkitStackName,
		Template:         template,
		Parameters: bootstrap.Parameters{
			BucketName:                         bp.BucketName,
			KMSKeyID:                           bp.KMSKeyID,
			CreateCustomerMasterKey:            bp.CreateCustomerMasterKey,
			TrustedAccounts:                    bp.TrustedAccounts,
			TrustedAccountsForLookup:           bp.TrustedAccountsForLookup,
			UntrustedAccounts:                  bp.UntrustedAccounts,
			CloudFormationExecutionPolicies:    bp.CloudFormationExecutionPolicies,
			Qualifier:                          bp.Qualifier,
			NoPublicAccessBlockConfiguration:   bp.NoPublicAccessBlockConfiguration,
			ExamplePermissionsBoundary:         bp.ExamplePermissionsBoundary,
			CustomPermissionsBoundary:          bp.CustomPermissionsBoundary,
			ApplyPermissionsBoundaryToAllRoles: bp.ApplyPermissionsBoundaryToAllRoles,
		},
		ReplaceExisting:       opts.Parameters.replaceExisting,
		NoExecute:             opts.NoExecute,
		Tags:                  tags,
		TerminationProtection: opts.TerminationProtection,
		Force:                 opts.ForceDeployment,
		Express:               opts.Express,
	})
}

// expressBootstrapWarning is the warning for resources that express mode left stabilizing, or "" for none: upstream's formatExpressStabilizationWarning for bootstrap, without colour.
func expressBootstrapWarning(resources []stackevents.StabilizingResource) string {
	if list := stabilizingList(resources); list != "" {
		return "⚠️  Created bootstrap stack using Express Mode. Resources still stabilizing: " + list + "\n"
	}
	return ""
}

// stabilizingList names the resources for formatExpressStabilizationWarning: the first five, and how many more, or "" for none.
func stabilizingList(resources []stackevents.StabilizingResource) string {
	const maxNamed = 5
	var names []string
	for _, r := range resources {
		names = append(names, r.LogicalResourceID)
	}
	list := strings.Join(names[:min(maxNamed, len(names))], ", ")
	if remaining := len(names) - maxNamed; remaining > 0 {
		list = fmt.Sprintf("%s, ...and %d more...", list, remaining)
	}
	return list
}

// bootstrapTemplate returns the template in the named file, or the default template when name is empty.
func bootstrapTemplate(name string) (*cfntemplate.Object, error) {
	if name == "" {
		return bootstrap.DefaultTemplate()
	}
	return bootstrap.LoadTemplate(name)
}

// BootstrapTemplate is a bootstrap template, to show: upstream's BootstrapTemplate.
type BootstrapTemplate struct {
	template *cfntemplate.Object
}

// LoadBootstrapTemplate reads the bootstrap template in the named file, in YAML or JSON, or, when name is empty, the template the CDK CLI at the pinned commit deploys: upstream's BootstrapTemplate.fromSource.
func LoadBootstrapTemplate(name string) (*BootstrapTemplate, error) {
	t, err := bootstrapTemplate(name)
	if err != nil {
		return nil, err
	}
	return &BootstrapTemplate{template: t}, nil
}

// YAML returns the template as YAML, as the CDK CLI writes it.
func (b *BootstrapTemplate) YAML() (string, error) {
	out, err := cfntemplate.FormatYAML(b.template)
	return string(out), err
}

// JSON returns the template as JSON, indented by two spaces, as the CDK CLI writes it.
func (b *BootstrapTemplate) JSON() (string, error) {
	out, err := cfntemplate.FormatJSON(b.template, "  ")
	return string(out), err
}
