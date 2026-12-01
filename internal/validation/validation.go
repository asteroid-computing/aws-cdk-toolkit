// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package validation enforces a cloud assembly's validation report: the results of the app's policy validation plugins, merged with the stacks' construct annotations (Epic K's K.4).
//
// [Check] is upstream's StackCollection.reportValidationFailuresAndThrow, which the synth, deploy, rollback and asset publishing actions call before they act.
// The report's text is cloud-assembly-api's ValidationReportFormatter, which upstream's toolkit uses, with two differences:
//
//   - it has no colour, underlining or bold, because the toolkit's messages carry none;
//   - paths are left as the report has them, where upstream makes them relative to the process's working directory, which the library doesn't read.
//
// As upstream, a stack-trace frame without a file and line, such as the jsii placeholder "...jsii runtime, node internals..." in a Go app's report, isn't shown as a source location.
// The stack traces of annotations are rendered as upstream's JustMyCode, with the library's frames collapsed.
//
// It also differs where upstream's code is wrong, or can't apply to a Go process:
//
//   - a malformed rule ID, such as one with a second "::" or unbalanced brackets, is split at its first "::", where upstream fails the action with a plain error;
//   - a stack-trace frame without parentheses, "<file>:<line>:<col>", is a frame of that file, where upstream mangles it;
//   - the hint for a trace without user code names Node's default stack trace limit, 10, since a Go process has no Error.stackTraceLimit to name.
//
// A stack checked twice, because it is both selected and marked validateOnSynth, is checked once, where upstream reports its annotations twice.
package validation

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"regexp"
	"slices"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// FailAt is the least severe kind of finding that fails an action: upstream's MinimumSeverity.
type FailAt string

// The failure levels.
const (
	// FailAtError fails on a report whose conclusion is a failure, such as an error annotation.
	FailAtError FailAt = "error"

	// FailAtWarning also fails on any violation of severity warning: the CLI's --strict.
	FailAtWarning FailAt = "warn"

	// FailAtNone never fails: the CLI's --ignore-errors.
	FailAtNone FailAt = "none"
)

// constructAnnotations is the name of the plugin report that holds construct annotations, which aws-cdk-lib also uses when it writes them into the report itself.
const constructAnnotations = "Construct Annotations"

// Check reads the validation report of a for stacks, and fails when its findings reach failAt: upstream's StackCollection.reportValidationFailuresAndThrow.
// When there are findings, it first sends them as CDK_TOOLKIT_E9600.
//
// It fails with a [cdkerr.Error] of Kind [cdkerr.KindAssembly] and Code "AssemblyError", whose SynthesisCode is "AnnotationErrors" or "StrictAnnotationWarnings" and whose cause is a [*cloudassembly.StacksError] naming the stacks checked, and with the errors of [cloudassembly.Assembly.ValidationReport].
func Check(ctx context.Context, io *iohelper.Helper, a *cloudassembly.Assembly, stacks []*cloudassembly.Stack, failAt FailAt) error {
	stacks = unique(stacks)
	reports, err := Report(a, stacks)
	if err != nil || len(reports) == 0 {
		return err
	}
	conclusion := Conclusion(reports)
	text := strings.Join(Format(reports), "\n\n")
	if err := io.Notify(ctx, iohost.ToolkitE9600.Msg(text, iohost.ValidateResult{Conclusion: conclusion, PluginReports: reports})); err != nil {
		return err
	}

	fail := func(msg, code string) error {
		return &cdkerr.Error{Kind: cdkerr.KindAssembly, Code: "AssemblyError", Msg: msg, Err: &cloudassembly.StacksError{Stacks: stacks}, SynthesisCode: code}
	}
	switch failAt {
	case FailAtError:
		if conclusion == cloudassembly.ConclusionFailure {
			return fail("synthesis finished with errors", "AnnotationErrors")
		}
	case FailAtWarning:
		if conclusion == cloudassembly.ConclusionFailure || hasWarnings(reports) {
			return fail("synthesis finished with warnings (--strict mode)", "StrictAnnotationWarnings")
		}
	}
	return nil
}

// Report returns the plugin reports for stacks: cloud-assembly-api's loadUnifiedValidationReport.
// They are the app's own report, filtered to stacks, and, unless the app's report already holds them, the stacks' annotations as a report of their own, when there are any.
func Report(a *cloudassembly.Assembly, stacks []*cloudassembly.Stack) ([]cloudassembly.PluginReport, error) {
	var reports []cloudassembly.PluginReport
	report, ok, err := a.ValidationReport()
	if err != nil {
		return nil, err
	}
	if ok {
		ids := make([]string, len(stacks))
		for i, s := range stacks {
			ids[i] = s.HierarchicalID()
		}
		for _, r := range report.PluginReports {
			reports = append(reports, filterReport(r, ids))
		}
	}
	if !slices.ContainsFunc(reports, func(r cloudassembly.PluginReport) bool { return r.PluginName == constructAnnotations }) {
		if ann := annotationReport(stacks); len(ann.Violations) > 0 || ann.Conclusion == cloudassembly.ConclusionFailure {
			reports = append(reports, ann)
		}
	}
	return reports, nil
}

// Conclusion returns [cloudassembly.ConclusionFailure] if any report failed, and [cloudassembly.ConclusionSuccess] otherwise: upstream's combineConclusions.
func Conclusion(reports []cloudassembly.PluginReport) string {
	if slices.ContainsFunc(reports, func(r cloudassembly.PluginReport) bool { return r.Conclusion == cloudassembly.ConclusionFailure }) {
		return cloudassembly.ConclusionFailure
	}
	return cloudassembly.ConclusionSuccess
}

func hasWarnings(reports []cloudassembly.PluginReport) bool {
	for _, r := range reports {
		for _, v := range r.Violations {
			if v.Severity == cloudassembly.ViolationWarning {
				return true
			}
		}
	}
	return false
}

// filterReport keeps the violating constructs in one of the stacks with the given hierarchical IDs, and those without a path, which can't be placed.
// A violation left with no constructs is dropped, unless it had none to begin with, and a report left with no violations is a success.
func filterReport(r cloudassembly.PluginReport, stackIDs []string) cloudassembly.PluginReport {
	matches := func(c cloudassembly.ViolatingConstruct) bool {
		return c.ConstructPath == "" || slices.ContainsFunc(stackIDs, func(id string) bool {
			return c.ConstructPath == id || strings.HasPrefix(c.ConstructPath, id+"/")
		})
	}
	violations := []cloudassembly.PolicyViolation{}
	for _, v := range r.Violations {
		had := len(v.ViolatingConstructs)
		var kept []cloudassembly.ViolatingConstruct
		for _, c := range v.ViolatingConstructs {
			if matches(c) {
				kept = append(kept, c)
			}
		}
		if len(kept) > 0 || had == 0 {
			v.ViolatingConstructs = kept
			if v.ViolatingConstructs == nil {
				v.ViolatingConstructs = []cloudassembly.ViolatingConstruct{}
			}
			violations = append(violations, v)
		}
	}
	r.Violations = violations
	if len(violations) == 0 {
		r.Conclusion = cloudassembly.ConclusionSuccess
	}
	return r
}

// annotationReport turns the stacks' annotations into a plugin report, grouping them by rule, severity and message: cloud-assembly-api's pluginReportFromAnnotations.
// Each construct carries the annotation's stack trace rendered by [renderJustMyCode], or no trace when the annotation has none.
func annotationReport(stacks []*cloudassembly.Stack) cloudassembly.PluginReport {
	var keys []string
	byKey := map[string]*cloudassembly.PolicyViolation{}
	for _, s := range stacks {
		for _, m := range s.Messages {
			severity := map[cloudassembly.SynthesisMessageLevel]string{
				cloudassembly.SynthesisMessageWarning: cloudassembly.ViolationWarning,
				cloudassembly.SynthesisMessageError:   cloudassembly.ViolationError,
				cloudassembly.SynthesisMessageInfo:    cloudassembly.ViolationInfo,
			}[m.Level]
			message, ruleName, named := splitDescriptionAndID(dataString(m.Entry.Data))
			key := severity + "|" + message
			if named {
				key = ruleName + "|" + key
			} else {
				key = "\x00|" + key
			}
			v, ok := byKey[key]
			if !ok {
				if !named {
					ruleName = severity + "-annotation"
				}
				v = &cloudassembly.PolicyViolation{
					RuleName:            ruleName,
					Description:         message,
					Severity:            severity,
					RuleMetadata:        map[string]string{"cdk:annotation": "true"},
					ViolatingConstructs: []cloudassembly.ViolatingConstruct{},
				}
				byKey[key] = v
				keys = append(keys, key)
			}
			// The constructs library records the trace, so its library frames haven't been collapsed yet.
			traces := []string{}
			if m.Entry.Trace != nil {
				traces = []string{strings.Join(renderJustMyCode(m.Entry.Trace), "\n")}
			}
			v.ViolatingConstructs = append(v.ViolatingConstructs, cloudassembly.ViolatingConstruct{ConstructPath: strings.TrimPrefix(m.ID, "/"), StackTraces: traces})
		}
	}
	r := cloudassembly.PluginReport{PluginName: constructAnnotations, Conclusion: cloudassembly.ConclusionSuccess, Violations: []cloudassembly.PolicyViolation{}}
	for _, k := range keys {
		r.Violations = append(r.Violations, *byKey[k])
		if byKey[k].Severity == cloudassembly.ViolationError {
			r.Conclusion = cloudassembly.ConclusionFailure
		}
	}
	return r
}

var (
	// ackPattern finds the ID in a warning annotation, which aws-cdk-lib writes as "[ack: <id>]".
	ackPattern = regexp.MustCompile(`\[ack: ([^\]]+)\]`)

	// idPattern finds the ID at the end of an error annotation, which aws-cdk-lib writes as "(<namespace>::<id>)".
	idPattern = regexp.MustCompile(`\(([^()]+::[^()]+)\)$`)
)

// splitDescriptionAndID separates an annotation's rule ID from the rest of its text, and reports whether it had one.
// A warning's ID has each "::" turned into "_", since "::" separates a rule ID's namespace from its name, except in the "Annotation::" prefix aws-cdk-lib's Validations.addWarning puts on it.
func splitDescriptionAndID(message string) (string, string, bool) {
	if m := ackPattern.FindStringSubmatchIndex(message); m != nil {
		id := message[m[2]:m[3]]
		prefix := ""
		if strings.HasPrefix(id, annotationIDPrefix) {
			prefix = annotationIDPrefix
		}
		return strings.TrimSpace(message[:m[0]] + message[m[1]:]), prefix + strings.ReplaceAll(id[len(prefix):], "::", "_"), true
	}
	if m := idPattern.FindStringSubmatchIndex(message); m != nil {
		return strings.TrimSpace(message[:m[0]] + message[m[1]:]), message[m[2]:m[3]], true
	}
	return message, "", false
}

// annotationIDPrefix begins the ID of a warning added with aws-cdk-lib's Validations.addWarning.
const annotationIDPrefix = "Annotation::"

// dataString returns an annotation's data: the string itself, or the compact JSON of anything else, which aws-cdk-lib never writes and upstream's String would turn into JavaScript's own rendering.
func dataString(v jsontext.Value) string {
	var s string
	if err := json.Unmarshal(v, &s); err == nil {
		return s
	}
	v = v.Clone()
	_ = v.Compact() // it cannot fail: the data was decoded from the manifest
	return string(v)
}

// unique returns stacks without repeats, in order.
func unique(stacks []*cloudassembly.Stack) []*cloudassembly.Stack {
	var out []*cloudassembly.Stack
	for _, s := range stacks {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}
