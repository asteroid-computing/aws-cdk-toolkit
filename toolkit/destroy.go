// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cloudformation"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/deploy"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/stackevents"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/workgraph"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// DestroyOptions are the options for [Toolkit.Destroy]: upstream's DestroyOptions.
type DestroyOptions struct {
	// Stacks selects the stacks to destroy; the zero Selector selects every stack, those in nested assemblies included, with no expansion.
	// cdk destroy adds the stacks that depend on the ones named, ExpandDownstream, which the default doesn't, so that destroying a stack another imports from fails with CloudFormation's "export in use" unless the dependent stack is selected too.
	Stacks cloudassembly.Selector

	// RoleARN is the role CloudFormation deletes the stacks with, in place of each stack's execution role; placeholders such as ${AWS::AccountId} are replaced.
	RoleARN string

	// Concurrency is how many stacks are destroyed at once; zero means 1, and a negative value is refused (G.8-D5).
	Concurrency int

	// Express deletes the stacks in express mode.
	Express bool

	// StackEventPollingInterval is how long to wait between reads of a stack's events, and of its status; zero means each one's default, 2 s and 5 s.
	StackEventPollingInterval time.Duration
}

// DestroyResult is what [Toolkit.Destroy] destroyed: upstream's DestroyResult.
type DestroyResult struct {
	// Stacks are the stacks destroyed, or found not to exist, in the order they finished (G.8-D6).
	Stacks []DestroyedStack
}

// DestroyedStack is one stack [Toolkit.Destroy] destroyed, or found not to exist: upstream's DestroyedStack.
type DestroyedStack struct {
	// StackName is the name the stack is deployed as.
	StackName string

	// Environment is the stack's environment, resolved, so that an environment-agnostic stack's names the account and region it was destroyed in, as upstream documents and doesn't do (G.8-D6).
	Environment cloudassembly.Environment

	// StackARN is the stack's ARN, or empty when it didn't exist.
	StackARN string

	// StackExisted reports whether the stack existed.
	StackExisted bool
}

// Destroy produces the cloud assembly from src and destroys the selected stacks, each after the stacks that depend on it: upstream's destroy.
//
// Patterns that match no stack get CDK_TOOLKIT_W7010, with the stacks they match when case is ignored; a selection of no stacks gets CDK_TOOLKIT_W7011 and destroys nothing.
// Then it asks CDK_TOOLKIT_I7010 to confirm, which defaults to yes, so that a host that doesn't answer requests, console.Default() included, destroys without asking, as upstream's non-interactive host does.
// Each stack is deleted with deploy.Destroy, with its deploy role assumed and its execution role, or opts.RoleARN, both with their placeholders replaced, Concurrency stacks at once, in the order I.1's work graph gives.
//
// It departs from upstream in five places:
//
//   - declining the confirmation sends CDK_TOOLKIT_E7010 and fails with a [cdkerr.KindAborted] error with Code "DestroyAborted", the CDK CLI's, where upstream's library returns success with no stacks (G.8-D4);
//   - a negative Concurrency is refused before synthesis, where upstream's work graph never settles (G.8-D5);
//   - when a stack fails to delete, the stacks destroyed until then are returned beside the errors of every stack that failed, joined, where upstream rejects with the last error only (EI-1, EI-4);
//   - each result's environment is resolved (G.8-D6);
//   - a stack's span ends when the stack fails, after CDK_TOOLKIT_E7900, where upstream leaves it open (K.3-D10).
//
// Cancelling ctx stops new deletions; a deletion already started goes on in CloudFormation, as the toolkit's Cancellation section says.
func (t *Toolkit) Destroy(ctx context.Context, src Source, opts DestroyOptions) (*DestroyResult, error) {
	if opts.Concurrency < 0 {
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("the destroy concurrency must not be negative, got %d", opts.Concurrency)}
	}
	sv := t.services(iohost.ActionDestroy)
	a, err := synthAndMeasure(ctx, sv, src, opts.Stacks)
	if err != nil {
		return nil, err
	}
	defer a.Close()
	return t.destroy(ctx, sv, a.Assembly, "destroy", opts)
}

// destroy destroys the selected stacks of a, naming the work by action, "destroy", or "deploy" when K.3's deploy destroys an empty stack: upstream's _destroy.
func (t *Toolkit) destroy(ctx context.Context, sv services, a *cloudassembly.Assembly, action string, opts DestroyOptions) (*DestroyResult, error) {
	io := sv.io
	sel := defaultSelector(opts.Stacks)
	selection, err := a.SelectStacks(sel, cloudassembly.SelectOptions{SuggestPatternMatches: true})
	if err != nil {
		return nil, err
	}
	// The patterns that matched nothing, in the order they were given.
	seen := map[string]bool{}
	for _, p := range sel.Patterns {
		matches, ok := selection.Suggestions[p]
		if !ok || seen[p] {
			continue
		}
		seen[p] = true
		suggestion := ""
		if len(matches) > 0 {
			suggestion = " Do you mean " + strings.Join(matches, ", ") + "?"
		}
		if err := io.Notify(ctx, iohost.ToolkitW7010.Msg(p+" does not exist."+suggestion, nil)); err != nil {
			return nil, err
		}
	}
	if len(selection.Stacks) == 0 {
		if err := io.Notify(ctx, iohost.ToolkitW7011.Msg("No stacks match the name(s): "+strings.Join(sel.Patterns, ", "), nil)); err != nil {
			return nil, err
		}
		return &DestroyResult{Stacks: []DestroyedStack{}}, nil
	}

	ids := make([]string, len(selection.Stacks))
	for i, s := range selection.Stacks {
		ids[i] = s.HierarchicalID()
	}
	answer, err := io.Request(ctx, iohost.ToolkitI7010.Req("Are you sure you want to delete: "+strings.Join(ids, ", "), iohost.ConfirmationRequest{Motivation: "Destroying stacks is an irreversible action"}))
	if err != nil {
		return nil, err
	}
	if confirmed, _ := answer.(bool); !confirmed {
		if err := io.Notify(ctx, iohost.ToolkitE7010.Msg("Aborted by user", nil)); err != nil {
			return nil, err
		}
		return nil, &cdkerr.Error{Kind: cdkerr.KindAborted, Code: "DestroyAborted", Msg: "Deletion cancelled"}
	}

	p, err := sv.aws(ctx)
	if err != nil {
		return nil, err
	}
	access := awsauth.NewAccess(p, io, nil)
	span, err := iohelper.Begin(ctx, io, iohelper.SpanDestroyAction, iohost.StackDestroy{Stacks: selection.Stacks})
	if err != nil {
		return nil, err
	}
	g, err := workgraph.BuildDestroy(selection.Stacks)
	if err != nil {
		return nil, err
	}
	var mu sync.Mutex
	count := 0
	total := len(selection.Stacks)
	results, runErr := workgraph.Run(ctx, span.Helper(), g, workgraph.Limits{Stack: cmp.Or(opts.Concurrency, 1)}, workgraph.Actions[DestroyedStack]{
		Stack: func(ctx context.Context, n *workgraph.StackNode) (DestroyedStack, error) {
			mu.Lock()
			count++
			current := count
			mu.Unlock()
			return t.destroyStack(ctx, span.Helper(), access, n.Stack, action, current, total, opts)
		},
	})
	// The action's span ends on every way out, as upstream's finally ends it, under WithoutCancel, since it is cleanup.
	if _, err := span.End(context.WithoutCancel(ctx), iohost.SpanEnd{}); err != nil && runErr == nil {
		runErr = err
	}
	if results == nil {
		results = []DestroyedStack{}
	}
	return &DestroyResult{Stacks: results}, runErr
}

// destroyStack destroys one stack, the current'th of total, in its own span: the body of upstream's destroyStack callback.
func (t *Toolkit) destroyStack(ctx context.Context, io *iohelper.Helper, access *awsauth.Access, s *cloudassembly.Stack, action string, current, total int, opts DestroyOptions) (DestroyedStack, error) {
	span, err := iohelper.BeginText(ctx, io, iohelper.SpanDestroyStack, fmt.Sprintf("%s: destroying... [%d/%d]", s.DisplayName, current, total), iohost.StackDestroyProgress{Total: total, Current: current, Stack: s})
	if err != nil {
		return DestroyedStack{}, err
	}
	sio := span.Helper()
	res, env, err := destroyInEnvironment(ctx, sio, access, s, opts)
	if err != nil {
		nerr := sio.Notify(ctx, iohost.ToolkitE7900.Msg(fmt.Sprintf("\n ❌  %s: %s failed %s", s.DisplayName, action, err), iohost.ErrorPayload{Err: err}))
		// The span ends when the stack fails too, under WithoutCancel, since it is cleanup, which fixes an upstream defect (K.3-D10, #82): upstream ends it only on success, so a host timing the stack waits for an end that never comes.
		// Its own error is dropped, as the stack's is returned.
		_, _ = span.End(context.WithoutCancel(ctx), iohost.SpanEnd{})
		if nerr != nil {
			return DestroyedStack{}, nerr
		}
		return DestroyedStack{}, err
	}
	outcome := action + "ed"
	if res.StackARN == "" {
		outcome = "not deployed, nothing to destroy"
	}
	if err := sio.Notify(ctx, iohost.ToolkitI7900.Msg(fmt.Sprintf("\n✅  %s: %s", s.DisplayName, outcome), s)); err != nil {
		return DestroyedStack{}, err
	}
	if opts.Express {
		if w := expressDestroyWarning(res.StabilizingResources); w != "" {
			if err := sio.Notify(ctx, iohost.ToolkitW7902.Msg(w, nil)); err != nil {
				return DestroyedStack{}, err
			}
		}
	}
	if _, err := span.End(ctx, iohost.SpanEnd{}); err != nil {
		return DestroyedStack{}, err
	}
	return DestroyedStack{StackName: s.StackName, Environment: env, StackARN: res.StackARN, StackExisted: res.StackARN != ""}, nil
}

// destroyInEnvironment deletes the stack with its deploy role assumed and its execution role, or opts.RoleARN, both with their placeholders replaced: upstream's Deployments.destroyStack.
// It returns the stack's environment, resolved, with the result.
func destroyInEnvironment(ctx context.Context, io *iohelper.Helper, access *awsauth.Access, s *cloudassembly.Stack, opts DestroyOptions) (*deploy.Destroyed, cloudassembly.Environment, error) {
	target, err := access.ForStack(ctx, s, awsauth.ForWriting)
	if err != nil {
		return nil, cloudassembly.Environment{}, err
	}
	role, err := cloudassembly.ResolvePlaceholders(ctx, cmp.Or(opts.RoleARN, s.CloudFormationExecutionRoleARN), access.Placeholders(target.Environment))
	if err != nil {
		return nil, cloudassembly.Environment{}, err
	}
	res, err := deploy.Destroy(ctx, deploy.DestroyOptions{
		CFN:             cloudformation.NewFromConfig(target.Config, awsauth.CloudFormationOptions),
		IO:              io,
		Artifact:        s,
		Name:            s.StackName,
		RoleARN:         role,
		Express:         opts.Express,
		PollingInterval: opts.StackEventPollingInterval,
	})
	return res, target.Environment, err
}

// expressDestroyWarning is the warning for resources that express mode left tearing down, or "" for none: upstream's formatExpressStabilizationWarning for a destroy, without colour.
func expressDestroyWarning(resources []stackevents.StabilizingResource) string {
	if list := stabilizingList(resources); list != "" {
		return "⚠️  Stack deleted using Express Mode. Resources still tearing down: " + list + "\n"
	}
	return ""
}
