// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package validation

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
)

// Format returns the text of the reports, as blocks to be joined by blank lines: upstream's ValidationReportFormatter.formatReports, without colour.
// Plugins that failed to run come first, then one block per violating construct, the most severe first.
func Format(reports []cloudassembly.PluginReport) []string {
	var out []string
	var violations []flatViolation
	for _, r := range reports {
		if err, failed := pluginFailure(r); failed {
			out = append(out, "ERROR "+sanitize(err))
			continue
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

// maxLocations is the number of source locations a violating construct shows.
const maxLocations = 5

func (v flatViolation) format() string {
	var lines []string
	locations := sourceLocations(v.construct.StackTraces)
	for i, location := range locations[:min(len(locations), maxLocations)] {
		if i > 0 {
			location = "or " + location
		}
		lines = append(lines, sanitize(location))
	}
	if len(locations) > maxLocations {
		lines = append(lines, fmt.Sprintf("(and %d more...)", len(locations)-maxLocations))
	}

	id := parseRuleIDLeniently(v.violation.RuleName)
	label := v.plugin
	if id.hasNamespace {
		label = pluginNameFromNamespace(id.namespace)
	}
	lines = append(lines, sanitize(v.severity)+" "+stripAckTag(sanitize(v.violation.Description))+" ("+sanitize(label)+")")
	lines = append(lines, "   "+constructInfo(v.construct))
	if v.violation.SuggestedFix != "" {
		lines = append(lines, "   Suggested fix: "+strings.ReplaceAll(sanitize(v.violation.SuggestedFix), "\n", "\n   "))
	}
	ackID := sanitize(id.normalize(namespaceFromPluginName(v.plugin)))
	if v.suppressible() {
		lines = append(lines, "   Acknowledge with '"+ackID+"'")
	} else {
		lines = append(lines, "   Rule "+ackID)
	}
	return strings.Join(lines, "\n")
}

// suppressible reports whether the violation can be acknowledged: fatal violations, and errors converted from annotations, cannot: upstream's isSuppressibleViolation.
// As upstream, it reads the severity shown, so a custom violation's label counts.
func (v flatViolation) suppressible() bool {
	severity := strings.ToLower(v.severity)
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

// sourceLocations returns the file and line of each stack trace's first call frame, without repeats: upstream's ValidationReportFormatter.sourceLocations.
// A frame without a file and line gives none, such as the placeholder of the jsii runtime in a Go app's report.
func sourceLocations(traces []string) []string {
	var out []string
	for _, trace := range traces {
		frame, ok := firstUserFrame(trace)
		if !ok || frame.fileName == "" {
			continue
		}
		if location := frame.fileName + ":" + frame.sourceLocation; !slices.Contains(out, location) {
			out = append(out, location)
		}
	}
	return out
}

// controlChars are the characters upstream replaces so a report can't rewrite the terminal: C0 controls but tab and newline, DEL, and the 8-bit CSI.
var controlChars = regexp.MustCompile(`[\x00-\x08\x0B-\x1F\x7F\x{9B}]`)

func sanitize(s string) string {
	return controlChars.ReplaceAllString(s, "\uFFFD")
}
