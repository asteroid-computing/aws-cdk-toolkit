// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

import (
	"cmp"
	"net/url"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/spec"
)

// unknownResourceType is the type the overlay gives a resource whose change doesn't say: upstream's UNKNOWN_RESOURCE_TYPE.
const unknownResourceType = "UNKNOWN_RESOURCE_TYPE"

// The replacement modes the overlay reads from a change set's details: upstream's ReplacementModes.
// A detail can give any other value CloudFormation sends, which the overlay passes through, and the empty mode is upstream's undefined one.
const (
	modeAlways        = "Always"
	modeNever         = "Never"
	modeConditionally = "Conditionally"
)

// overlay merges a described change set into a template diff: upstream's TemplateAndChangeSetDiffMerger (J.3-D2).
type overlay struct {
	changes []types.Change

	// resources holds what the overlay reads of each resource's change, by logical ID; a later change for the same ID replaces an earlier one.
	resources map[string]changeSetResource
}

// changeSetResource is what the overlay reads of a resource's change: upstream's ChangeSetResource, without resourceWasReplaced, which nothing reads.
type changeSetResource struct {
	// resourceType is the change's resource type, and unknownResourceType when the change doesn't say.
	resourceType string

	// modes holds each property's replacement mode, a string, by property name, in JavaScript's key order, as upstream's object does; nil is upstream's undefined map.
	modes *Object
}

// mode returns the named property's replacement mode, and the empty string, upstream's undefined, when the change set doesn't name it.
func (r changeSetResource) mode(name string) string {
	if r.modes == nil {
		return ""
	}
	m, _ := r.modes.Get(name)
	s, _ := m.(string)
	return s
}

// newOverlay reads a described change set: for each change with a logical ID, the resource type and each property's replacement mode, from the details whose target is a named property.
//
// When several details name one property, the last decides its mode, as upstream's do (J.3-D4).
// CloudFormation does send several: upstream's captured description has two for one property, Dynamic then Static, so the same change set would read as a conditional replacement in the other order.
// Taking the strongest mode instead is a change to this loop alone.
func newOverlay(cs *cloudformation.DescribeChangeSetOutput) *overlay {
	o := &overlay{changes: cs.Changes, resources: map[string]changeSetResource{}}
	for _, c := range cs.Changes {
		rc := c.ResourceChange
		if rc == nil || rc.LogicalResourceId == nil {
			continue
		}
		modes := &Object{}
		for _, d := range rc.Details {
			if d.Target != nil && d.Target.Attribute == types.ResourceAttributeProperties && aws.ToString(d.Target.Name) != "" {
				modes.Set(*d.Target.Name, replacementMode(d))
			}
		}
		o.resources[*rc.LogicalResourceId] = changeSetResource{resourceType: changeResourceType(rc), modes: modes}
	}
	return o
}

// changeResourceType returns a change's resource type, and unknownResourceType when it has none, as upstream's ?? does.
func changeResourceType(rc *types.ResourceChange) string {
	if rc.ResourceType == nil {
		return unknownResourceType
	}
	return *rc.ResourceType
}

// replacementMode returns what changing a detail's property does to its resource: upstream's determineChangeSetReplacementMode.
// Without RequiresRecreation, it may replace it; Always with a Static evaluation replaces it, and with a Dynamic one may; any other value is the mode as it is.
func replacementMode(d types.ResourceChangeDetail) string {
	if d.Target == nil || d.Target.RequiresRecreation == "" {
		return modeConditionally
	}
	if d.Target.RequiresRecreation == types.RequiresRecreationAlways {
		switch d.Evaluation {
		case types.EvaluationTypeStatic:
			return modeAlways
		case types.EvaluationTypeDynamic:
			return modeConditionally
		}
	}
	return string(d.Target.RequiresRecreation)
}

// modeImpact returns the impact of a replacement mode, and false for any mode but the three: upstream's changeImpactForReplacementMode.
func modeImpact(mode string) (ResourceImpact, bool) {
	switch mode {
	case modeAlways:
		return WillReplace, true
	case modeNever:
		return WillUpdate, true
	case modeConditionally:
		return MayReplace, true
	}
	return "", false
}

// apply overlays the change set on d, in upstream's order: it captures the resources the template diff found changed; refines each changed resource's impacts and adds the properties only the change set knows, removals first, then additions, then updates; adds the resources only the change set knows; and marks imports.
func (o *overlay) apply(d *TemplateDiff) {
	changed := map[string]bool{}
	for id := range d.Resources.Changes() {
		changed[id] = true
	}
	for id, r := range d.Resources.Ordered() {
		o.refineImpacts(id, r)
		o.addProperties(id, r)
	}
	o.addResources(d.Resources, changed)
	o.markImports(d.Resources)
}

// skipsSAM reports whether the overlay leaves a resource as the template diff found it: when its type changed, or its type contains AWS::Serverless, since CloudFormation applies the SAM transform before it creates the change set, which then describes the transformed resources (J.3-D7).
func skipsSAM(r *ResourceDifference) bool {
	return r.TypeChanged() || strings.Contains(cmp.Or(r.OldType, r.NewType), "AWS::Serverless")
}

// changedNames returns the names of a collection's changed differences, taken before the overlay changes any.
// Upstream visits them sorted, which changes nothing here, since each is refined on its own.
func changedNames(c *Collection[*Difference]) []string {
	var names []string
	for name := range c.Changes() {
		names = append(names, name)
	}
	return names
}

// refineImpacts replaces the impacts the template diff gave a resource's changed properties with those the change set gives, and hides its Metadata change, if it has one, by clearing its Different: upstream's overrideDiffResourceChangeImpactWithChangeSetChangeImpact.
//
// A property the change set hides (see hides) has no impact and isn't different.
// Any other property the change set names takes its mode's impact, or keeps the template's for a mode other than the three, and one it doesn't name is kept, because a static difference is a real change that a change set can fail to report.
func (o *overlay) refineImpacts(id string, r *ResourceDifference) {
	if skipsSAM(r) {
		return
	}
	for _, name := range changedNames(r.Properties) {
		p, _ := r.Properties.Get(name)
		if o.hides(id, name, p) {
			p.Impact = NoChange
			p.Different = false
		} else if impact, ok := modeImpact(o.resources[id].mode(name)); ok {
			p.Impact = impact
		}
	}
	// A Metadata change is hidden, keeping its old and new values, whether Metadata was added, changed or removed (J.3-D3).
	if m, ok := r.Other.Get("Metadata"); ok {
		m.Different = false
	}
}

// hides reports whether the change set hides a resource's changed property: when it doesn't name the property, because it doesn't have the resource or lists it without the property, and either value is resolved at deploy time, since such a textual difference may resolve to what is already deployed: upstream's hidesPropertyDifference.
// Upstream tells a resource the change set doesn't have from one it lists without the property, and treats them alike; here a resource the change set doesn't have names no property.
//
// This relies on the change set listing every change, which a description with property values doesn't always do (see [PropertiesHiddenByChangeSet]).
func (o *overlay) hides(id, name string, p *Difference) bool {
	return o.resources[id].mode(name) == "" && (containsDeployTimeValue(p.Old) || containsDeployTimeValue(p.New))
}

// hiddenPropertyNames returns the names of a resource's changed properties that refineImpacts would hide, in JavaScript's key order, and none for a resource it leaves as the template diff found it: upstream's hiddenPropertyNames.
func (o *overlay) hiddenPropertyNames(id string, r *ResourceDifference) []string {
	if skipsSAM(r) {
		return nil
	}
	var names []string
	for name, p := range r.Properties.Changes() {
		if o.hides(id, name, p) {
			names = append(names, name)
		}
	}
	return names
}

// containsDeployTimeValue reports whether v holds a value CloudFormation resolves at deploy time, at any depth: a string containing a dynamic reference, "{{resolve:", or an object with a member named Ref or starting with "Fn::".
func containsDeployTimeValue(v any) bool {
	switch v := v.(type) {
	case string:
		return strings.Contains(v, "{{resolve:")
	case []any:
		return slices.ContainsFunc(v, containsDeployTimeValue)
	case *Object:
		for _, k := range v.Keys() {
			if k == "Ref" || strings.HasPrefix(k, "Fn::") {
				return true
			}
			if e, _ := v.Get(k); containsDeployTimeValue(e) {
				return true
			}
		}
	}
	return false
}

// addProperties adds to a resource the properties the change set names that the template diff didn't find changed, each forced different, with its mode's impact: upstream's addChangeSetPropertiesNotInTemplateDiff.
// A property whose mode is none of the three isn't added.
// An unchanged difference for the property is replaced in place.
func (o *overlay) addProperties(id string, r *ResourceDifference) {
	if skipsSAM(r) {
		return
	}
	// A resource the change set doesn't have has no modes, like one whose modes upstream leaves undefined.
	res := o.resources[id]
	if res.modes == nil {
		return
	}
	rc := o.findResourceChange(id)
	for _, name := range res.modes.Keys() {
		if p, ok := r.Properties.Get(name); ok && p.Different {
			continue
		}
		impact, ok := modeImpact(res.mode(name))
		if !ok {
			continue
		}
		old, new := changeSetPropertyValues(rc, name)
		r.Properties.Set(name, &Difference{Old: old, New: new, HasOld: true, HasNew: true, Different: true, Impact: impact})
	}
}

// findResourceChange returns the first change for the logical ID, or nil.
// The first, where the modes come from the last: upstream's findResourceChange and its resources map differ so.
func (o *overlay) findResourceChange(id string) *types.ResourceChange {
	for _, c := range o.changes {
		if rc := c.ResourceChange; rc != nil && rc.LogicalResourceId != nil && *rc.LogicalResourceId == id {
			return rc
		}
	}
	return nil
}

// changeSetPropertyValues returns a property's two values from a resource's change: upstream's changeSetPropertyValues.
// Each comes from the details for the whole property, the last with a value winning, parsed as JSON where it parses (see detailValues, J.3-D5); else from the context's Properties; else an empty object.
func changeSetPropertyValues(rc *types.ResourceChange, name string) (old, new any) {
	var hasOld, hasNew bool
	var beforeContext, afterContext *string
	if rc != nil {
		beforeContext, afterContext = rc.BeforeContext, rc.AfterContext
		for _, d := range rc.Details {
			t := d.Target
			if t == nil || t.Attribute != types.ResourceAttributeProperties || aws.ToString(t.Name) != name {
				continue
			}
			before, after := detailValues(t, name)
			if before != nil {
				old, hasOld = parseChangeSetValue(*before), true
			}
			if after != nil {
				new, hasNew = parseChangeSetValue(*after), true
			}
		}
	}
	if !hasOld {
		old, hasOld = contextProperty(beforeContext, name)
	}
	if !hasNew {
		new, hasNew = contextProperty(afterContext, name)
	}
	if !hasOld {
		old = &Object{}
	}
	if !hasNew {
		new = &Object{}
	}
	return old, new
}

// detailValues returns the values a detail gives its property, before and after, nil where it gives none: its values when its Path is absent or is the property's own, /Properties/<Name>, and none otherwise.
//
// J.3-D5 fixes an upstream defect (#73): upstream takes a detail's values whatever its Path, but a detail's Path can be below the property, and its values are then the element's.
// A policy whose Roles change only through a replaced role has a detail at /Properties/Roles/0, so upstream shows its Roles as going from "old-role" to "{{changeSet:KNOWN_AFTER_APPLY}}" where the contexts hold the lists, and with details for two elements it shows the last element's value alone as the property's.
// Only the values shown were wrong; the impact, and whether the property counts as changed, come from the mode.
// A property only the change set knows then takes its values from the contexts, else an empty object, as upstream's fallbacks give them.
// A resource only the change set knows, built from its details because the change has no contexts, is still added as upstream adds it, but a property whose details give values only for elements below it has an empty object on each side its details don't give whole, and is forced different, so its impact still comes from its mode (see resourcesFromDetails).
func detailValues(t *types.ResourceTargetDefinition, name string) (before, after *string) {
	if t.Path != nil && *t.Path != "/Properties/"+name {
		return nil, nil
	}
	return t.BeforeValue, t.AfterValue
}

// parseChangeSetValue returns a change set's property value parsed as JSON, or as it is when it doesn't parse, as upstream's tryJsonParse does: "20" is 20, and "{{changeSet:KNOWN_AFTER_APPLY}}" stays a string.
func parseChangeSetValue(s string) any {
	v, err := cfntemplate.ParseJSON([]byte(s))
	if err != nil {
		return s
	}
	return v
}

// parseContext returns a change's before or after context, the resource's definition without its Type, or nil when there is none or it isn't a JSON object.
// Upstream's would also take a JSON array, as an object whose keys are its indices, which CloudFormation never sends (see J.2-D8).
func parseContext(context *string) *Object {
	if context == nil {
		return nil
	}
	v, err := cfntemplate.ParseJSON([]byte(*context))
	if err != nil {
		return nil
	}
	o, _ := v.(*Object)
	return o
}

// contextProperty returns the named member of a context's Properties, and whether there is one.
func contextProperty(context *string, name string) (any, bool) {
	props, ok := member(parseContext(context), "Properties").(*Object)
	if !ok {
		return nil, false
	}
	return props.Get(name)
}

// addResources adds the resources the change set modifies that the template diff didn't find changed, each built from the change, refined as any other, and added only if different: upstream's addChangeSetResourcesNotInTemplateDiff.
// It replaces an unchanged difference for the same logical ID in place.
// A change whose type contains AWS::Serverless is skipped, though a real change set gives the transformed type, so this guard only fires on a change set that names a SAM type (J.3-D7).
func (o *overlay) addResources(c *Collection[*ResourceDifference], changed map[string]bool) {
	for _, ch := range o.changes {
		rc := ch.ResourceChange
		if rc == nil || aws.ToString(rc.LogicalResourceId) == "" {
			continue
		}
		id := *rc.LogicalResourceId
		if rc.Action != types.ChangeActionModify || changed[id] || strings.Contains(aws.ToString(rc.ResourceType), "AWS::Serverless") {
			continue
		}
		if r := o.resourceFromChange(rc); r != nil && r.IsDifferent() {
			c.Set(id, r)
		}
	}
}

// resourceFromChange builds a resource's difference from its change alone, and refines it, or returns nil when the change has nothing to compare: upstream's resourceDifferenceFromChangeSetResource.
// The two sides are the before and after contexts with the change's type spliced in, or, without both, the details' values.
// For an AWS::CloudFormation::Stack, each side's TemplateURL into the Serverless Application Repository is cut to its location first (see withSARTemplateURLLocation).
func (o *overlay) resourceFromChange(rc *types.ResourceChange) *ResourceDifference {
	id := *rc.LogicalResourceId
	old, new := resourceFromContext(rc.BeforeContext, rc), resourceFromContext(rc.AfterContext, rc)
	var forced []string
	if old == nil || new == nil {
		old, new, forced = resourcesFromDetails(rc)
		if old == nil {
			return nil
		}
	}
	if aws.ToString(rc.ResourceType) == "AWS::CloudFormation::Stack" {
		old, new = withSARTemplateURLLocation(old), withSARTemplateURLLocation(new)
	}
	r := diffResource(id, old, true, new, true)
	forceDifferent(r, forced)
	o.refineImpacts(id, r)
	return r
}

// withSARTemplateURLLocation returns a resource whose TemplateURL points into a Serverless Application Repository change-set bucket with that URL replaced by the location it points into, and the resource as it is otherwise: upstream's withSarTemplateUrlLocation.
// The resource is copied, not changed.
//
// The SAM transform resolves an AWS::Serverless::Application into an AWS::CloudFormation::Stack whose template it asks the repository for, which returns a pre-signed TemplateURL with a new file name and signature on every change set, even when nothing has changed.
// Such a URL looks like https://awsserverlessrepo-changesets-<id>.s3.<region>.<suffix>/<account>/<application>-versions-<version>/<uuid>.yaml?<signature>, so its location, the scheme, host and path up to and including the path's last "/", still holds the application and version.
// The path keeps its percent-encoding, as JavaScript's URL.pathname does, since the repository's paths hold an encoded ARN, and an empty path is "/", as pathname has it.
// A URL that isn't absolute, a scheme-relative one included, is left as it is, as upstream's URL constructor throws on it.
// Go's url.Parse is laxer than JavaScript's URL: it doesn't lower-case the host or drop a default port, and gives a non-HTTP scheme an origin; none of these arise from a URL the repository sends.
func withSARTemplateURLLocation(resource *Object) *Object {
	props, ok := member(resource, "Properties").(*Object)
	if !ok {
		return resource
	}
	s, ok := member(props, "TemplateURL").(string)
	if !ok {
		return resource
	}
	u, err := url.Parse(s)
	if err != nil || !u.IsAbs() || !strings.HasPrefix(u.Hostname(), "awsserverlessrepo-changesets") {
		return resource
	}
	p := cmp.Or(u.EscapedPath(), "/")
	location := u.Scheme + "://" + u.Host + p[:strings.LastIndex(p, "/")+1]
	r := cfntemplate.Clone(resource).(*Object)
	member(r, "Properties").(*Object).Set("TemplateURL", location)
	return r
}

// forceDifferent marks each named property of a resource built from its details as different, with the impact the specification gives a change to it, before refineImpacts gives it its mode's (J.3-D5).
// Its values may both be empty objects, where upstream's, an element's, differ, and the change set says the property changes.
func forceDifferent(r *ResourceDifference, names []string) {
	model, _ := spec.Lookup(r.NewType)
	for _, name := range names {
		p, ok := r.Properties.Get(name)
		if !ok {
			continue
		}
		p.Different = true
		p.Impact = propertyImpact(model, name, p)
	}
}

// resourceFromContext returns a context as a resource: Type, the change's type, first, then the context's members, a Type among them replacing it, as upstream's object spread does.
func resourceFromContext(context *string, rc *types.ResourceChange) *Object {
	parsed := parseContext(context)
	if parsed == nil {
		return nil
	}
	r := &Object{}
	r.Set("Type", changeResourceType(rc))
	for _, k := range parsed.Keys() {
		v, _ := parsed.Get(k)
		r.Set(k, v)
	}
	return r
}

// resourcesFromDetails builds the two sides of a resource from its details' values, with the change's type: upstream's resourcesFromChangeDetails.
// It returns nil for both when no detail of a named property has a value, as upstream does.
// Only details for whole properties give values (see detailValues, J.3-D5): a property with a detail whose values are for an element below it has an empty object on each side no whole-property detail gives, and is returned in forced, to be forced different, so the resource is still added, with the property's impact from its mode, where upstream shows the element's values as the property's.
func resourcesFromDetails(rc *types.ResourceChange) (old, new *Object, forced []string) {
	oldProps, newProps := &Object{}, &Object{}
	hasData := false
	for _, d := range rc.Details {
		t := d.Target
		if t == nil || t.Attribute != types.ResourceAttributeProperties || aws.ToString(t.Name) == "" {
			continue
		}
		before, after := detailValues(t, *t.Name)
		if before != nil {
			oldProps.Set(*t.Name, parseChangeSetValue(*before))
		}
		if after != nil {
			newProps.Set(*t.Name, parseChangeSetValue(*after))
		}
		if t.BeforeValue != nil || t.AfterValue != nil {
			hasData = true
			if before == nil && after == nil && !slices.Contains(forced, *t.Name) {
				forced = append(forced, *t.Name)
			}
		}
	}
	if !hasData {
		return nil, nil, nil
	}
	for _, name := range forced {
		for _, props := range []*Object{oldProps, newProps} {
			if _, ok := props.Get(name); !ok {
				props.Set(name, &Object{})
			}
		}
	}
	resource := func(props *Object) *Object {
		r := &Object{}
		r.Set("Type", changeResourceType(rc))
		r.Set("Properties", props)
		return r
	}
	return resource(oldProps), resource(newProps), forced
}

// markImports marks as an import each changed resource that the change set imports: upstream's addImportInformationFromChangeset.
func (o *overlay) markImports(c *Collection[*ResourceDifference]) {
	imports := map[string]bool{}
	for _, ch := range o.changes {
		if rc := ch.ResourceChange; rc != nil && rc.Action == types.ChangeActionImport && rc.LogicalResourceId != nil {
			imports[*rc.LogicalResourceId] = true
		}
	}
	for id, r := range c.Ordered() {
		if imports[id] {
			r.Import = true
		}
	}
}
