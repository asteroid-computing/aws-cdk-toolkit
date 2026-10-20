// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"path/filepath"
	"slices"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/validation"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// SynthOptions are the options for [Toolkit.Synth].
// The zero value is upstream's default.
type SynthOptions struct {
	// Stacks selects the stacks to report; the zero value selects every stack, those in nested assemblies included.
	// A Selector with patterns or an expansion must also name its Strategy.
	Stacks cloudassembly.Selector

	// DisableValidateOnSynth checks only the selected stacks' validation findings, not also those of every stack whose ValidateOnSynth is set: upstream's validateStacks false.
	// Upstream documents validateStacks as true by default but treats it as false; the toolkit does what upstream documents, as the CDK CLI does.
	DisableValidateOnSynth bool
}

// ListOptions are the options for [Toolkit.List].
// The zero value is upstream's default.
type ListOptions struct {
	// Stacks selects the stacks to list; the zero value selects every stack, those in nested assemblies included.
	// A Selector with patterns or an expansion must also name its Strategy.
	Stacks cloudassembly.Selector
}

// Synth produces the cloud assembly from src and reports the selected stacks: upstream's synth.
//
// It first checks the assembly's validation report and the stacks' annotations, for the selected stacks and, unless opts.DisableValidateOnSynth is set, every stack whose ValidateOnSynth is set.
// When there are findings, it sends them as CDK_TOOLKIT_E9600, and it fails when they reach [Options.AssemblyFailureAt].
//
// With one stack selected, it sends CDK_TOOLKIT_I1901 with the stack's template; with several, CDK_TOOLKIT_I1902 with their IDs, and a message saying how to see a template.
//
// It returns the assembly, which the caller must close.
// The assembly is also a [Source], for working on the same synthesis with other actions.
// If Synth fails, it closes the assembly itself.
//
// It fails with the errors of src, with those of [cloudassembly.Assembly.SelectStacks] when the selection cannot be made, and with a [cdkerr.Error] of Kind [cdkerr.KindAssembly] and Code "AssemblyError" when the validation findings reach Options.AssemblyFailureAt; that error's SynthesisCode is "AnnotationErrors" or "StrictAnnotationWarnings", and its cause is a [*cloudassembly.StacksError] naming the stacks checked.
func (t *Toolkit) Synth(ctx context.Context, src Source, opts SynthOptions) (*Assembly, error) {
	sv := t.services(iohost.ActionSynth)
	a, err := synthAndMeasure(ctx, sv, src, opts.Stacks)
	if err != nil {
		return nil, err
	}
	if err := t.reportSynth(ctx, sv.io, a, opts); err != nil {
		a.Close()
		return nil, err
	}
	return a, nil
}

// reportSynth checks and reports the stacks Synth selected: upstream's _synth.
func (t *Toolkit) reportSynth(ctx context.Context, io *iohelper.Helper, a *Assembly, opts SynthOptions) error {
	selection, err := selectStacks(a.Assembly, opts.Stacks)
	if err != nil {
		return err
	}
	checked := selection.Stacks
	if !opts.DisableValidateOnSynth {
		checked = append(slices.Clip(checked), a.StacksForValidation()...)
	}
	if err := validation.Check(ctx, io, a.Assembly, checked, t.failAt); err != nil {
		return err
	}
	dir, err := filepath.Abs(a.Dir)
	if err != nil {
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: "resolving the assembly directory", Err: err}
	}
	text := "Successfully synthesized to " + dir
	data := iohost.AssemblyData{AssemblyDirectory: a.Dir, StacksCount: len(selection.Stacks)}
	for _, s := range selection.Stacks {
		data.StackIDs = append(data.StackIDs, s.HierarchicalID())
	}

	if len(selection.Stacks) == 1 {
		stack, err := stackData(selection.Stacks[0])
		if err != nil {
			return err
		}
		return io.Notify(ctx, iohost.ToolkitI1901.Msg(text, iohost.StackAndAssemblyData{AssemblyData: data, Stack: stack}))
	}
	if err := io.Notify(ctx, iohost.ToolkitI1902.Msg(text, data)); err != nil {
		return err
	}
	return io.Infof(ctx, "Supply a stack id (%s) to display its template.", strings.Join(data.StackIDs, ", "))
}

// stackData returns the stack Synth reports in CDK_TOOLKIT_I1901: its obscured template, decoded, as JSON.stringify(template, undefined, 2) writes it, and as upstream's toYAML writes it.
func stackData(s *cloudassembly.Stack) (iohost.StackData, error) {
	obj, err := obscuredTemplate(s)
	if err != nil {
		return iohost.StackData{}, err
	}
	formatErr := func(err error) error {
		return &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: "formatting the template of stack " + s.DisplayName, Err: err}
	}
	stringified, err := cfntemplate.FormatJSON(obj, "  ")
	if err != nil {
		return iohost.StackData{}, formatErr(err)
	}
	yaml, err := cfntemplate.FormatYAML(obj)
	if err != nil {
		return iohost.StackData{}, formatErr(err)
	}
	var template map[string]any
	if err := json.Unmarshal(stringified, &template); err != nil {
		return iohost.StackData{}, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: "decoding " + s.TemplatePath(), Err: err}
	}
	return iohost.StackData{
		StackName:       s.StackName,
		HierarchicalID:  s.HierarchicalID(),
		Template:        template,
		StringifiedJSON: string(stringified),
		StringifiedYAML: string(yaml),
	}, nil
}

// obscuredTemplate reads a stack's template and removes what upstream's obscureTemplate hides from people: the CheckBootstrapVersion rule, and the Rules section when that is its only rule.
// Upstream removes the rule from the template the cloud assembly caches, so later actions on the same assembly see it gone; this reads the file afresh, and changes nothing but its own copy.
func obscuredTemplate(s *cloudassembly.Stack) (*cfntemplate.Object, error) {
	obj, err := cfntemplate.ReadTemplateFile(s.TemplatePath())
	if err != nil {
		return nil, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: "reading the template of stack " + s.DisplayName, Err: err}
	}
	if rules, ok := obj.Get("Rules"); ok {
		if r, ok := rules.(*cfntemplate.Object); ok {
			if _, ok := r.Get("CheckBootstrapVersion"); ok && r.Len() == 1 {
				obj.Delete("Rules")
			} else if ok {
				r.Delete("CheckBootstrapVersion")
			}
		}
	}
	return obj, nil
}

// List produces the cloud assembly from src, and reports and returns the selected stacks with their dependencies: upstream's list.
//
// It sends CDK_TOOLKIT_I2901, whose text is the stacks' display names, one per line.
// It closes the assembly before returning.
//
// It fails with the errors of src, with those of [cloudassembly.Assembly.SelectStacks] when the selection cannot be made, and with a [cdkerr.Error] of Kind [cdkerr.KindAssembly] when the stacks' dependencies form a cycle.
func (t *Toolkit) List(ctx context.Context, src Source, opts ListOptions) ([]iohost.StackDetails, error) {
	sv := t.services(iohost.ActionList)
	a, err := synthAndMeasure(ctx, sv, src, opts.Stacks)
	if err != nil {
		return nil, err
	}
	defer a.Close()
	selection, err := selectStacks(a.Assembly, opts.Stacks)
	if err != nil {
		return nil, err
	}
	stacks := make([]iohost.StackDetails, 0, len(selection.Stacks))
	ids := make([]string, 0, len(selection.Stacks))
	for _, s := range selection.Stacks {
		deps, err := stackDependencies(s, nil)
		if err != nil {
			return nil, err
		}
		stacks = append(stacks, iohost.StackDetails{
			ID:           s.DisplayName,
			Name:         s.StackName,
			Environment:  s.Environment,
			Metadata:     s.Metadata,
			Dependencies: deps,
		})
		ids = append(ids, s.DisplayName)
	}
	if err := sv.io.Notify(ctx, iohost.ToolkitI2901.Msg(strings.Join(ids, "\n"), iohost.StackDetailsPayload{Stacks: stacks})); err != nil {
		return nil, err
	}
	return stacks, nil
}

// stackDependencies returns the stacks s depends on, each with its own, as upstream's withDependencies lists them.
// Asset manifests, whose IDs contain ".assets", are left out, as are other artifacts that aren't stacks.
// path holds the stacks being listed above s, to catch a cycle, which upstream would recurse into without end.
func stackDependencies(s *cloudassembly.Stack, path []*cloudassembly.Stack) ([]iohost.StackDependency, error) {
	if slices.Contains(path, s) {
		var ids []string
		for _, p := range append(path, s) {
			ids = append(ids, p.DisplayName)
		}
		return nil, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: "could not determine ordering between: " + strings.Join(ids, ", ")}
	}
	deps := []iohost.StackDependency{}
	for _, d := range s.Dependencies {
		ds, ok := d.(*cloudassembly.Stack)
		if !ok || strings.Contains(ds.ID, ".assets") {
			continue
		}
		sub, err := stackDependencies(ds, append(path, s))
		if err != nil {
			return nil, err
		}
		deps = append(deps, iohost.StackDependency{ID: ds.DisplayName, Dependencies: sub})
	}
	return deps, nil
}

// selectStacks selects from a with sel, where the zero Selector selects every stack, as upstream's actions default to ALL_STACKS.
func selectStacks(a *cloudassembly.Assembly, sel cloudassembly.Selector) (cloudassembly.Selection, error) {
	return a.SelectStacks(defaultSelector(sel), cloudassembly.SelectOptions{})
}

// defaultSelector returns sel, or a selector of every stack when sel is the zero Selector.
// A selector with patterns or an expansion but no strategy is left for SelectStacks to reject, rather than guessing what was meant.
func defaultSelector(sel cloudassembly.Selector) cloudassembly.Selector {
	if sel.Strategy == "" && len(sel.Patterns) == 0 && sel.Expand == "" && !sel.AllowEmpty {
		return cloudassembly.Selector{Strategy: cloudassembly.StrategyAllStacks}
	}
	return sel
}

// synthAndMeasure produces the assembly from src inside a synthesis span, and counts what it holds: upstream's synthAndMeasure.
// The caller must close the assembly.
func synthAndMeasure(ctx context.Context, sv services, src Source, sel cloudassembly.Selector) (*Assembly, error) {
	span, err := iohelper.Begin(ctx, sv.io, iohelper.SpanSynthAssembly, iohost.StackSelectionDetails{Stacks: defaultSelector(sel)})
	if err != nil {
		return nil, err
	}
	spanned := sv
	spanned.io = span.Helper()
	a, err := src.produce(ctx, spanned)
	if err != nil {
		if _, endErr := span.End(ctx, iohost.Operation{Err: err}); endErr != nil {
			return nil, endErr
		}
		return nil, err
	}

	// upstream's countAssemblyResults
	stacks := a.StacksRecursively()
	span.IncCounter("stacks", len(stacks))
	span.IncCounter("assemblies", countAssemblies(a.Assembly))
	errors, warnings := 0, 0
	for _, s := range stacks {
		for _, m := range s.Messages {
			switch m.Level {
			case cloudassembly.SynthesisMessageError:
				errors++
			case cloudassembly.SynthesisMessageWarning:
				warnings++
			}
		}
	}
	span.IncCounter("errorAnns", errors)
	span.IncCounter("warnings", warnings)
	for _, s := range stacks {
		for _, entries := range s.Metadata.All() {
			for _, e := range entries {
				if e.Type == annotationErrorCodeType {
					span.IncCounter("errorAnn:"+errorCodeData(e.Data), 1)
				}
			}
		}
	}

	if _, err := span.End(ctx, iohost.Operation{}); err != nil {
		a.Close()
		return nil, err
	}
	return a, nil
}

// annotationErrorCodeType is the metadata type aws-cdk-lib gives an error annotation's code.
const annotationErrorCodeType = "aws:cdk:error-code"

// errorCodeData returns an error-code entry's data as upstream's template string would: the string itself, or the JSON of anything else.
func errorCodeData(v jsontext.Value) string {
	var s string
	if err := json.Unmarshal(v, &s); err == nil {
		return s
	}
	return string(v)
}

// countAssemblies returns the number of assemblies in a: itself and every assembly nested in it.
func countAssemblies(a *cloudassembly.Assembly) int {
	n := 1
	for _, nested := range a.NestedAssemblies() {
		n += countAssemblies(nested.Nested)
	}
	return n
}
