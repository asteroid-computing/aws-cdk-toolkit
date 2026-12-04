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
	"regexp"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/assets"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/bootstrap"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/deploy"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/diagnose"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/validation"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// ValidateOptions are the options for [Toolkit.Validate]: upstream's ValidateOptions.
//
// The zero value validates online, as upstream's default does: it reaches AWS, and creates and deletes a change set in every selected stack's account (M.10-D1).
type ValidateOptions struct {
	// Stacks selects the stacks to validate; the zero Selector selects every stack, those in nested assemblies included.
	Stacks cloudassembly.Selector

	// Offline leaves out CloudFormation's early validation, so that only the app's own report and the stacks' annotations are read, and AWS isn't reached: upstream's online false, inverted so that the zero value is upstream's default, as ADR 0001 inverts default-true flags (M.10-D1).
	Offline bool
}

// onlinePluginName is the plugin name of the report online validation adds.
const onlinePluginName = "CloudFormation"

// Validate produces the cloud assembly from src and returns the selected stacks' validation report, with CloudFormation's early validation unless opts.Offline is set: upstream's validate.
//
// The report is the app's own validation report, filtered to the selected stacks, and the stacks' annotations unless the app's report holds them, as [Toolkit.Synth] reads them, but Validate doesn't fail on what it finds: the result's Conclusion says whether any report failed.
// Upstream's deprecated title, which it never sets, is left empty.
//
// Online validation creates a change set for each selected stack, one at a time, in the order they were selected, waits for CloudFormation to compute it, never executes it, and deletes it again, with the stack it created; it reaches the stack through its deploy role, and publishes the stack's template first when its asset manifest publishes it, as upstream's does (M.10-D5).
// The problems CloudFormation's early validation finds become the violations of one more report, named CloudFormation, which concludes in failure; it is added only when there are violations.
// Any error in a stack's online validation, such as missing credentials or a refused request, is sent as CDK_TOOLKIT_W9602 and validation goes on with the next stack, as upstream's is, so that it doesn't change the conclusion; but an error from the host fails the action, as in every other action, where upstream's is sent as CDK_TOOLKIT_W9602 too (M.10-D7).
// The change set gets the parameters a deployment with the zero [StackParameters] would send, every deployed value kept and the template's defaults for the rest, where upstream's gets the defaults alone; so a new stack with a parameter without a default gets CDK_TOOLKIT_W9602, as a deployment of it would fail, but an existing one that has a value is validated (M.10-D4).
// A violation's template path is the stack's template file, where upstream's is "<stack name>.template.json", which names no file for a stack in a stage (M.10-D8).
// A template too large to pass directly, of a stack without a template asset, is uploaded to the staging bucket before its change set is created, as a deployment's is, where upstream adds it to an asset manifest it discards, so that the change set names an object never uploaded.
//
// When no report has a violation, CDK_TOOLKIT_I9600 carries the result, even when a report concludes in failure without one; otherwise CDK_TOOLKIT_E9600 does, with the reports' text.
//
// Cancelling ctx stops the action with an error that satisfies errors.Is(err, ctx.Err()), and no result, where upstream can't be cancelled; the change set in progress is deleted first, as the toolkit's Cancellation section says (M.10-D6).
func (t *Toolkit) Validate(ctx context.Context, src Source, opts ValidateOptions) (*iohost.ValidateResult, error) {
	sv := t.services(iohost.ActionValidate)
	a, err := synthAndMeasure(ctx, sv, src, opts.Stacks)
	if err != nil {
		return nil, err
	}
	defer a.Close()
	return t.validate(ctx, sv, a.Assembly, opts)
}

// validate validates the selected stacks of a: upstream's _validate, which watch also calls with an assembly it has already produced.
func (t *Toolkit) validate(ctx context.Context, sv services, a *cloudassembly.Assembly, opts ValidateOptions) (*iohost.ValidateResult, error) {
	selection, err := selectStacks(a, opts.Stacks)
	if err != nil {
		return nil, err
	}
	reports, err := validation.Report(a, selection.Stacks)
	if err != nil {
		return nil, err
	}
	if reports == nil {
		reports = []cloudassembly.PluginReport{}
	}
	if !opts.Offline {
		online, err := t.validateOnline(ctx, sv, selection.Stacks)
		if err != nil {
			return nil, err
		}
		if online != nil {
			reports = append(reports, *online)
		}
	}
	res := &iohost.ValidateResult{Conclusion: validation.Conclusion(reports), PluginReports: reports}
	msg := iohost.ToolkitI9600.Msg("Validation did not find any problems.", *res)
	if slices.ContainsFunc(reports, func(r cloudassembly.PluginReport) bool { return len(r.Violations) > 0 }) {
		msg = iohost.ToolkitE9600.Msg(strings.Join(validation.Format(reports), "\n\n"), *res)
	}
	if err := sv.io.Notify(ctx, msg); err != nil {
		return nil, err
	}
	return res, nil
}

// validateOnline validates the stacks with CloudFormation's early validation, one at a time, and returns the report of the problems it found, or nil when it found none: upstream's validateOnline.
func (t *Toolkit) validateOnline(ctx context.Context, sv services, stacks []*cloudassembly.Stack) (*cloudassembly.PluginReport, error) {
	p, err := sv.aws(ctx)
	if err != nil {
		return nil, err
	}
	// The pass's messages go through a Host whose errors are marked, so that a stack's pass can tell a host's error from the others (M.10-D7).
	io := sv.io.WithHost(func(h iohost.Host) iohost.Host { return markingHost{h} })
	prep := newChangeSetPrep(io, p, t)
	var violations []cloudassembly.PolicyViolation
	for _, s := range stacks {
		// Nothing new starts once ctx is done (M.10-D6).
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		d, err := prep.validateStack(ctx, s)
		if err != nil {
			if err := onlineFailure(ctx, sv.io, s, err); err != nil {
				return nil, err
			}
			continue
		}
		violations = append(violations, onlineViolations(s, d)...)
	}
	// A diagnosis cut short by ctx isn't an error, so the last stack's is checked here.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(violations) == 0 {
		return nil, nil
	}
	return &cloudassembly.PluginReport{PluginName: onlinePluginName, Conclusion: cloudassembly.ConclusionFailure, Violations: violations}, nil
}

// onlineFailure handles err, the error of one stack's online validation, and returns the error that stops the action, or nil to go on with the next stack.
// A done context stops the action with err, which wraps the context's, since a report cut short would conclude in a success it hasn't established (M.10-D6); an error from the host, marked by [markingHost], stops it with the host's own error, as every action returns a host's error (M.10-D7); any other error is sent as CDK_TOOLKIT_W9602, as upstream's catch sends it, and a host's error sending that is returned, as upstream's catch rejects with it.
//
// A host's error is returned, which departs from upstream (M.10-D7, #102): upstream's catch handles it like any other, and reports it to the host that just failed as CDK_TOOLKIT_W9602, the one place where a host's error doesn't fail the action.
func onlineFailure(ctx context.Context, io *iohelper.Helper, s *cloudassembly.Stack, err error) error {
	if ctx.Err() != nil {
		return err
	}
	if hf, ok := errors.AsType[hostFailure](err); ok {
		return hf.err
	}
	return io.Notify(ctx, iohost.ToolkitW9602.Msg(fmt.Sprintf("Online validation could not be completed for stack '%s': %s", s.HierarchicalID(), errorMessage(err)), nil))
}

// markingHost is a Host whose errors are [hostFailure]s, so that the code that turns other errors into warnings can return them.
// A markingHost around another marks each error once.
type markingHost struct{ iohost.Host }

func (h markingHost) Notify(ctx context.Context, msg iohost.Message) error {
	if err := h.Host.Notify(ctx, msg); err != nil {
		return markHostError(err)
	}
	return nil
}

func (h markingHost) Request(ctx context.Context, req iohost.Request) (any, error) {
	resp, err := h.Host.Request(ctx, req)
	if err != nil {
		return nil, markHostError(err)
	}
	return resp, nil
}

// markHostError returns err as a [hostFailure], unless it is one already.
func markHostError(err error) error {
	if _, ok := err.(hostFailure); ok {
		return err
	}
	return hostFailure{err}
}

// hostFailure is an error a Host returned, through a [markingHost].
type hostFailure struct{ err error }

func (e hostFailure) Error() string { return e.err.Error() }
func (e hostFailure) Unwrap() error { return e.err }

// errorMessage returns err's message as JavaScript's error.message gives it, which upstream's W9602 writes: a toolkit error's message without its cause's, and an AWS error's message without the SDK's wrapping.
func errorMessage(err error) string {
	if e, ok := errors.AsType[*cdkerr.Error](err); ok && e.Msg != "" {
		return e.Msg
	}
	if e, ok := errors.AsType[smithy.APIError](err); ok {
		return e.ErrorMessage()
	}
	return err.Error()
}

// resourcePathSuffix is the location early validation's problems end with, which a violation's description leaves out, since its construct names the resource.
var resourcePathSuffix = regexp.MustCompile(`\s*\(at\s+/Resources/[^)]+\)\s*$`)

// onlineViolations returns the violations of stack s that diagnosis d found, one for each problem, as upstream's validateOnline maps them, or none when d found no problem.
func onlineViolations(s *cloudassembly.Stack, d diagnose.Diagnosis) []cloudassembly.PolicyViolation {
	if d.Kind != diagnose.Problem {
		return nil
	}
	var out []cloudassembly.PolicyViolation
	for _, p := range d.Problem.Problems {
		c := cloudassembly.ViolatingConstruct{ConstructPath: s.HierarchicalID()}
		if p.LogicalID != "" {
			c.ConstructPath += "/" + p.LogicalID
			c.CloudFormationResource = &cloudassembly.CloudFormationResource{TemplatePath: violationTemplatePath(s), LogicalID: p.LogicalID}
		}
		if p.SourceTrace != nil {
			c.ConstructPath = p.SourceTrace.ConstructPath
			if p.SourceTrace.CreationStackTrace != nil {
				c.StackTraces = []string{strings.Join(p.SourceTrace.CreationStackTrace, "\n")}
			}
		}
		out = append(out, cloudassembly.PolicyViolation{
			RuleName:            cmp.Or(p.ErrorCode, "CloudFormationValidation"),
			Description:         resourcePathSuffix.ReplaceAllString(p.Message, ""),
			Severity:            cloudassembly.ViolationFatal,
			ViolatingConstructs: []cloudassembly.ViolatingConstruct{c},
		})
	}
	return out
}

// violationTemplatePath returns the template path of an online violation in stack s: the stack's template file, as aws-cdk-lib's own reports name it.
//
// It is the file's name, which fixes an upstream defect (M.10-D8, #102): upstream's is "<stack name>.template.json", which names no file for a stack whose artifact ID differs from its name, such as a stack in a stage.
func violationTemplatePath(s *cloudassembly.Stack) string {
	return s.TemplateFile
}

// validationParameters returns the parameters of the validation change set of the stack s with template, deployed as deployed: those a deployment with the zero [StackParameters] would send, every deployed value kept, with UsePreviousValue, and the template's defaults for the rest (G.5-D2), so that a parameter with neither fails with MissingParameters, as a deployment does.
//
// They follow the deployment's rule, as J.6-D8 has the diff's, which fixes an upstream defect (M.10-D4, #102): upstream's are the template's defaults, supplyAll({}), so an existing stack is validated with its defaults rather than its deployed values, and one with a parameter without a default can't be validated at all.
func validationParameters(s *cloudassembly.Stack, template *cfntemplate.Object, deployed *cfnstack.Stack) ([]types.Parameter, error) {
	params, err := deploy.StackParameters{}.Resolve(deploy.NewTemplateParameters(template), s.StackName, nil, deployed.Parameters())
	if err != nil {
		return nil, err
	}
	return params.API, nil
}

// changeSetPrep prepares stacks' environments for change sets that are never executed, those of online validation here and of the diff in diff.go: what upstream's prepareChangeSetEnv needs of its Deployments (M.10-D2).
type changeSetPrep struct {
	io       *iohelper.Helper
	access   *awsauth.Access
	registry *bootstrap.Registry
	steps    *assetSteps
}

// newChangeSetPrep returns the preparation of one action, reaching AWS through p, with a publisher of its own for the stacks' templates.
func newChangeSetPrep(io *iohelper.Helper, p *awsauth.Provider, t *Toolkit) *changeSetPrep {
	registry := t.newRegistry(io)
	access := awsauth.NewAccess(p, io, registry)
	return &changeSetPrep{io: io, access: access, registry: registry, steps: newAssetSteps(io, access, registry)}
}

// changeSetEnv is a stack's environment prepared for a change set that is never executed: upstream's PreparedChangeSetEnv.
type changeSetEnv struct {
	target   deploy.Target // CFN, IO, Deployed, Artifact and Diagnoser
	template cfnstack.TemplateBody
	role     string // the execution role, its placeholders replaced
}

// prepare prepares s's environment for a change set that is never executed, in upstream's order: the stack's deploy role, for writing; the stack's templates published, as its asset manifests publish them; the template body, a template too large to pass directly uploaded as a deployment's is; the stack looked up, without deleting a failed creation; the execution role, its placeholders replaced; and a diagnoser that traces problems to s's constructs, without hook details: upstream's prepareChangeSetEnv.
// The body is override's when it is set, and s's template's otherwise.
// The bootstrap stack's version is checked only for the asset manifests, as upstream's is.
func (c *changeSetPrep) prepare(ctx context.Context, s *cloudassembly.Stack, override *cfntemplate.Object) (changeSetEnv, error) {
	target, err := c.access.ForStack(ctx, s, awsauth.ForWriting)
	if err != nil {
		return changeSetEnv{}, err
	}
	if err := c.steps.publishTemplates(ctx, s); err != nil {
		return changeSetEnv{}, err
	}
	env := c.registry.For(target.Environment, target.Config)
	lookup := func(ctx context.Context) (cfnstack.ToolkitInfo, error) {
		return env.Toolkit(ctx)
	}
	// A template too large to pass directly is uploaded before the change set names it, where upstream adds it to an AssetManifestBuilder it discards, so that its change set names an object never uploaded.
	added := &assets.Manifest{}
	template, err := cfnstack.BodyParameter(ctx, c.io, s, target.Environment, added, lookup, override)
	if err != nil {
		return changeSetEnv{}, err
	}
	if err := c.steps.publishAdded(ctx, s, target.Environment, added); err != nil {
		return changeSetEnv{}, err
	}
	cfn := cloudformation.NewFromConfig(target.Config, awsauth.CloudFormationOptions)
	deployed, err := cfnstack.Lookup(ctx, cfn, s.StackName, false)
	if err != nil {
		return changeSetEnv{}, err
	}
	role, err := cloudassembly.ResolvePlaceholders(ctx, s.CloudFormationExecutionRoleARN, c.access.Placeholders(target.Environment))
	if err != nil {
		return changeSetEnv{}, err
	}
	toolkitVersion := func(ctx context.Context) (int, error) {
		info, err := env.Toolkit(ctx)
		if err != nil {
			return 0, err
		}
		return info.Version()
	}
	diagnoser := diagnose.New(diagnose.Options{CFN: cfn, IO: c.io, Tracer: diagnose.NewStackTracer(s), TopLevelStackHierarchicalID: s.HierarchicalID(), ToolkitVersion: toolkitVersion})
	return changeSetEnv{
		target:   deploy.Target{CFN: cfn, IO: c.io, Deployed: deployed, Artifact: s, Diagnoser: diagnoser},
		template: template,
		role:     role,
	}, nil
}

// validateStack validates s with CloudFormation's early validation, and returns the diagnosis of its change set: upstream's createValidationChangeSet, with the parameters of M.10-D4, after the template is published, as upstream orders them.
func (c *changeSetPrep) validateStack(ctx context.Context, s *cloudassembly.Stack) (diagnose.Diagnosis, error) {
	env, err := c.prepare(ctx, s, nil)
	if err != nil {
		return diagnose.Diagnosis{}, err
	}
	template, err := cfntemplate.ReadTemplateFile(s.TemplatePath())
	if err != nil {
		return diagnose.Diagnosis{}, err
	}
	params, err := validationParameters(s, template, env.target.Deployed)
	if err != nil {
		return diagnose.Diagnosis{}, err
	}
	r, err := deploy.ValidationChangeSet(ctx, deploy.ValidationChangeSetOptions{
		Target:      env.target,
		StackInputs: deploy.StackInputs{Template: env.template, Parameters: params, Tags: deploy.StackTags(nil, s.Tags), RoleARN: env.role},
		Generated:   template,
	})
	if err != nil {
		return diagnose.Diagnosis{}, err
	}
	return r.Diagnosis, nil
}
