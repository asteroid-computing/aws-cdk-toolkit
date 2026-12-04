// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package resourceimport

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// Addition is a resource the synthesized template adds to the deployed one, which an import can bring in: upstream's ImportableResource.
type Addition struct {
	// LogicalID is the resource's logical ID.
	LogicalID string

	// Type is the resource's CloudFormation type.
	Type string

	// Definition is the resource as the synthesized template defines it, with a DeletionPolicy of Retain when it has none, so that a mistaken import deletes nothing later.
	Definition *cfntemplate.Object

	// Name is the resource's construct path, or its logical ID when it has none: upstream's describeResource.
	Name string
}

// Discovery is what [Discover] found: upstream's DiscoverImportableResourcesResult.
type Discovery struct {
	// Additions are the resources the synthesized template adds, in its order.
	Additions []Addition

	// NonAdditions are the names of the resources that changed otherwise, updated or removed, which only a deployment applies.
	NonAdditions []string
}

// Discover compares the deployed template with the synthesized one and returns the additions an import can bring in, and the other changes: upstream's discoverImportableResources, without its warning, which is the caller's.
// The CDKMetadata resource is left out, as upstream leaves it out by its logical ID.
func Discover(deployed, synthesized *cfntemplate.Object) Discovery {
	var out Discovery
	d := cfndiff.FullDiff(deployed, synthesized, cfndiff.Options{})
	resources, _ := field(synthesized, "Resources").(*cfntemplate.Object)
	for id, r := range d.Resources.Changes() {
		if id == "CDKMetadata" {
			continue
		}
		if !r.IsAddition() {
			out.NonAdditions = append(out.NonAdditions, describe(resources, id))
			continue
		}
		def, _ := field(resources, id).(*cfntemplate.Object)
		if def == nil {
			def = &cfntemplate.Object{}
		}
		def = cfntemplate.Clone(def).(*cfntemplate.Object)
		if field(def, "DeletionPolicy") == nil {
			def.Set("DeletionPolicy", "Retain")
		}
		out.Additions = append(out.Additions, Addition{LogicalID: id, Type: r.NewType, Definition: def, Name: describe(resources, id)})
	}
	return out
}

// describe returns the construct path of resource id, from its aws:cdk:path metadata, or id when it has none.
func describe(resources *cfntemplate.Object, id string) string {
	r, _ := field(resources, id).(*cfntemplate.Object)
	m, _ := field(r, "Metadata").(*cfntemplate.Object)
	if path, ok := field(m, "aws:cdk:path").(string); ok && path != "" {
		return path
	}
	return id
}

// field returns o's value for key, or nil when o is nil or has none.
func field(o *cfntemplate.Object, key string) any {
	if o == nil {
		return nil
	}
	v, _ := o.Get(key)
	return v
}

// Plan is the additions an import brings in, each with the properties that identify the resource to import in its place: upstream's ImportMap.
type Plan struct {
	// Resources are the additions to import, in discovery order.
	Resources []Addition

	// Mapping is each one's identifier, by logical ID.
	Mapping map[string]map[string]string
}

// FromMapping chooses the additions mapping names, with their identifiers: upstream's loadResourceIdentifiers.
// It sends "<name>: importing using <identifier>" for each addition mapping names, "<name>: skipping" for each it doesn't, and a warning naming the logical IDs mapping has that aren't additions.
// An identifier's properties are shown sorted by name, since a Go map has no order.
func FromMapping(ctx context.Context, io *iohelper.Helper, additions []Addition, mapping map[string]map[string]string) (Plan, error) {
	plan := Plan{Mapping: map[string]map[string]string{}}
	remaining := maps.Clone(mapping)
	for _, a := range additions {
		ids := remaining[a.LogicalID]
		if ids == nil {
			if err := io.Infof(ctx, "%s: skipping", a.Name); err != nil {
				return Plan{}, err
			}
			continue
		}
		if err := io.Infof(ctx, "%s: importing using %s", a.Name, formatProps(ids, slices.Sorted(maps.Keys(ids)))); err != nil {
			return Plan{}, err
		}
		plan.Resources = append(plan.Resources, a)
		plan.Mapping[a.LogicalID] = maps.Clone(ids)
		delete(remaining, a.LogicalID)
	}
	if len(remaining) > 0 {
		if err := io.Warnf(ctx, "Unrecognized resource identifiers in mapping file: %s", strings.Join(slices.Sorted(maps.Keys(remaining)), ", ")); err != nil {
			return Plan{}, err
		}
	}
	return plan, nil
}

// Ask chooses the additions to import by asking the host for each one's identifier, from the identifier sets of summaries, which GetTemplateSummary returns: upstream's askForResourceIdentifiers.
//
// An addition of a type summaries doesn't list is skipped with a warning.
// For each identifier set whose properties the addition's template gives as literal strings, CDK_TOOLKIT_I3100 asks to import with them, and the first accepted is the identifier; declining every one skips the addition.
// Otherwise CDK_TOOLKIT_I3110 asks for each property of each set in turn, the template's partial value as the default, and an empty answer moves to the next set; an answer is reused as the default of the same property in a later set, and the first set answered in full is the identifier.
// An addition it gets no identifier for is skipped with "Skipping import of <name>".
func Ask(ctx context.Context, io *iohelper.Helper, additions []Addition, summaries []types.ResourceIdentifierSummary) (Plan, error) {
	sets := map[string][][]string{}
	for _, s := range summaries {
		if s.ResourceType != nil && s.ResourceIdentifiers != nil {
			var ps [][]string
			for _, ids := range s.ResourceIdentifiers {
				ps = append(ps, strings.Split(ids, ","))
			}
			sets[aws.ToString(s.ResourceType)] = ps
		}
	}
	plan := Plan{Mapping: map[string]map[string]string{}}
	for _, a := range additions {
		ids, err := ask(ctx, io, a, sets)
		if err != nil {
			return Plan{}, err
		}
		if ids != nil {
			plan.Resources = append(plan.Resources, a)
			plan.Mapping[a.LogicalID] = ids
		}
	}
	return plan, nil
}

// ask returns the identifier of addition a, or nil to skip it: upstream's askForResourceIdentifier.
func ask(ctx context.Context, io *iohelper.Helper, a Addition, sets map[string][][]string) (map[string]string, error) {
	propSets, ok := sets[a.Type]
	if !ok {
		return nil, io.Warnf(ctx, "%s: unsupported resource type %s, skipping import.", a.Name, a.Type)
	}
	// Only literal strings count: an intrinsic can't identify a resource.
	literal := map[string]string{}
	if props, ok := field(a.Definition, "Properties").(*cfntemplate.Object); ok {
		for _, k := range props.Keys() {
			if v, ok := field(props, k).(string); ok {
				literal[k] = v
			}
		}
	}
	satisfied := 0
	for _, set := range propSets {
		if !slices.ContainsFunc(set, func(p string) bool { return literal[p] == "" }) {
			satisfied++
			candidate := map[string]string{}
			for _, p := range set {
				candidate[p] = literal[p]
			}
			shown := formatProps(candidate, set)
			answer, err := io.Request(ctx, iohost.ToolkitI3100.Req(fmt.Sprintf("%s (%s): import with %s", a.Name, a.Type, shown), iohost.ResourceImportRequest{Resource: iohost.ImportCandidate{Type: a.Type, Props: candidate, StringifiedProps: shown}}))
			if err != nil {
				return nil, err
			}
			if yes, _ := answer.(bool); yes {
				return candidate, nil
			}
		}
	}
	// Declining every identifier the template gives means the resource isn't wanted.
	if satisfied > 0 {
		return nil, io.Infof(ctx, "Skipping import of %s", a.Name)
	}
	prefix := fmt.Sprintf("%s (%s)", a.Name, a.Type)
	if len(propSets) > 1 {
		var names []string
		for _, set := range propSets {
			names = append(names, strings.Join(set, "+"))
		}
		if err := io.Infof(ctx, "%s: enter one of %s to import (leave all empty to skip)", prefix, strings.Join(names, ", ")); err != nil {
			return nil, err
		}
	}
	for _, set := range propSets {
		input := map[string]string{}
		for _, p := range set {
			def := literal[p]
			req := iohost.ResourceIdentificationRequest{Resource: iohost.ResourceToIdentify{Name: a.Name, Type: a.Type, IDProp: p}}
			if def == "" {
				req.ResponseDescription = "empty to skip"
			}
			answer, err := io.Request(ctx, iohost.ToolkitI3110.Req(fmt.Sprintf("%s: enter %s", prefix, p), req, def))
			if err != nil {
				return nil, err
			}
			s, _ := answer.(string)
			if s == "" {
				break
			}
			input[p] = s
			literal[p] = s
		}
		if len(input) == len(set) {
			return input, nil
		}
	}
	return nil, io.Infof(ctx, "Skipping import of %s", a.Name)
}

// formatProps writes props as "k=v, k2=v2", in the order keys gives: upstream's fmtdict.
func formatProps(props map[string]string, keys []string) string {
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+props[k])
	}
	return strings.Join(parts, ", ")
}

// ResourcesToImport returns the plan as CloudFormation takes it: upstream's makeResourcesToImport.
func (p Plan) ResourcesToImport() []types.ResourceToImport {
	out := make([]types.ResourceToImport, 0, len(p.Resources))
	for _, a := range p.Resources {
		out = append(out, types.ResourceToImport{LogicalResourceId: aws.String(a.LogicalID), ResourceType: aws.String(a.Type), ResourceIdentifier: maps.Clone(p.Mapping[a.LogicalID])})
	}
	return out
}

// TemplateWithAdditions returns a copy of the deployed template with the plan's additions added, leaving deployed as it was: upstream's currentTemplateWithAdditions.
func (p Plan) TemplateWithAdditions(deployed *cfntemplate.Object) *cfntemplate.Object {
	out := &cfntemplate.Object{}
	if deployed != nil {
		out = cfntemplate.Clone(deployed).(*cfntemplate.Object)
	}
	resources, _ := field(out, "Resources").(*cfntemplate.Object)
	if resources == nil {
		resources = &cfntemplate.Object{}
		out.Set("Resources", resources)
	}
	for _, a := range p.Resources {
		resources.Set(a.LogicalID, cfntemplate.Clone(a.Definition))
	}
	return out
}
