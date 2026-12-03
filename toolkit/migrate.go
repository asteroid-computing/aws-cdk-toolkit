// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/assets"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/deploy"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/resourceimport"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// migrate creates stack s by importing the resources f names for its environment, if any, and then deletes f: upstream's ResourceMigrator.tryMigrateResources, for the first selected stack.
// The import submits a copy of the stack's template without its CDKMetadata resource and its Outputs, which the deployment that follows adds from the synthesized template.
func (d *deployment) migrate(ctx context.Context, s *cloudassembly.Stack, f *resourceimport.MigrateFile) error {
	io := d.sv.io
	env, err := d.access.ResolveStackEnvironment(ctx, s)
	if err != nil {
		return err
	}
	resources := f.ResourcesFor(env)
	if resources == nil {
		return nil
	}
	if err := io.Infof(ctx, "%s: creating stack for resource migration...", s.DisplayName); err != nil {
		return err
	}
	if err := io.Infof(ctx, "%s: importing resources into stack...", s.DisplayName); err != nil {
		return err
	}
	template, err := cfntemplate.ReadTemplateFile(s.TemplatePath())
	if err != nil {
		return &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: "reading the template of stack " + s.DisplayName, Err: err}
	}
	start := time.Now()
	if err := d.importStack(ctx, s, resourceimport.StripForImport(template), resources, f.Path); err != nil {
		return err
	}
	elapsed := time.Since(start)
	if err := io.Notify(ctx, iohost.ToolkitI5002.Msg(fmt.Sprintf("\n✨  Resource migration time: %ss\n", formatSeconds(elapsed)), iohost.SpanEnd{Duration: elapsed})); err != nil {
		return err
	}
	if err := os.Remove(f.Path); err != nil {
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: "deleting the migrate file " + f.Path, Err: err}
	}
	return io.Infof(ctx, "%s: applying CDKMetadata and Outputs to stack (if applicable)...", s.DisplayName)
}

// importStack imports resources into stack s, submitting template, through an IMPORT change set it executes at once, without asking to approve it: upstream's ResourceImporter.importResources and the steps of deployStack it runs.
// file names the migrate file the resources come from, for the errors that refuse the deployment method.
//
// The deployment's method must deploy through a change set that is executed: a direct deployment fails with a [cdkerr.KindToolkit] error with Code "ImportRequiresChangeSet", as a hotswap deployment whose fallback is direct does, and a change set that isn't executed, or a hotswap deployment without a fallback, fails with a [cdkerr.KindToolkit] error naming file, before the stack is looked up.
// The stack is then looked up as a deployment looks it up, its parameters keep their deployed values, and the import is skipped when it would change nothing; it sends no tags, notification ARNs or rollback configuration, and isn't in express mode, as upstream's migration sends none.
// A stack that must be rolled back first fails with a [cdkerr.KindToolkit] error with Code "ImportNeedsRollback", after the change set is removed.
// Any failure sends CDK_TOOLKIT_E3900, and success "✅  <display name>", with " (no changes)" when it changed nothing.
func (d *deployment) importStack(ctx context.Context, s *cloudassembly.Stack, template *cfntemplate.Object, resources []types.ResourceToImport, file string) (err error) {
	io := d.sv.io
	defer func() {
		if err == nil {
			return
		}
		// A host's error replaces the import's, as it does for every other message.
		if nerr := io.Notify(context.WithoutCancel(ctx), iohost.ToolkitE3900.Msg(fmt.Sprintf("\n ❌  %s failed: %s", s.DisplayName, err), iohost.ErrorPayload{Err: err})); nerr != nil {
			err = nerr
		}
	}()
	method, err := importChangeSet(d.method, file)
	if err != nil {
		return err
	}
	target, err := d.target(ctx, s)
	if err != nil {
		return err
	}
	deployed, err := deploy.Lookup(ctx, target.cfn, io, s.StackName, d.opts.StackEventPollingInterval)
	if err != nil {
		return err
	}
	params, err := deploy.StackParameters{}.Resolve(deploy.NewTemplateParameters(template), s.StackName, nil, deployed.Parameters())
	if err != nil {
		return err
	}
	opts := deploy.PrepareOptions{
		Target: deploy.Target{
			CFN:                   target.cfn,
			IO:                    io,
			Deployed:              deployed,
			Artifact:              s,
			TerminationProtection: s.TerminationProtection,
			Diagnoser:             target.diagnoser,
			PollingInterval:       d.opts.StackEventPollingInterval,
			Rollback:              d.opts.Rollback.rollback(),
		},
		StackInputs: deploy.StackInputs{Parameters: params.API, RoleARN: target.role},
		ChangeSet:   deploy.ChangeSetOptions{Name: method.Name, ImportExistingResources: method.ImportExistingResources, RevertDrift: method.RevertDrift, ResourcesToImport: resources},
	}
	result, err := deploy.CanSkip(ctx, opts, template, params, deploy.SkipOptions{Environment: target.env})
	if err != nil {
		return err
	}
	if result == nil {
		added := &assets.Manifest{}
		lookup := func(ctx context.Context) (cfnstack.ToolkitInfo, error) {
			return target.bootstrap.Toolkit(ctx)
		}
		if opts.Template, err = cfnstack.BodyParameter(ctx, io, s, target.env, added, lookup, template); err != nil {
			return err
		}
		if err := d.steps.publishAdded(ctx, s, target.env, added); err != nil {
			return err
		}
		cs, err := deploy.Prepare(ctx, opts)
		if err != nil {
			return err
		}
		// The change set left unexecuted is removed on every way out.
		defer func() {
			if cerr := cs.Cleanup(ctx); cerr != nil {
				err = errors.Join(err, cerr)
			}
		}()
		r, err := cs.Execute(ctx)
		if err != nil {
			return err
		}
		switch r := r.(type) {
		case *deploy.NeedsRollbackFirst:
			return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "ImportNeedsRollback", Msg: fmt.Sprintf("stack %s is %s, and must be rolled back before resources are imported into it; roll it back with Toolkit.Rollback first", s.StackName, r.Status)}
		case *deploy.ReplacementRequiresRollback:
			return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "ImportNeedsRollback", Msg: fmt.Sprintf("importing resources into stack %s replaces a resource, which needs rollback enabled", s.StackName)}
		case *deploy.Deployed:
			result = r
		}
	}
	msg := "\n✅  " + s.DisplayName
	if result.NoOp {
		msg += " (no changes)"
	}
	return io.Infof(ctx, "%s", msg)
}

// importChangeSet returns the change set method an import deploys with, for the deployment's method m, or refuses m: upstream's refusal of a direct deployment with resources to import, and the refusals of the methods that would import nothing.
// file names the migrate file, for the refusals.
func importChangeSet(m DeploymentMethod, file string) (*ChangeSetDeployment, error) {
	switch m := m.(type) {
	case nil:
		return &ChangeSetDeployment{}, nil
	case *ChangeSetDeployment:
		if m.NoExecute {
			return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("the migrate file %s names resources to import, which needs a change set that is executed, but the change set method has NoExecute set", file)}
		}
		return m, nil
	case *HotswapDeployment:
		if m.Fallback == nil {
			return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("the migrate file %s names resources to import, which needs a change set that is executed, but the hotswap method has no fallback to deploy one", file)}
		}
		return importChangeSet(m.Fallback.(DeploymentMethod), file)
	}
	return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "ImportRequiresChangeSet", Msg: "Importing resources requires a changeset deployment"}
}
