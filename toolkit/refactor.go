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

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/refactor"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/validation"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// RefactorOptions are the options of [Toolkit.Refactor]: upstream's RefactorOptions.
type RefactorOptions struct {
	// Stacks selects the stacks to compare with the deployed ones; the zero value selects every stack.
	Stacks cloudassembly.Selector

	// DryRun shows each environment's refactor, and changes and uploads nothing.
	DryRun bool

	// Overrides settle the moves that are ambiguous, since resources that are the same could each have moved to more than one place.
	Overrides []MappingGroup

	// AdditionalStackNames are the names of deployed stacks to compare besides those with a selected stack's name, such as one the app no longer has.
	AdditionalStackNames []string

	// Force refactors without asking for confirmation.
	Force bool

	// RoleARN is the role to assume for the refactor in each environment, as it is, in place of the deploy role its stacks share.
	// The deployment that finishes the refactor uses each stack's own roles.
	RoleARN string
}

// MappingGroup are the moves of resources in one environment: upstream's MappingGroup.
type MappingGroup struct {
	// Account and Region are the environment.
	Account, Region string

	// Resources maps where each resource is deployed to where it is in the app.
	// A location is "<stack name>.<logical ID>" or a construct path, such as "MyStack/MyBucket/Resource".
	Resources map[string]string
}

// RefactorResult is what [Toolkit.Refactor] found and did.
// Upstream's refactor resolves with nothing.
type RefactorResult struct {
	// Environments are the environments compared, in the order their stacks first appear in the app; one that Refactor stopped before has no entry.
	Environments []RefactoredEnvironment
}

// RefactoredEnvironment is what [Toolkit.Refactor] found and did in one environment.
type RefactoredEnvironment struct {
	// Environment is the environment, resolved.
	Environment cloudassembly.Environment

	// Mappings are the resources that moved or were renamed.
	Mappings []cfndiff.TypedMapping

	// AmbiguousPaths are the moves that can't be told apart, which keep the environment from being refactored until an override settles them.
	AmbiguousPaths []cfndiff.AmbiguousMove

	// Refactored is whether CloudFormation moved the resources, which it has even when the deployment that finishes the refactor failed.
	Refactored bool
}

// Refactor produces the cloud assembly from src, finds the resources of the selected stacks that moved to another stack or were renamed since they were deployed, and moves them with CloudFormation's stack refactors, so that they keep their data where a deployment would replace them: upstream's refactor.
//
// The selected stacks' validation findings are checked first, for a dry run too, as [Toolkit.Deploy] checks them, and the deployment that finishes an environment's refactor sends those of its stacks again.
// The selected stacks are then grouped by the environment each resolves to, and each environment is refactored in turn, once the deployed stacks of them all have been read with their base credentials.
// An environment's deployed stacks are those with a selected stack's name, or one of opts.AdditionalStackNames.
// Its refactor is sent as CDK_TOOLKIT_I8900, the moves found and those that are ambiguous, and stops there for a dry run, or when there is an ambiguous move or none at all.
// CDK_TOOLKIT_I8910 then asks to go on, unless opts.Force is set; it defaults to yes, so that a host that doesn't answer requests refactors without asking.
// The stacks' new templates are built, one larger than 50 KiB being uploaded to the environment's staging bucket, and the stack refactor is created and executed through opts.RoleARN, or the deploy role the environment's selected stacks share.
// The stacks it changed are then deployed from the same cloud assembly, forced, as [Toolkit.Deploy] deploys them, asking CDK_TOOLKIT_I5060 for each that changes, since a refactor leaves out what isn't a resource's move, such as their CDKMetadata.
//
// A refactor only moves resources, so an environment whose resources were also added, removed or changed fails with a [cdkerr.KindToolkit] error with Code "RefactorResourceMismatch", and one with a selected stack that isn't deployed fails naming it.
// It also fails with Code "ResourceLocationNotFound" for an override that names no resource, "MultipleDeploymentRoles" when its stacks' deploy roles differ and opts.RoleARN is empty, "BootstrapVersionTooLow" when its bootstrap version is below 28, "TemplateTooLargeToRefactor" when a template must be uploaded and it isn't bootstrapped, and without a Code when CloudFormation can't create or execute the refactor.
//
// A failure in one environment is sent as CDK_TOOLKIT_E8900, and the others are still refactored; a declined confirmation is a [cdkerr.KindAborted] error with Code "RefactorAborted", and they are still asked about.
// The errors are returned joined, each naming its environment, beside the result.
// A host's error, or a cancelled ctx, stops the action after the environment it happened in; but a host's error on a message about AWS credentials, such as the warning that a role can't be assumed, is the environment's failure, like any other.
//
// Before synthesis, it fails with Code "MissingEnvironmentsArray" for an override without Resources, and with Code "DuplicateDestinationResource" for one that gives two resources the same destination, as the CDK CLI's override file does.
//
// Cancelling ctx starts nothing new; a stack refactor already begun goes on in CloudFormation, and the error names it.
func (t *Toolkit) Refactor(ctx context.Context, src Source, opts RefactorOptions) (*RefactorResult, error) {
	if err := checkMappingGroups(opts.Overrides); err != nil {
		return nil, err
	}
	sv := t.services(iohost.ActionRefactor)
	a, err := synthAndMeasure(ctx, sv, src, opts.Stacks)
	if err != nil {
		return nil, err
	}
	defer a.Close()
	selection, err := selectStacks(a.Assembly, opts.Stacks)
	if err != nil {
		return nil, err
	}
	if err := validation.Check(ctx, sv.io, a.Assembly, selection.Stacks, t.failAt); err != nil {
		return nil, err
	}
	local, err := localStacks(selection.Stacks)
	if err != nil {
		return nil, err
	}
	p, err := sv.aws(ctx)
	if err != nil {
		return nil, err
	}
	groups, err := refactor.Group(ctx, p, local, opts.AdditionalStackNames)
	if err != nil {
		return nil, err
	}

	// The environments' messages go through a Host whose errors are marked, so that a host's error, which stops the action, can be told from an environment's.
	// Those of the AWS access don't, since the toolkit's actions share it.
	io := sv.io.WithHost(func(h iohost.Host) iohost.Host { return markingHost{h} })
	r := &refactoring{
		t: t, a: a.Assembly, opts: opts, io: io,
		x:      &refactor.Executor{IO: io, Provider: p, Registry: t.newRegistry(io), RoleARN: opts.RoleARN},
		stacks: map[*refactor.Stack]*cloudassembly.Stack{},
	}
	for i, s := range local {
		r.stacks[s] = selection.Stacks[i]
	}
	res := &RefactorResult{}
	var errs []error
	for _, g := range groups {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		res.Environments = append(res.Environments, RefactoredEnvironment{Environment: g.Env})
		env := &res.Environments[len(res.Environments)-1]
		if err := r.environment(ctx, g, env); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", g.Env.Name, err))
			if stopsRefactoring(ctx, err) {
				break
			}
			if err := r.report(ctx, env, err); err != nil {
				errs = append(errs, err)
				break
			}
		}
	}
	return res, errors.Join(errs...)
}

// checkMappingGroups checks the overrides as upstream's parseMappingGroups checks the file they are read from.
func checkMappingGroups(groups []MappingGroup) error {
	for _, g := range groups {
		if g.Resources == nil {
			return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "MissingEnvironmentsArray", Msg: "Expected an 'environments' array whose entries each have a 'resources' object"}
		}
		seen := map[string]bool{}
		for _, destination := range g.Resources {
			if seen[destination] {
				return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "DuplicateDestinationResource", Msg: fmt.Sprintf("Duplicate destination resource '%s' in environment %s/%s", destination, g.Account, g.Region)}
			}
			seen[destination] = true
		}
	}
	return nil
}

// localStacks returns the stacks of an assembly for package refactor, in the same order.
func localStacks(stacks []*cloudassembly.Stack) ([]*refactor.Stack, error) {
	local := make([]*refactor.Stack, len(stacks))
	for i, s := range stacks {
		template, err := cfntemplate.ReadTemplateFile(s.TemplatePath())
		if err != nil {
			return nil, err
		}
		local[i] = &refactor.Stack{Env: s.Environment, Name: s.StackName, Template: template, AssumeRoleARN: s.AssumeRoleARN}
	}
	return local, nil
}

// refactoring is what the environments of one refactor action share.
type refactoring struct {
	t      *Toolkit
	a      *cloudassembly.Assembly
	opts   RefactorOptions
	io     *iohelper.Helper
	x      *refactor.Executor
	stacks map[*refactor.Stack]*cloudassembly.Stack // the assembly's stack each local one is
}

// newStacksError refuses an environment's refactor because stacks of the app aren't deployed.
type newStacksError struct{ error }

// environment refactors the environment of g, recording in out what it found and did.
func (r *refactoring) environment(ctx context.Context, g refactor.EnvGroup, out *RefactoredEnvironment) error {
	var header strings.Builder
	if err := cfndiff.FormatEnvironmentHeader(&header, g.Env.Name); err != nil {
		return err
	}
	if err := r.io.Infof(ctx, "%s", header.String()); err != nil {
		return err
	}
	// CloudFormation reads the resources it moves to a stack it creates with the role that calls it, and the bootstrap stack's deploy role can't read every type, so such a refactor would be rolled back.
	var created []string
	for _, s := range g.Local {
		if !slices.ContainsFunc(g.Deployed, func(d *refactor.Stack) bool { return d.Name == s.Name }) {
			created = append(created, s.Name)
		}
	}
	if len(created) > 0 {
		are := " is"
		if len(created) > 1 {
			are = "s are"
		}
		return newStacksError{&cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("The following stack%s new: %s\nCreation of new stacks is not yet supported by the refactor command. Please deploy any new stacks separately before refactoring your stacks.", are, strings.Join(created, ", "))}}
	}

	var overrides []refactor.Mapping
	if i := slices.IndexFunc(r.opts.Overrides, func(o MappingGroup) bool { return o.Account == g.Env.Account && o.Region == g.Env.Region }); i >= 0 {
		var err error
		if overrides, err = refactor.Overrides(r.opts.Overrides[i].Resources, g.Deployed, g.Local); err != nil {
			return err
		}
	}
	c, err := refactor.NewContext(g.Env, g.Deployed, g.Local, overrides, false)
	if err != nil {
		return err
	}
	mappings, ambiguous := c.Mappings(), c.Ambiguous()
	if len(mappings) == 0 && len(ambiguous) == 0 {
		return r.io.Infof(ctx, "Nothing to refactor.")
	}
	if err := r.show(ctx, mappings, ambiguous, out); err != nil {
		return err
	}
	if r.opts.DryRun || len(mappings) == 0 || len(ambiguous) > 0 {
		return nil
	}
	if err := r.confirm(ctx); err != nil {
		return err
	}

	definitions, err := r.x.StackDefinitions(ctx, g.Env, mappings, g.Deployed, g.Local)
	if err != nil {
		return err
	}
	if err := r.io.Infof(ctx, "Refactoring..."); err != nil {
		return err
	}
	if out.Refactored, err = r.x.Execute(ctx, c, definitions); err != nil {
		return err
	}
	if err := r.io.Infof(ctx, "✅  Stack refactor complete"); err != nil {
		return err
	}
	if err := r.io.Infof(ctx, "Deploying updated stacks to finalize refactor..."); err != nil {
		return err
	}
	if err := r.finish(ctx, g, definitions); err != nil {
		return fmt.Errorf("deploying the refactored stacks: %w", err)
	}
	return nil
}

// show sends the refactor found in an environment, and records it in out.
func (r *refactoring) show(ctx context.Context, mappings []refactor.Mapping, ambiguous [][2][]string, out *RefactoredEnvironment) error {
	for _, m := range mappings {
		// The metadata resource's own move is of no interest to a person.
		if typed := m.Typed(); typed.Type != "AWS::CDK::Metadata" {
			out.Mappings = append(out.Mappings, typed)
		}
	}
	for _, paths := range ambiguous {
		out.AmbiguousPaths = append(out.AmbiguousPaths, cfndiff.AmbiguousMove{Removed: paths[0], Added: paths[1]})
	}
	var text strings.Builder
	if err := cfndiff.FormatTypedMappings(&text, out.Mappings); err != nil {
		return err
	}
	if len(ambiguous) > 0 {
		text.WriteString("\n")
		if err := cfndiff.FormatAmbiguousMappings(&text, out.AmbiguousPaths); err != nil {
			return err
		}
	}
	return r.io.Notify(ctx, iohost.ToolkitI8900.Msg(text.String(), iohost.RefactorResult{TypedMappings: out.Mappings, AmbiguousPaths: out.AmbiguousPaths}))
}

// confirm asks to refactor an environment, unless the action is forced, and fails when that is declined.
func (r *refactoring) confirm(ctx context.Context) error {
	if r.opts.Force {
		return nil
	}
	answer, err := r.io.Request(ctx, iohost.ToolkitI8910.Req("Do you wish to refactor these resources?", iohost.ConfirmationRequest{Motivation: "User input is needed"}))
	if err != nil {
		return err
	}
	if confirmed, _ := answer.(bool); !confirmed {
		return &cdkerr.Error{Kind: cdkerr.KindAborted, Code: "RefactorAborted", Msg: "refactoring canceled"}
	}
	// A cancellation while the host was asked changes nothing.
	return ctx.Err()
}

// report sends err, why env wasn't refactored, or not finished.
func (r *refactoring) report(ctx context.Context, env *RefactoredEnvironment, err error) error {
	if _, ok := err.(newStacksError); ok {
		return r.io.Errorf(ctx, "%s", errorMessage(err))
	}
	if e, ok := err.(*cdkerr.Error); ok && e.Kind == cdkerr.KindAborted {
		return r.io.Infof(ctx, "Refactoring canceled for environment %s", env.Environment.Name)
	}
	message := errorMessage(err)
	if env.Refactored {
		// What failed is a stack's deployment or its settling, which only the whole error names.
		message = err.Error()
	}
	if err := r.io.Notify(ctx, iohost.ToolkitE8900.Msg("❌  Refactor failed: "+message, iohost.ErrorPayload{Err: err})); err != nil {
		return err
	}
	// The API doesn't always return a friendly message, so the whole error is of use too.
	return r.io.Debugf(ctx, "%s", err.Error())
}

// stopsRefactoring reports whether err, an environment's, stops the environments after it too, since they could only fail the same way.
func stopsRefactoring(ctx context.Context, err error) bool {
	_, ok := errors.AsType[hostFailure](err)
	return ok || ctx.Err() != nil
}

// finish deploys the stacks of g whose definitions the refactor sent, forced, since a refactor leaves out what isn't a resource's move.
// It deploys them from the assembly the refactor was found in: producing it again could give other templates than those refactored, and would fail for a source whose output directory this action still holds locked.
func (r *refactoring) finish(ctx context.Context, g refactor.EnvGroup, definitions []types.StackDefinition) error {
	sel := cloudassembly.Selector{Strategy: cloudassembly.StrategyPatternMustMatch}
	for _, s := range g.Local {
		if slices.ContainsFunc(definitions, func(d types.StackDefinition) bool { return aws.ToString(d.StackName) == s.Name }) {
			sel.Patterns = append(sel.Patterns, globEscaper.Replace(r.stacks[s].HierarchicalID()))
		}
	}
	sv := r.t.servicesOn(markingHost{r.t.host}, iohost.ActionDeploy)
	_, err := r.t.deploy(ctx, sv, r.a, 0, DeployOptions{Stacks: sel, Force: true}, deployExtras{})
	return err
}

// globEscaper makes a stack's hierarchical ID a pattern that matches it alone.
var globEscaper = strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`, "{", `\{`, "!", `\!`, "@", `\@`, "+", `\+`)
