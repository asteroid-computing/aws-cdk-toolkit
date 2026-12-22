// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

import (
	"io"
	"strings"
)

// TypedMapping is a resource that moved to another stack or was renamed, as a refactor maps it: upstream's TypedMapping.
type TypedMapping struct {
	// Type is the resource's type, or "Unknown" when its template gives none.
	Type string

	// SourcePath is the construct path of the deployed resource, or "<stack name>.<logical ID>" when its template gives none.
	SourcePath string

	// DestinationPath is the construct path of the resource in the app, or "<stack name>.<logical ID>" when its template gives none.
	DestinationPath string
}

// AmbiguousMove is a set of identical resources whose moves can't be told apart, by construct path: upstream's pair of path lists.
type AmbiguousMove struct {
	// Removed are the paths of the deployed resources, each of which moved to one of Added.
	Removed []string

	// Added are the paths of the resources in the app.
	Added []string
}

// FormatEnvironmentHeader writes the title of an environment's part of a refactor to w, and a blank line, as upstream's formatEnvironmentSectionHeader does without colour.
// env is the environment as text, such as "aws://123456789012/us-east-1".
func FormatEnvironmentHeader(w io.Writer, env string) error {
	f := &formatter{w: w}
	f.sectionHeader(env + "\n")
	return f.err
}

// FormatTypedMappings writes a table of the resources that moved or were renamed to w, with their type and their construct paths before and after, as upstream's formatTypedMappings does without colour.
// It writes nothing for no mappings.
func FormatTypedMappings(w io.Writer, mappings []TypedMapping) error {
	if len(mappings) == 0 {
		return nil
	}
	rows := [][]string{{"Resource Type", "Old Construct Path", "New Construct Path"}}
	for _, m := range mappings {
		rows = append(rows, []string{m.Type, m.SourcePath, m.DestinationPath})
	}
	f := &formatter{w: w}
	f.print("The following resources were moved or renamed:")
	f.print(formatTable(rows, false))
	f.print(" ")
	return f.err
}

// FormatAmbiguousMappings writes a table for each ambiguous move to w, its deployed resources marked "-" and those of the app "+", and then how to settle them, as upstream's formatAmbiguousMappings does without colour.
func FormatAmbiguousMappings(w io.Writer, moves []AmbiguousMove) error {
	tables := make([]string, len(moves))
	for i, m := range moves {
		tables[i] = formatTable([][]string{{"", "Resource"}, {"-", strings.Join(m.Removed, "\n")}, {"+", strings.Join(m.Added, "\n")}}, false)
	}
	f := &formatter{w: w}
	f.print("Detected ambiguities:")
	f.print(strings.Join(tables, "\n\n"))
	f.print(" ")
	f.print("Please provide an override file to resolve these ambiguous mappings.")
	f.print(" ")
	return f.err
}
