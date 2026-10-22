// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package validation

import (
	"regexp"
	"slices"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
)

// Format returns the text of the reports, as blocks to be joined by blank lines: upstream's formatValidationReports, without colour.
// Plugins that failed to run come first, then the plugins' preambles, then one block per violating construct, the most severe first.
func Format(reports []cloudassembly.PluginReport) []string {
	var out, preambles []string
	var violations []flatViolation
	for _, r := range reports {
		if err, failed := pluginFailure(r); failed {
			out = append(out, "ERROR "+sanitize(err))
			continue
		}
		if r.Preamble != "" {
			preambles = append(preambles, sanitize(r.PluginName)+": "+sanitize(r.Preamble))
		}
		for _, v := range r.Violations {
			for _, c := range v.ViolatingConstructs {
				violations = append(violations, flatViolation{plugin: r.PluginName, violation: v, construct: c, severity: normalizeSeverity(v)})
			}
		}
	}
	slices.SortStableFunc(violations, func(a, b flatViolation) int {
		return severityOrder(a.severity) - severityOrder(b.severity)
	})
	out = append(out, preambles...)
	for _, v := range violations {
		out = append(out, v.format())
	}
	return out
}

// flatViolation is one violating construct of one violation.
type flatViolation struct {
	plugin    string
	violation cloudassembly.PolicyViolation
	construct cloudassembly.ViolatingConstruct
	severity  string // upper case, or a custom severity's own label
}

func (v flatViolation) format() string {
	var lines []string
	if location := sourceLocation(v.construct.StackTraces); location != "" {
		lines = append(lines, sanitize(location))
	}
	ruleName := v.violation.RuleName
	if !strings.Contains(ruleName, "::") {
		ruleName = v.plugin + "::" + ruleName
	}
	namespace, _, _ := strings.Cut(ruleName, "::")
	lines = append(lines, sanitize(v.severity)+" "+stripAckTag(sanitize(v.violation.Description))+" ("+sanitize(namespace)+")")
	lines = append(lines, "   "+constructInfo(v.construct))
	if v.violation.SuggestedFix != "" {
		lines = append(lines, "   Suggested fix: "+strings.ReplaceAll(sanitize(v.violation.SuggestedFix), "\n", "\n   "))
	}
	ackID := strings.ReplaceAll(sanitize(ruleName), " ", "-")
	if v.suppressible() {
		lines = append(lines, "   Acknowledge with '"+ackID+"'")
	} else {
		lines = append(lines, "   Rule "+sanitize(ackID))
	}
	return strings.Join(lines, "\n")
}

// suppressible reports whether the violation can be acknowledged: fatal violations, and errors converted from annotations, cannot.
func (v flatViolation) suppressible() bool {
	severity := strings.ToLower(v.violation.Severity)
	return severity != cloudassembly.ViolationFatal && !(v.violation.RuleMetadata["cdk:annotation"] != "" && severity == cloudassembly.ViolationError)
}

// constructInfo describes a violating construct: its path and logical ID, or, without a path, its template and logical ID, then its type.
func constructInfo(c cloudassembly.ViolatingConstruct) string {
	var parts []string
	logicalID := ""
	if c.CloudFormationResource != nil {
		logicalID = sanitize(c.CloudFormationResource.LogicalID)
	}
	switch {
	case c.ConstructPath != "" && logicalID != "":
		parts = append(parts, sanitize(c.ConstructPath)+" ("+logicalID+")")
	case c.ConstructPath != "":
		parts = append(parts, sanitize(c.ConstructPath))
	default:
		if c.CloudFormationResource != nil && c.CloudFormationResource.TemplatePath != "" {
			parts = append(parts, sanitize(c.CloudFormationResource.TemplatePath))
		}
		if logicalID != "" {
			parts = append(parts, logicalID)
		}
	}
	if c.ConstructFqn != "" {
		parts = append(parts, sanitize(c.ConstructFqn))
	}
	return strings.Join(parts, " ")
}

// pluginFailure returns the error of a plugin that failed to run: one whose report failed with no violations and an error in its metadata.
func pluginFailure(r cloudassembly.PluginReport) (string, bool) {
	if r.Conclusion == cloudassembly.ConclusionSuccess || len(r.Violations) > 0 || r.Metadata["error"] == "" {
		return "", false
	}
	return r.Metadata["error"], true
}

func normalizeSeverity(v cloudassembly.PolicyViolation) string {
	if v.Severity == cloudassembly.ViolationCustom {
		if v.CustomSeverity != "" {
			return v.CustomSeverity
		}
		return "INFO"
	}
	return strings.ToUpper(v.Severity)
}

func severityOrder(severity string) int {
	switch strings.ToLower(severity) {
	case cloudassembly.ViolationFatal:
		return 0
	case cloudassembly.ViolationError:
		return 1
	case cloudassembly.ViolationWarning:
		return 2
	case cloudassembly.ViolationInfo:
		return 3
	}
	return 4
}

// ackTag is the "[ack: <id>]" aws-cdk-lib puts in a warning annotation's text.
var ackTag = regexp.MustCompile(`\s*\[ack:\s*[^\]]+\]\s*`)

func stripAckTag(description string) string {
	return strings.TrimSpace(ackTag.ReplaceAllString(description, ""))
}

// sourceLocation returns the file and line of the first stack trace that has one, from its first frame outside node_modules and aws-cdk-lib.
// Unlike upstream, a frame without a line, such as the placeholder in a Go app's report, gives no location.
func sourceLocation(traces []string) string {
	for _, trace := range traces {
		frames := strings.Split(trace, "\n")
		frame := frames[0]
		if i := slices.IndexFunc(frames, func(f string) bool {
			return !strings.Contains(f, "node_modules") && !strings.Contains(f, "aws-cdk-lib")
		}); i >= 0 {
			frame = frames[i]
		}
		frame = strings.TrimSpace(frame)
		location := frame
		if m := parenFrame.FindStringSubmatch(frame); m != nil {
			location = m[1]
		} else if m := bareFrame.FindStringSubmatch(frame); m != nil {
			location = m[1]
		}
		file, line, _ := strings.Cut(location, ":")
		if file != "" && line != "" {
			return file + ":" + line
		}
	}
	return ""
}

var (
	parenFrame = regexp.MustCompile(`\((.+)\)$`)
	bareFrame  = regexp.MustCompile(`at\s+(.+)$`)
)

// controlChars are the characters upstream replaces so a report can't rewrite the terminal: C0 controls but tab and newline, DEL, and the 8-bit CSI.
var controlChars = regexp.MustCompile(`[\x00-\x08\x0B-\x1F\x7F\x{9B}]`)

func sanitize(s string) string {
	return controlChars.ReplaceAllString(s, "\uFFFD")
}
