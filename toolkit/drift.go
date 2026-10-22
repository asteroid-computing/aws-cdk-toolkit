// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"cmp"
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/service/cloudformation"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/drift"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// DriftOptions are the options for [Toolkit.Drift]: upstream's DriftOptions.
type DriftOptions struct {
	// Stacks selects the stacks to check for drift; the zero Selector selects every stack, those in nested assemblies included, with no expansion.
	Stacks cloudassembly.Selector
}

// DriftResult is what [Toolkit.Drift] found: upstream's map of DriftResult by stack display name, as a slice (K.5-D2).
type DriftResult struct {
	// Stacks are the drift of the stacks checked, in the order they were selected; a stack for which CloudFormation returned no drift results has no entry.
	Stacks []iohost.StackDrift
}

// Drift produces the cloud assembly from src and checks the selected stacks, one at a time, for drift: upstream's drift.
//
// The checks are a span, CDK_TOOLKIT_I4000 to CDK_TOOLKIT_I4592, whose start code is the diff's, as upstream's is (A.3-D2).
// Each stack is checked with the base credentials for its environment, resolved, and no role, as upstream checks it, so that a stack in another account needs credentials for that account, and others fail with Code "IncorrectDefaultCredentials" (K.5-D8).
// CloudFormation's drift detection is started, waited for, and its records read, as the internal drift package's Detect does, failing with Code "DriftDetectionFailed" when CloudFormation reports the detection failed (K.5-D9), or "DriftDetectionTimeout" after 5 minutes (K.5-D10); every page of records is read.
// A stack for which CloudFormation returns no drift results gets CDK_TOOLKIT_W4591 and no entry in the result; the others get their header at info, their sections in sync and unchecked at debug, modified and deleted at info, and CDK_TOOLKIT_I4590 with the summary.
// The span ends with the number of resources with drift, and of those unchecked, and a warning follows when any stack had no drift results.
//
// The selected stacks' validation findings aren't checked, as upstream's drift doesn't check them, unlike [Toolkit.Synth], [Toolkit.Deploy] and [Toolkit.Rollback], so that an app with error annotations can still be checked for drift (K.5-D7).
//
// A stack's error is "<display name>: " and its cause, which errors.Is and errors.As find; the stacks after it aren't checked.
//
// The formatted sections carry no colour, as ADR 0001 translates coloured strings inside results into structured results, rendered separately (K.5-D4).
//
// It departs from upstream in five places:
//
//   - the result is a slice in selection order, where upstream's is an object keyed by display name, and each entry carries the stack's name, display name, resolved environment and drift records besides upstream's counts and sections (K.5-D2, K.5-D3);
//   - when a stack fails, the stacks checked until then are returned beside the error, where upstream returns none (K.5-D5);
//   - every page of a stack's drift records is read, where upstream reads the first only, so that on a large stack the resources beyond it are reported unchecked and their drift is never seen (K.5-D1);
//   - a stack's error names the stack, where upstream's doesn't say which stack failed (K.5-D6);
//   - the span ends when the checks fail, with the counts so far, where upstream leaves it open (K.3-D10).
//
// Cancelling ctx stops the wait for a detection, which goes on in CloudFormation, and no further stack is checked.
func (t *Toolkit) Drift(ctx context.Context, src Source, opts DriftOptions) (*DriftResult, error) {
	sv := t.services(iohost.ActionDrift)
	a, err := synthAndMeasure(ctx, sv, src, opts.Stacks)
	if err != nil {
		return nil, err
	}
	defer a.Close()
	return t.drift(ctx, sv, a.Assembly, opts)
}

// drift checks the selected stacks of a for drift: the body of upstream's drift.
func (t *Toolkit) drift(ctx context.Context, sv services, a *cloudassembly.Assembly, opts DriftOptions) (*DriftResult, error) {
	selection, err := selectStacks(a, opts.Stacks)
	if err != nil {
		return nil, err
	}
	span, err := iohelper.Begin(ctx, sv.io, iohelper.SpanDriftApp, iohost.StackSelectionDetails{Stacks: defaultSelector(opts.Stacks)})
	if err != nil {
		return nil, err
	}
	sio := span.Helper()
	unavailable, total, unchecked := 0, 0, 0
	endText := func() string {
		text := fmt.Sprintf("\n✨  Number of resources with drift: %d", total)
		if unchecked > 0 {
			text += fmt.Sprintf(" (%d unchecked)", unchecked)
		}
		return text
	}
	// fail ends the span with the counts so far, under WithoutCancel, since it is cleanup, and returns res and err, which fixes an upstream defect (K.3-D10, #82): upstream ends the span only on success, so a host timing the checks waits for an end that never comes.
	// The span's own error is dropped, as err is returned.
	fail := func(res *DriftResult, err error) (*DriftResult, error) {
		_, _ = span.EndText(context.WithoutCancel(ctx), endText(), iohost.SpanEnd{})
		return res, err
	}
	p, err := sv.aws(ctx)
	if err != nil {
		return fail(nil, err)
	}
	res := &DriftResult{Stacks: []iohost.StackDrift{}}
	for _, s := range selection.Stacks {
		d, err := driftStack(ctx, sio, p, s)
		if err != nil {
			// The stacks checked until then are returned beside the error (K.5-D5).
			// The error names the stack, so that errors.Is and errors.As still find its cause, which fixes an upstream defect (K.5-D6, #84): upstream returns the error as it is, so that when several stacks are checked it doesn't say which one failed.
			return fail(res, fmt.Errorf("%s: %w", cmp.Or(s.DisplayName, s.StackName), err))
		}
		if d == nil {
			unavailable++
			continue
		}
		res.Stacks = append(res.Stacks, *d)
		total += d.NumResourcesWithDrift
		unchecked += d.NumResourcesUnchecked
	}
	if _, err := span.EndText(ctx, endText(), iohost.SpanEnd{}); err != nil {
		return res, err
	}
	if unavailable > 0 {
		if err := sio.Warnf(ctx, "\n⚠️  Failed to check drift for %d stack(s). Check log for more details.", unavailable); err != nil {
			return res, err
		}
	}
	return res, nil
}

// driftStack checks one stack for drift and reports it through io, the span's helper: the body of upstream's loop.
// It returns nil when CloudFormation returned no drift results.
func driftStack(ctx context.Context, io *iohelper.Helper, p *awsauth.Provider, s *cloudassembly.Stack) (*iohost.StackDrift, error) {
	env, err := p.ResolveEnvironment(ctx, s.Environment)
	if err != nil {
		return nil, err
	}
	// K.5-D8: the base credentials for the environment, with no role, as upstream's forEnvironment gives them.
	cfg, _, err := p.ForEnvironment(ctx, env, awsauth.ForReading, nil)
	if err != nil {
		return nil, err
	}
	detection, err := drift.Detect(ctx, cloudformation.NewFromConfig(cfg, awsauth.CloudFormationOptions), io, s.StackName)
	if err != nil {
		return nil, err
	}
	name := cmp.Or(s.DisplayName, s.StackName)
	if !detection.Available {
		return nil, io.Notify(ctx, iohost.ToolkitW4591.Msg(name+": No drift results available", iohost.SingleStack{Stack: s}))
	}
	template, err := cfntemplate.ReadTemplateFile(s.TemplatePath())
	if err != nil {
		return nil, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: "reading the template of stack " + s.DisplayName, Err: err}
	}
	f := drift.Format(s, template, detection.ResourceDrifts)
	d := &iohost.StackDrift{
		StackName:             s.StackName,
		DisplayName:           name,
		Environment:           env,
		NumResourcesWithDrift: f.NumResourcesWithDrift,
		NumResourcesUnchecked: f.NumResourcesUnchecked,
		ResourceDrifts:        detection.ResourceDrifts,
		Formatted:             f.Sections,
	}
	if err := io.Infof(ctx, "%s", f.StackHeader); err != nil {
		return nil, err
	}
	for _, section := range []struct {
		text  string
		debug bool
	}{{f.Sections.Unchanged, true}, {f.Sections.Unchecked, true}, {f.Sections.Modified, false}, {f.Sections.Deleted, false}} {
		if section.text == "" {
			continue
		}
		send := io.Infof
		if section.debug {
			send = io.Debugf
		}
		if err := send(ctx, "%s", section.text); err != nil {
			return nil, err
		}
	}
	if err := io.Notify(ctx, iohost.ToolkitI4590.Msg(f.Summary, iohost.DriftResultPayload{Stack: s, Drift: *d})); err != nil {
		return nil, err
	}
	return d, nil
}
