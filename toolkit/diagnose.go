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
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/bootstrap"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/diagnose"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// DiagnoseOptions are the options for [Toolkit.Diagnose]: upstream's DiagnoseOptions, without toolkitStackName, since the bootstrap stack is the toolkit's [Options.ToolkitStackName] (M.9-D3).
// The zero value is upstream's default.
type DiagnoseOptions struct {
	// Stacks selects the stacks to diagnose; the zero Selector selects every stack, those in nested assemblies included.
	// A Selector with patterns or an expansion must also name its Strategy.
	Stacks cloudassembly.Selector

	// Concurrency is how many stacks are diagnosed at once; zero means 10, and a negative value is refused (M.9-D4, M.9-D5).
	Concurrency int
}

// DiagnoseResult is what [Toolkit.Diagnose] found: upstream's DiagnoseResult.
type DiagnoseResult struct {
	// Stacks are the stacks diagnosed, in the order they were selected.
	Stacks []iohost.DiagnosedStack
}

// defaultDiagnoseConcurrency is how many stacks are diagnosed at once when DiagnoseOptions.Concurrency is zero, as upstream's default.
const defaultDiagnoseConcurrency = 10

// Diagnose produces the cloud assembly from src and finds why the selected stacks' deployments failed: upstream's diagnose.
//
// Each stack is diagnosed from its current state: a failed or rolled-back stack from its events, any other from its change sets that failed, other than for having no changes.
// Its environment is accessed with its lookup role, or, when that fails, with a warning and its deploy role, for reading.
// As each stack's diagnosis finishes, it is sent as CDK_TOOLKIT_I9500 when there is no problem, CDK_TOOLKIT_E9500 with the problem when there is one, and CDK_TOOLKIT_W9501 when the stack couldn't be diagnosed, such as one that doesn't exist or is being updated, each with the [iohost.DiagnosedStack] as payload.
// A stack with a problem doesn't fail the action; it is in the result.
//
// A source whose [AppSynthOptions] set Debug gives the diagnosis the stack traces of the constructs that define the failed resources, which is why the CDK CLI's cdk diagnose turns on debug mode.
//
// It closes the assembly before returning.
// It fails with a [cdkerr.Error] of Kind [cdkerr.KindToolkit] when Concurrency is negative, with the errors of src, with those of [cloudassembly.Assembly.SelectStacks] when the selection cannot be made, and with those of AWS authentication when a stack's environment can't be accessed.
// When a stack's environment can't be accessed, or the host fails to take a stack's message, no further stack is started, those started finish, and the stacks diagnosed and reported are returned beside the errors, joined (M.9-D7).
// Cancelling ctx does the same, with an error that satisfies errors.Is(err, ctx.Err()); a diagnosis that finishes once ctx is done is neither sent nor returned, since a diagnosis cut short isn't the stack's state.
func (t *Toolkit) Diagnose(ctx context.Context, src Source, opts DiagnoseOptions) (*DiagnoseResult, error) {
	if opts.Concurrency < 0 {
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("the diagnose concurrency must not be negative, got %d", opts.Concurrency)}
	}
	sv := t.services(iohost.ActionDiagnose)
	a, err := synthAndMeasure(ctx, sv, src, opts.Stacks)
	if err != nil {
		return nil, err
	}
	defer a.Close()
	selection, err := selectStacks(a.Assembly, opts.Stacks)
	if err != nil {
		return nil, err
	}
	p, err := sv.aws(ctx)
	if err != nil {
		return nil, err
	}
	// M.9-D3: the bootstrap stack is the toolkit's, as deploy, rollback, bootstrap and destroy name it, which fixes an upstream defect, as the owner approved (#101): upstream's diagnose names it options.toolkitStackName ?? DEFAULT_TOOLKIT_STACK_NAME, so a toolkit made with another toolkitStackName reads CDKToolkit's version for the warning when DescribeEvents is denied unless each call repeats the name.
	registry := bootstrap.NewRegistry(t.toolkitStackName, sv.io)
	access := awsauth.NewAccess(p, sv.io, registry)

	diagnosed := make([]*iohost.DiagnosedStack, len(selection.Stacks))
	var (
		mu   sync.Mutex
		errs []error
		wg   sync.WaitGroup
	)
	stopped := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(errs) > 0 || ctx.Err() != nil
	}
	limit := make(chan struct{}, cmp.Or(opts.Concurrency, defaultDiagnoseConcurrency))
	for i, s := range selection.Stacks {
		// Waiting for a free slot needs no watch on ctx: the slot comes free when a diagnosis started finishes, which the action waits for anyway.
		limit <- struct{}{}
		if stopped() {
			break
		}
		wg.Go(func() {
			defer func() { <-limit }()
			ds, err := diagnoseStack(ctx, sv.io, access, registry, s)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
			}
			diagnosed[i] = ds
		})
	}
	// The action returns only once nothing it started is running (G.10-D3).
	wg.Wait()

	res := &DiagnoseResult{Stacks: []iohost.DiagnosedStack{}}
	for _, ds := range diagnosed {
		if ds != nil {
			res.Stacks = append(res.Stacks, *ds)
		}
	}
	if err := ctx.Err(); err != nil {
		errs = append(errs, err)
	}
	return res, errors.Join(errs...)
}

// diagnoseStack diagnoses one stack and sends the message that reports it: the body of upstream's diagnose callback.
// It returns nil, and sends nothing, when ctx is done once the diagnosis finishes.
func diagnoseStack(ctx context.Context, io *iohelper.Helper, access *awsauth.Access, registry *bootstrap.Registry, s *cloudassembly.Stack) (*iohost.DiagnosedStack, error) {
	target, err := access.ForLookupBestEffort(ctx, s)
	if err != nil {
		return nil, err
	}
	env := registry.For(target.Environment, target.Config)
	toolkitVersion := func(ctx context.Context) (int, error) {
		info, err := env.Toolkit(ctx)
		if err != nil {
			return 0, err
		}
		return info.Version()
	}
	d := diagnose.New(diagnose.Options{
		CFN:                         cloudformation.NewFromConfig(target.Config, awsauth.CloudFormationOptions),
		IO:                          io,
		Tracer:                      diagnose.NewStackTracer(s),
		TopLevelStackHierarchicalID: s.HierarchicalID(),
		ToolkitVersion:              toolkitVersion,
		FetchHookFailureDetails:     true,
		Exploration:                 func(context.Context) (aws.Config, error) { return target.Config, nil },
	}).FromFresh(ctx, s.StackName)
	if ctx.Err() != nil {
		return nil, nil
	}
	ds := &iohost.DiagnosedStack{StackName: s.StackName, HierarchicalID: s.HierarchicalID(), Result: d.StackDiagnosis()}
	if err := io.Notify(ctx, diagnosisMessage(*ds)); err != nil {
		return nil, err
	}
	return ds, nil
}

// diagnosisMessage returns the message that reports a stack's diagnosis: upstream's hostMessageFromDiagnosis.
func diagnosisMessage(s iohost.DiagnosedStack) iohost.Message {
	switch s.Result.Kind {
	case iohost.DiagnosisNoProblem:
		return iohost.ToolkitI9500.Msg("✅ Stack "+s.StackName+": no issues found.", s)
	case iohost.DiagnosisProblem:
		return iohost.ToolkitE9500.Msg("❌ Stack "+s.StackName+":\n"+diagnose.Format(s.Result.Problem), s)
	}
	return iohost.ToolkitW9501.Msg("⚠️ Could not diagnose stack "+s.StackName+": "+s.Result.Message, s)
}
