// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

import (
	"math"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/cloudformation"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/spec"
)

// Options configures [FullDiff].
type Options struct {
	// ChangeSet is the stack's change set, as CloudFormation describes it, to overlay on the template diff: upstream's changeSet.
	// Nil diffs the templates alone; a change set with no changes, which is what CloudFormation describes when it finds none, still hides the differences that resolve at deploy time (J.3-D1).
	ChangeSet *cloudformation.DescribeChangeSetOutput

	// Import marks every changed resource as an import, so its impact is [WillImport]: upstream's isImport.
	// It is ignored when ChangeSet is set, as upstream ignores it, and the change set's imports are marked instead.
	Import bool
}

// FullDiff returns the differences between the deployed template, current, and the new one: upstream's fullDiff.
// A nil template is an empty one.
//
// It normalizes copies of both templates, leaving its arguments as they were, so the model holds the normalized values: a DependsOn string becomes a one-element array, a DependsOn array is sorted, and the short form of Fn::GetAtt, "Resource.Attribute", becomes the long form's list, split at the first dot, where upstream splits at every dot (see splitGetAtt, J.2-D6).
// It then diffs them as [DiffTemplate] does.
// With [Options.ChangeSet], it overlays the change set on the diff, as the package documentation describes; otherwise, with [Options.Import], it marks every changed resource as an import.
//
// It never fails, where upstream's throws wherever its diffTemplate does, which [DiffTemplate] fixes.
func FullDiff(current, new *Object, opts Options) *TemplateDiff {
	d := diffNormalized(current, new)
	switch {
	case opts.ChangeSet != nil:
		newOverlay(opts.ChangeSet).apply(d)
	case opts.Import:
		for _, r := range d.Resources.Ordered() {
			r.Import = true
		}
	}
	return d
}

// HiddenProperty names a changed property of a resource: one of [PropertiesHiddenByChangeSet]'s results, upstream's { resourceLogicalId, propertyName }.
type HiddenProperty struct {
	// LogicalID is the resource's logical ID.
	LogicalID string

	// Property is the property's name.
	Property string
}

// PropertiesHiddenByChangeSet returns the property differences between the deployed template, current, and the new one that [FullDiff] with changeSet would hide: upstream's propertiesHiddenByChangeSet.
// They are in the order of the changed resources, then of each one's changed properties, both JavaScript's key order; it returns nil when there are none.
// A nil template is an empty one; a nil change set hides nothing, as [FullDiff] without one overlays nothing, so it returns nil (upstream's change set is required).
// A change set with no changes is not nil: it hides every difference resolved at deploy time.
//
// The overlay hides a property difference when the change set doesn't name the property and either value holds something resolved at deploy time (a Ref, an Fn:: function or a "{{resolve:" dynamic reference), since such a textual difference may resolve to what is already deployed.
// That relies on the change set listing every change, and a change set described with IncludePropertyValues doesn't always: CloudFormation can leave out, without a warning, a change to a string holding JSON that only gains a key, reorders its keys or changes its white space (aws-cdk-cli#2036).
// So call this with the description with property values, while the change set still exists, before [FullDiff]; if it returns any, describe the change set again without IncludePropertyValues and merge in the changes the first description left out, then pass the merged description to [FullDiff].
//
// It diffs the templates as [FullDiff] does, and reads the change set as its overlay does, but changes nothing.
// A resource the change set leaves as the template diff found it, because its type changed or is a SAM type, has no hidden properties, and nor does an added or removed resource, whose properties the diff doesn't compare.
func PropertiesHiddenByChangeSet(current, new *Object, changeSet *cloudformation.DescribeChangeSetOutput) []HiddenProperty {
	if changeSet == nil {
		return nil
	}
	o := newOverlay(changeSet)
	var hidden []HiddenProperty
	for id, r := range diffNormalized(current, new).Resources.Changes() {
		for _, name := range o.hiddenPropertyNames(id, r) {
			hidden = append(hidden, HiddenProperty{LogicalID: id, Property: name})
		}
	}
	return hidden
}

// diffNormalized diffs normalized copies of two templates, as [DiffTemplate] does, leaving its arguments as they were: upstream's diffNormalizedTemplates.
func diffNormalized(current, new *Object) *TemplateDiff {
	current, new = cloneTemplate(current), cloneTemplate(new)
	normalize(current)
	normalize(new)
	return DiffTemplate(current, new)
}

// DiffTemplate returns the differences between two templates, without normalizing them: upstream's diffTemplate.
// A nil template is an empty one.
//
// A resource that will be replaced changes every reference to it, so the diff follows replacements through references to a fixed point, as upstream does (J.2-D7): when a resource is replaced, a property of another resource that refers to it is reported as changing, with the impact the specification gives that property, and so on downstream.
// The references followed are a {"Ref": id} and a one-member object whose key starts with "Fn::" and whose value is a list starting with id, such as Fn::GetAtt, or Fn::FindInMap with a mapping named like the resource; a reference inside another intrinsic function, such as Fn::Join, Fn::Sub or Fn::If, isn't followed.
// Only a resource that will certainly be replaced is followed, not one that may be, and only the downstream properties whose impact is a replacement are reported.
// The new value of such a property shows the replaced reference as {"Ref": "id (replaced)"}, or with "id(replaced)" in place of id in the list.
//
// It reads the IAM and security-group changes from the changed resources before following replacements, as upstream does (J.4-D2).
// It never fails, where upstream's throws a TypeError when a changed resource holds a value its reading of those changes can't read, such as a null statement; that value yields no statement or rule here (J.4-D10).
func DiffTemplate(current, new *Object) *TemplateDiff {
	if current == nil {
		current = &Object{}
	}
	if new == nil {
		new = &Object{}
	}
	d := calculateTemplateDiff(current, new)
	d.setPermissionChanges()

	rewritten := cfntemplate.Clone(new).(*Object)
	var replaced *TemplateDiff
	for {
		replaced = calculateTemplateDiff(current, rewritten)
		propagated := false
		for id, r := range replaced.Resources.Ordered() {
			if r.ChangeImpact() == WillReplace && propagateReplacedReferences(rewritten, id) {
				propagated = true
			}
		}
		if !propagated {
			break
		}
	}

	replacing := replaced.Resources.Filter(func(r *ResourceDifference) bool { return isReplacement(r.ChangeImpact()) })
	for id, downstream := range replacing.Ordered() {
		if r, ok := d.Resources.Get(id); ok && r.ChangeImpact() != downstream.ChangeImpact() {
			for name, p := range downstream.Properties.Changes() {
				if isReplacement(p.Impact) {
					r.Properties.Set(name, p)
				}
			}
		}
	}
	return d
}

func isReplacement(i ResourceImpact) bool {
	return i == MayReplace || i == WillReplace
}

// cloneTemplate returns a deep copy of t, and an empty template for nil.
func cloneTemplate(t *Object) *Object {
	if t == nil {
		return &Object{}
	}
	return cfntemplate.Clone(t).(*Object)
}

// calculateTemplateDiff diffs two templates section by section, in the order JavaScript sorts their names, skipping a section whose two values are equal.
func calculateTemplateDiff(current, new *Object) *TemplateDiff {
	d := &TemplateDiff{
		Conditions: &Collection[*Difference]{},
		Mappings:   &Collection[*Difference]{},
		Metadata:   &Collection[*Difference]{},
		Outputs:    &Collection[*Difference]{},
		Parameters: &Collection[*Difference]{},
		Unknown:    &Collection[*Difference]{},
		Resources:  &Collection[*ResourceDifference]{},
	}
	keys := union(current.Keys(), new.Keys())
	slices.SortFunc(keys, cfntemplate.CompareStrings)
	for _, k := range keys {
		ov, oh := current.Get(k)
		nv, nh := new.Get(k)
		if equalPresent(ov, oh, nv, nh) {
			continue
		}
		switch k {
		case "AWSTemplateFormatVersion":
			d.AWSTemplateFormatVersion = diffAttribute(ov, oh, nv, nh)
		case "Description":
			d.Description = diffAttribute(ov, oh, nv, nh)
		case "Transform":
			d.Transform = diffAttribute(ov, oh, nv, nh)
		case "Conditions":
			d.Conditions = diffKeyed(ov, nv, diffValue)
		case "Mappings":
			d.Mappings = diffKeyed(ov, nv, diffValue)
		case "Metadata":
			d.Metadata = diffKeyed(ov, nv, diffValue)
		case "Outputs":
			d.Outputs = diffKeyed(ov, nv, diffValue)
		case "Parameters":
			d.Parameters = diffKeyed(ov, nv, diffValue)
		case "Resources":
			d.Resources = diffKeyed(ov, nv, diffResource)
		default:
			d.Unknown.Set(k, newDifference(ov, oh, nv, nh))
		}
	}
	return d
}

// union returns a's names, then those of b's that a lacks.
func union(a, b []string) []string {
	u := slices.Clone(a)
	for _, k := range b {
		if !slices.Contains(a, k) {
			u = append(u, k)
		}
	}
	return u
}

// diffAttribute diffs a section whose value is a string, writing any other value as JSON.stringify does and null as missing.
// Two values that are each null or missing make no difference, where upstream would fail.
func diffAttribute(old any, hasOld bool, new any, hasNew bool) *Difference {
	old, hasOld = asString(old, hasOld)
	new, hasNew = asString(new, hasNew)
	if !hasOld && !hasNew {
		return nil
	}
	return newDifference(old, hasOld, new, hasNew)
}

// asString returns v as upstream's _asString does: a string as it is, null as missing, and anything else as compact JSON.
func asString(v any, has bool) (any, bool) {
	switch v := v.(type) {
	case nil:
		return nil, false
	case string:
		return v, has
	}
	// A template value always formats.
	b, _ := cfntemplate.FormatJSON(v, "")
	return string(b), has
}

// diffKeyed diffs two collections of named entries, such as a section or a resource's properties: each name of old's, then each of new's that old lacks.
// A value that isn't an object reads as an empty one.
func diffKeyed[D change](old, new any, diff func(name string, old any, hasOld bool, new any, hasNew bool) D) *Collection[D] {
	oo, no := asObject(old), asObject(new)
	c := &Collection[D]{}
	for _, k := range union(oo.Keys(), no.Keys()) {
		ov, oh := oo.Get(k)
		nv, nh := no.Get(k)
		c.Set(k, diff(k, ov, oh, nv, nh))
	}
	return c
}

// asObject returns v if it is an object, and an empty object if not.
func asObject(v any) *Object {
	if o, ok := v.(*Object); ok && o != nil {
		return o
	}
	return &Object{}
}

// diffValue is a plain difference, for an entry of a section other than Resources, and for a resource's keys other than Properties.
func diffValue(_ string, old any, hasOld bool, new any, hasNew bool) *Difference {
	return newDifference(old, hasOld, new, hasNew)
}

// forEachType is the type upstream gives a Fn::ForEach entry in Resources.
const forEachType = "Fn::ForEach"

// diffResource diffs a resource, as upstream's diffResource does.
// A Fn::ForEach entry has the type "Fn::ForEach" and, when its two values differ, a single other difference, Value.
// Otherwise the properties and other keys are compared only when the resource has the same type on both sides.
func diffResource(id string, old any, hasOld bool, new any, hasNew bool) *ResourceDifference {
	r := &ResourceDifference{Old: old, New: new, HasOld: hasOld, HasNew: hasNew, Properties: &Collection[*Difference]{}, Other: &Collection[*Difference]{}}
	if strings.HasPrefix(id, "Fn::ForEach::") {
		if truthy(old) {
			r.OldType = forEachType
		}
		if truthy(new) {
			r.NewType = forEachType
		}
		if !equalPresent(old, hasOld, new, hasNew) {
			r.Other.Set("Value", newDifference(old, hasOld, new, hasNew))
		}
		return r
	}
	r.OldType, r.NewType = resourceType(old), resourceType(new)
	if r.OldType == "" || r.OldType != r.NewType {
		return r
	}
	model, _ := spec.Lookup(r.OldType)
	r.Properties = diffKeyed(member(old, "Properties"), member(new, "Properties"), func(name string, old any, hasOld bool, new any, hasNew bool) *Difference {
		d := newDifference(old, hasOld, new, hasNew)
		d.Impact = propertyImpact(model, name, d)
		return d
	})
	r.Other = diffKeyed(old, new, diffValue)
	r.Other.Delete("Properties")
	return r
}

// propertyImpact returns the impact of a property's difference, from what the resource specification says of the property: upstream's _diffProperty.
// A property that is unchanged, or that the specification doesn't know, of a type it may not know either, has the impact [NoChange] (J.2-D5).
func propertyImpact(model *spec.Resource, name string, d *Difference) ResourceImpact {
	if model == nil {
		return NoChange
	}
	p, ok := model.Properties[name]
	if !ok || !d.Different {
		return NoChange
	}
	return replacementImpact(p.Replacement)
}

// replacementImpact returns the impact of changing a property whose causesReplacement is r: yes replaces the resource, maybe may, and anything else, the empty string included, updates it.
func replacementImpact(r spec.Replacement) ResourceImpact {
	switch r {
	case spec.ReplacementYes:
		return WillReplace
	case spec.ReplacementMaybe:
		return MayReplace
	}
	return WillUpdate
}

// resourceType returns a resource's Type, or the empty string if it has none that is a string.
func resourceType(v any) string {
	t, _ := member(v, "Type").(string)
	return t
}

// member returns v's named member, or nil if v isn't an object or has no such member.
func member(v any, name string) any {
	if o, ok := v.(*Object); ok && o != nil {
		m, _ := o.Get(name)
		return m
	}
	return nil
}

// truthy reports whether JavaScript judges v true: anything but false, null, 0 and the empty string.
func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case float64:
		return v != 0 && !math.IsNaN(v)
	case string:
		return v != ""
	}
	return true
}

// propagateReplacedReferences rewrites, in place, every reference in v to the resource id, and reports whether it rewrote any.
func propagateReplacedReferences(v any, id string) bool {
	rewrote := false
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, e := range v {
				walk(e)
			}
		case *Object:
			isRef, r := replaceReference(v, id)
			rewrote = rewrote || r
			if isRef {
				return
			}
			for _, k := range v.Keys() {
				e, _ := v.Get(k)
				walk(e)
			}
		}
	}
	walk(v)
	return rewrote
}

// replaceReference reports whether o is a reference, which the walk doesn't descend into, and rewrites it if it refers to the resource id: upstream's replaceReference.
// A reference is a one-member object whose key is Ref or starts with "Fn::"; {"Ref": id} becomes {"Ref": "id (replaced)"}, and a list starting with id gets "id(replaced)" in its place.
func replaceReference(o *Object, id string) (isRef, rewrote bool) {
	if o.Len() != 1 {
		return false, false
	}
	k := o.Keys()[0]
	v, _ := o.Get(k)
	switch {
	case k == "Ref":
		if v == id {
			o.Set(k, id+" (replaced)")
			return true, true
		}
		return true, false
	case strings.HasPrefix(k, "Fn::"):
		if l, ok := v.([]any); ok && len(l) > 0 && l[0] == id {
			l[0] = id + "(replaced)"
			return true, true
		}
		return true, false
	}
	return false, false
}

// normalize rewrites, in place, what upstream's normalize rewrites before diffing: a DependsOn string becomes a one-element array, a DependsOn array is sorted as JavaScript sorts strings, and a Fn::GetAtt string becomes a list (splitGetAtt).
// It doesn't descend into a DependsOn value, or into a Fn::GetAtt it rewrites.
func normalize(v any) {
	switch v := v.(type) {
	case []any:
		for _, e := range v {
			normalize(e)
		}
	case *Object:
		for _, k := range v.Keys() {
			e, _ := v.Get(k)
			if k == "Fn::GetAtt" {
				if s, ok := e.(string); ok {
					v.Set(k, splitGetAtt(s))
					continue
				}
			}
			if k == "DependsOn" {
				switch d := e.(type) {
				case string:
					v.Set(k, []any{d})
				case []any:
					// JavaScript's default sort compares elements as strings, and is stable.
					slices.SortStableFunc(d, func(a, b any) int { return cfntemplate.CompareStrings(jsString(a), jsString(b)) })
				}
				continue
			}
			normalize(e)
		}
	}
}

// splitGetAtt reads the short form of Fn::GetAtt, "Resource.Attribute", as the long form's list, splitting at the first dot, so "DB.Endpoint.Address" becomes ["DB", "Endpoint.Address"]; a string without a dot becomes a one-element list.
//
// J.2-D6 fixes an upstream defect (#72): upstream's normalize splits at every dot, so "DB.Endpoint.Address" becomes ["DB", "Endpoint", "Address"], where the long form of the same reference is ["DB", "Endpoint.Address"].
// A template with one form and a template with the other then differ, and the property may be reported as replacing its resource.
// Upstream's own toolkit-lib splits at the first dot when it evaluates the same expression.
func splitGetAtt(s string) []any {
	resource, attribute, ok := strings.Cut(s, ".")
	if !ok {
		return []any{s}
	}
	return []any{resource, attribute}
}
