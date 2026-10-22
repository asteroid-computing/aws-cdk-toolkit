// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cloudassembly

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// ValidationReportFile is the name of the file, in an assembly's directory, where a CDK app writes the results of its policy validation plugins.
const ValidationReportFile = "validation-report.json"

// ValidationReport is the results of an app's policy validation plugins: the schema's PolicyValidationReportJson.
type ValidationReport struct {
	// Version is the report's schema version, the cloud assembly schema's.
	Version string `json:"version"`

	// Title is the report's title, if it has one.
	Title string `json:"title,omitzero"`

	// PluginReports are the reports of the plugins.
	PluginReports []PluginReport `json:"pluginReports"`
}

// The conclusions of a plugin report.
const (
	ConclusionSuccess = "success"
	ConclusionFailure = "failure"
)

// PluginReport is one plugin's report: the schema's PluginReportJson.
type PluginReport struct {
	// PluginName names the plugin.
	PluginName string `json:"pluginName"`

	// PluginVersion is the plugin's version, if it reported one.
	PluginVersion string `json:"pluginVersion,omitzero"`

	// Conclusion is [ConclusionSuccess] or [ConclusionFailure].
	Conclusion string `json:"conclusion"`

	// Metadata is whatever else the plugin reported; "error" holds the error of a plugin that failed to run.
	Metadata map[string]string `json:"metadata,omitzero"`

	// Preamble is text the plugin puts before its violations.
	Preamble string `json:"preamble,omitzero"`

	// Violations are the rules the app broke.
	Violations []PolicyViolation `json:"violations"`

	// SuppressedViolations are the violations the app acknowledged.
	SuppressedViolations []SuppressedViolation `json:"suppressedViolations,omitzero"`
}

// The severities of a policy violation.
const (
	ViolationFatal   = "fatal"
	ViolationError   = "error"
	ViolationWarning = "warning"
	ViolationInfo    = "info"
	ViolationCustom  = "custom"
)

// PolicyViolation is one rule the app broke: the schema's PolicyViolationJson.
type PolicyViolation struct {
	// RuleName names the rule.
	RuleName string `json:"ruleName"`

	// Description says what is wrong.
	Description string `json:"description"`

	// SuggestedFix says how to fix it.
	SuggestedFix string `json:"suggestedFix,omitzero"`

	// Severity is one of the Violation constants.
	Severity string `json:"severity"`

	// CustomSeverity is the plugin's own label for a [ViolationCustom] violation.
	CustomSeverity string `json:"customSeverity,omitzero"`

	// RuleMetadata is whatever else the plugin says about the rule.
	RuleMetadata map[string]string `json:"ruleMetadata,omitzero"`

	// ViolatingConstructs are the constructs that break the rule.
	ViolatingConstructs []ViolatingConstruct `json:"violatingConstructs"`
}

// SuppressedViolation is a violation the app acknowledged: the schema's SuppressedViolationJson.
type SuppressedViolation struct {
	PolicyViolation

	// AcknowledgedID is the ID it was acknowledged with.
	AcknowledgedID string `json:"acknowledgedId"`

	// Reason says why.
	Reason string `json:"reason,omitzero"`

	// AcknowledgedAt is the path of the construct the acknowledgement is on.
	AcknowledgedAt string `json:"acknowledgedAt,omitzero"`

	// AcknowledgedStackTrace is where the acknowledgement was made.
	AcknowledgedStackTrace string `json:"acknowledgedStackTrace,omitzero"`
}

// ViolatingConstruct is a construct that breaks a rule: the schema's ViolatingConstructJson.
type ViolatingConstruct struct {
	// ConstructPath is the construct's path, such as "MyStack/MyBucket/Resource"; it may be empty.
	ConstructPath string `json:"constructPath"`

	// ConstructFqn is the construct's fully qualified type name.
	ConstructFqn string `json:"constructFqn,omitzero"`

	// LibraryVersion is the version of the construct's library.
	LibraryVersion string `json:"libraryVersion,omitzero"`

	// CloudFormationResource is the resource the construct made, if any.
	CloudFormationResource *CloudFormationResource `json:"cloudFormationResource,omitzero"`

	// StackTraces are where the construct was made.
	StackTraces []string `json:"stackTraces,omitzero"`
}

// CloudFormationResource locates a resource in a template: the schema's CloudFormationResourceJson.
type CloudFormationResource struct {
	// TemplatePath is the template's path.
	TemplatePath string `json:"templatePath"`

	// LogicalID is the resource's logical ID.
	LogicalID string `json:"logicalId"`

	// PropertyPaths are the paths of the properties that break the rule.
	PropertyPaths []string `json:"propertyPaths,omitzero"`
}

// ValidationReport reads the assembly's validation report, and reports whether it has one: upstream's Manifest.loadValidationReport.
//
// As upstream, it checks only the report's version: unknown members are ignored.
// It returns a [cdkerr.Error] of Kind [cdkerr.KindAssembly] when the report cannot be read or decoded, when its version is missing, invalid or newer than [SchemaVersion] reads, or when it has no plugin reports.
func (a *Assembly) ValidationReport() (ValidationReport, bool, error) {
	path := filepath.Join(a.Dir, ValidationReportFile)
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return ValidationReport{}, false, nil
	}
	if err != nil {
		return ValidationReport{}, false, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: "reading the validation report", Err: err}
	}
	var r struct {
		ValidationReport
		PluginReports *[]PluginReport `json:"pluginReports"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return ValidationReport{}, false, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: "decoding " + path, Err: err}
	}
	supported, err := majorVersion(SchemaVersion)
	if err != nil {
		panic(err) // a constant
	}
	actual, err := majorVersion(r.Version)
	if err != nil {
		return ValidationReport{}, false, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: "reading the validation report's version", Err: err}
	}
	if actual > supported {
		return ValidationReport{}, false, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: fmt.Sprintf("validation report schema version mismatch: maximum schema version supported is %d.x.x, but found %s", supported, r.Version)}
	}
	if r.PluginReports == nil {
		return ValidationReport{}, false, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: path + " has no pluginReports"}
	}
	report := r.ValidationReport
	report.PluginReports = *r.PluginReports
	return report, true, nil
}

// StacksError names the stacks a failure is about, such as those whose annotations failed synthesis: what upstream's AssemblyError carries as its stacks.
// The toolkit wraps it as the cause of the [cdkerr.Error] it returns; reach it with [errors.As].
type StacksError struct {
	Stacks []*Stack
}

// Error names the stacks.
func (e *StacksError) Error() string {
	ids := make([]string, len(e.Stacks))
	for i, s := range e.Stacks {
		ids[i] = s.HierarchicalID()
	}
	if len(ids) == 1 {
		return "in stack " + ids[0]
	}
	return "in stacks " + strings.Join(ids, ", ")
}
