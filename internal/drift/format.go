// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package drift

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// metadataType is the type of the CDK's metadata resource, which drift ignores.
const metadataType = "AWS::CDK::Metadata"

// The markers of upstream's formatter, without their colours.
const (
	markAddition = "[+]"
	markContext  = "[ ]"
	markUpdate   = "[~]"
	markRemoval  = "[-]"
)

// Formatted is a stack's drift as upstream's DriftFormatter formats it, without colour (K.5-D4).
type Formatted struct {
	// NumResourcesWithDrift is the number of records whose status is MODIFIED or DELETED, the CDK's metadata resource's aside.
	NumResourcesWithDrift int

	// NumResourcesUnchecked is the number of the template's resources, the CDK's metadata resource aside, that have no record, or whose record's status is UNKNOWN.
	NumResourcesUnchecked int

	// Sections are the four sections; with no drift, only Unchecked is kept.
	Sections iohost.FormattedDrift

	// StackHeader is "Stack <display name>\n".
	StackHeader string

	// Summary is "No drift detected\n", or how many resources have drifted.
	Summary string
}

// Format formats the drift records of the stack s, whose template is template: upstream's DriftFormatter.formatStackDrift.
func Format(s *cloudassembly.Stack, template *cfntemplate.Object, drifts []types.StackResourceDrift) Formatted {
	f := formatter{drifts: drifts, types: map[string]string{}, paths: logicalIDPaths(s, template)}
	resources, _ := field(template, "Resources").(*cfntemplate.Object)
	for _, id := range keys(resources) {
		r, _ := field(resources, id).(*cfntemplate.Object)
		t, _ := field(r, "Type").(string)
		if t == metadataType {
			continue
		}
		f.ids = append(f.ids, id)
		f.types[id] = t
	}

	sections := f.sections()
	out := Formatted{
		NumResourcesUnchecked: len(f.unchecked()),
		StackHeader:           "Stack " + cmp.Or(s.DisplayName, s.StackName) + "\n",
	}
	for _, d := range drifts {
		if (d.StackResourceDriftStatus == types.StackResourceDriftStatusModified || d.StackResourceDriftStatus == types.StackResourceDriftStatusDeleted) && aws.ToString(d.ResourceType) != metadataType {
			out.NumResourcesWithDrift++
		}
	}
	if out.NumResourcesWithDrift == 0 {
		out.Sections = iohost.FormattedDrift{Unchecked: sections.Unchecked}
		out.Summary = "No drift detected\n"
		return out
	}
	out.Sections = sections
	if out.NumResourcesWithDrift == 1 {
		out.Summary = "\n1 resource has drifted from their expected configuration\n"
	} else {
		out.Summary = fmt.Sprintf("\n%d resources have drifted from their expected configuration\n", out.NumResourcesWithDrift)
	}
	return out
}

// formatter is upstream's DriftFormatter.
type formatter struct {
	drifts []types.StackResourceDrift
	ids    []string          // the template's resources, the metadata resource aside, in the template's order
	types  map[string]string // their types, by logical ID
	paths  map[string]string // construct paths, by logical ID
}

// unchecked returns the logical IDs of the template's resources that have no record, or whose first record's status is UNKNOWN: upstream's getUncheckedResources.
func (f *formatter) unchecked() []string {
	var out []string
	for _, id := range f.ids {
		i := slices.IndexFunc(f.drifts, func(d types.StackResourceDrift) bool { return aws.ToString(d.LogicalResourceId) == id })
		if i < 0 || f.drifts[i].StackResourceDriftStatus == types.StackResourceDriftStatusUnknown {
			out = append(out, id)
		}
	}
	return out
}

// sections writes the four sections, or none when there are no records: upstream's formatStackDriftChanges.
func (f *formatter) sections() iohost.FormattedDrift {
	var out iohost.FormattedDrift
	if len(f.drifts) == 0 {
		return out
	}
	// line writes the line of one resource, or nothing for a record without a logical ID or a type, as upstream skips it.
	line := func(b *strings.Builder, marker string, d types.StackResourceDrift) bool {
		id, t := aws.ToString(d.LogicalResourceId), aws.ToString(d.ResourceType)
		if id == "" || t == "" {
			return false
		}
		fmt.Fprintf(b, "%s %s %s\n", marker, t, f.logicalID(id))
		return true
	}
	matching := func(status types.StackResourceDriftStatus, metadata bool) []types.StackResourceDrift {
		var out []types.StackResourceDrift
		for _, d := range f.drifts {
			if d.StackResourceDriftStatus == status && (metadata || aws.ToString(d.ResourceType) != metadataType) {
				out = append(out, d)
			}
		}
		return out
	}

	if in := matching(types.StackResourceDriftStatusInSync, true); len(in) > 0 {
		var b strings.Builder
		b.WriteString("Resources In Sync\n")
		for _, d := range in {
			line(&b, markContext, d)
		}
		b.WriteString("\n")
		out.Unchanged = b.String()
	}
	if ids := f.unchecked(); len(ids) > 0 {
		var b strings.Builder
		b.WriteString("Unchecked Resources\n")
		for _, id := range ids {
			fmt.Fprintf(&b, "%s %s %s\n", markContext, f.types[id], f.logicalID(id))
		}
		b.WriteString("\n")
		out.Unchecked = b.String()
	}
	if modified := matching(types.StackResourceDriftStatusModified, false); len(modified) > 0 {
		var b strings.Builder
		b.WriteString("Modified Resources\n")
		for _, d := range modified {
			if !line(&b, markUpdate, d) {
				continue
			}
			for i, p := range d.PropertyDifferences {
				if aws.ToString(p.PropertyPath) == "" {
					continue
				}
				b.WriteString(treeDiff(p, i == len(d.PropertyDifferences)-1))
			}
		}
		b.WriteString("\n")
		out.Modified = b.String()
	}
	if deleted := matching(types.StackResourceDriftStatusDeleted, false); len(deleted) > 0 {
		var b strings.Builder
		b.WriteString("Deleted Resources\n")
		for _, d := range deleted {
			line(&b, markRemoval, d)
		}
		b.WriteString("\n")
		out.Deleted = b.String()
	}
	return out
}

// treeDiff writes one property difference as a branch of a tree, the last one when last: upstream's formatTreeDiff.
// The marker follows which value is absent, as upstream's Difference has it, whatever the difference's type: [+] with no expected value, [-] with no actual value, and otherwise [~], followed by both values.
// With both absent, which CloudFormation's API doesn't allow, upstream's Difference throws an AssertionError, and this shows [+]: a notice, of J.2-D8's kind, approved by the owner (#84).
func treeDiff(p types.PropertyDifference, last bool) string {
	branch := "├"
	if last {
		branch = "└"
	}
	marker := markUpdate
	switch {
	case p.ExpectedValue == nil:
		marker = markAddition
	case p.ActualValue == nil:
		marker = markRemoval
	}
	out := fmt.Sprintf(" %s─ %s %s\n", branch, marker, aws.ToString(p.PropertyPath))
	if p.ExpectedValue != nil && p.ActualValue != nil {
		out += fmt.Sprintf("     ├─ %s %s\n", markRemoval, *p.ExpectedValue)
		out += fmt.Sprintf("     └─ %s %s\n", markAddition, *p.ActualValue)
	}
	return out
}

// logicalID returns the logical ID, after its construct path, shortened, when it has one: upstream's formatLogicalId.
// The path loses its leading "/", then, when it has more than one component, its first, and then, when more than one remains, a final Resource or Default.
func (f *formatter) logicalID(id string) string {
	path := f.paths[id]
	if path == "" {
		return id
	}
	path = strings.TrimPrefix(path, "/")
	if parts := strings.Split(path, "/"); len(parts) > 1 {
		parts = parts[1:]
		if last := parts[len(parts)-1]; len(parts) > 1 && (last == "Resource" || last == "Default") {
			parts = parts[:len(parts)-1]
		}
		path = strings.Join(parts, "/")
	}
	return path + " " + id
}

// logicalIDPaths returns the construct paths of the stack's logical IDs: upstream's buildLogicalToPathMap, its toPath.
// A resource's path is its aws:cdk:path metadata in the template; the other logical IDs of the template's sections take the path of the assembly's logical-ID metadata entry that names them, the first one when several do.
func logicalIDPaths(s *cloudassembly.Stack, template *cfntemplate.Object) map[string]string {
	paths := map[string]string{}
	resources, _ := field(template, "Resources").(*cfntemplate.Object)
	for _, id := range keys(resources) {
		r, _ := field(resources, id).(*cfntemplate.Object)
		md, _ := field(r, "Metadata").(*cfntemplate.Object)
		if path, _ := field(md, "aws:cdk:path").(string); path != "" {
			paths[id] = path
		}
	}
	own := map[string]bool{}
	for _, section := range []string{"Resources", "Parameters", "Conditions", "Outputs", "Rules", "Mappings"} {
		o, _ := field(template, section).(*cfntemplate.Object)
		for _, id := range keys(o) {
			own[id] = true
		}
	}
	for path, entries := range s.Metadata.All() {
		for _, e := range entries {
			if e.Type != cloudassembly.MetadataTypeLogicalID {
				continue
			}
			id, err := e.LogicalID()
			if _, ok := paths[id]; err != nil || ok || !own[id] {
				continue
			}
			paths[id] = path
		}
	}
	return paths
}

// field returns o's value for key, or nil when o is nil or has none.
func field(o *cfntemplate.Object, key string) any {
	if o == nil {
		return nil
	}
	v, _ := o.Get(key)
	return v
}

// keys returns o's keys, or none when o is nil.
func keys(o *cfntemplate.Object) []string {
	if o == nil {
		return nil
	}
	return o.Keys()
}
