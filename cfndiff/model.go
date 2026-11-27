// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"iter"
	"slices"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/jsonjs"
)

// Object is a template object: the type every template value in this package's model uses (EJ-2).
// A template value is nil (JSON's null), a bool, a float64, a string, a []any or an *Object, whose members keep JavaScript's order.
type Object = cfntemplate.Object

// ResourceImpact is what a change does to a resource: upstream's ResourceImpact, whose string values these are, since they appear in payloads.
// The zero value means no impact was set, which tells a property's difference from any other.
type ResourceImpact string

// The impacts a change can have.
const (
	// WillUpdate means the existing physical resource will be updated.
	WillUpdate ResourceImpact = "WILL_UPDATE"
	// WillCreate means a new physical resource will be created.
	WillCreate ResourceImpact = "WILL_CREATE"
	// WillReplace means the existing physical resource will be replaced.
	WillReplace ResourceImpact = "WILL_REPLACE"
	// MayReplace means the existing physical resource may be replaced.
	MayReplace ResourceImpact = "MAY_REPLACE"
	// WillDestroy means the existing physical resource will be destroyed.
	WillDestroy ResourceImpact = "WILL_DESTROY"
	// WillOrphan means the existing physical resource will be removed from CloudFormation's management and left in place.
	WillOrphan ResourceImpact = "WILL_ORPHAN"
	// WillImport means the existing physical resource will be brought under CloudFormation's management.
	WillImport ResourceImpact = "WILL_IMPORT"
	// NoChange means the resource doesn't change.
	NoChange ResourceImpact = "NO_CHANGE"
)

// Difference is a template entity's two values: upstream's Difference, and its PropertyDifference when Impact is set.
// It encodes as JSON by its fields, Old null where HasOld is false and New where HasNew is false.
type Difference struct {
	// Old and New are the template values.
	Old, New any

	// HasOld and HasNew are false where the entity is missing, which upstream reads as undefined; a member holding null is present, with a nil value.
	HasOld, HasNew bool

	// Different reports whether Old and New differ under [Equal].
	// The diff sets it when it builds the difference, and a change-set overlay may clear it.
	Different bool

	// Impact is a property's impact on its resource, and empty for any other difference.
	Impact ResourceImpact
}

// IsDifferent reports Different.
func (d *Difference) IsDifferent() bool { return d.Different }

// IsAddition reports whether the entity is new to the template.
func (d *Difference) IsAddition() bool { return !d.HasOld }

// IsRemoval reports whether the entity was removed from the template.
func (d *Difference) IsRemoval() bool { return !d.HasNew }

// IsUpdate reports whether the entity was in the template and still is, whether or not its value changed.
func (d *Difference) IsUpdate() bool { return d.HasOld && d.HasNew }

// newDifference returns the difference between two values, at least one of them present.
func newDifference(old any, hasOld bool, new any, hasNew bool) *Difference {
	return &Difference{Old: old, New: new, HasOld: hasOld, HasNew: hasNew, Different: !equalPresent(old, hasOld, new, hasNew)}
}

// Move records that a resource moved between stacks: upstream's Move, which the diff of moved resources sets (J.8).
type Move struct {
	// Direction is "from" or "to".
	Direction string
	StackName string
	LogicalID string
}

// ResourceDifference is a resource's change: upstream's ResourceDifference.
type ResourceDifference struct {
	// Old and New are the resource's two values.
	Old, New any

	// HasOld and HasNew are false where the resource is missing.
	HasOld, HasNew bool

	// OldType and NewType are the resource's types, empty where there is none; a Fn::ForEach entry has the type "Fn::ForEach".
	OldType, NewType string

	// Properties holds every property, changed or not, and Other every other key, Type included and Properties excluded.
	// Both are empty unless the two sides have the same type.
	Properties, Other *Collection[*Difference]

	// Import marks the change as an import.
	Import bool

	// Move is where the resource moved from or to, if it did.
	Move *Move
}

// IsDifferent reports whether the resource changed: a property or another key changed, or its type did.
func (r *ResourceDifference) IsDifferent() bool {
	return r.DifferenceCount() > 0 || r.OldType != r.NewType
}

// IsAddition reports whether the resource is new to the template.
func (r *ResourceDifference) IsAddition() bool { return !r.HasOld }

// IsRemoval reports whether the resource was removed from the template.
func (r *ResourceDifference) IsRemoval() bool { return !r.HasNew }

// IsUpdate reports whether the resource changed in place: it changed, and was neither added nor removed.
func (r *ResourceDifference) IsUpdate() bool {
	return r.IsDifferent() && r.HasOld && r.HasNew
}

// TypeChanged reports whether the resource has a type on both sides, and they differ.
func (r *ResourceDifference) TypeChanged() bool {
	return r.OldType != "" && r.NewType != "" && r.OldType != r.NewType
}

// ChangeImpact returns what the change does to the resource, as upstream's changeImpact does.
//
// An import is [WillImport].
// When the type changed, the resource is created, replaced, or, when it is removed, destroyed or, with a DeletionPolicy of exactly Retain or RetainExceptOnCreate, orphaned.
// Otherwise it is the worst of its properties' impacts, starting from [WillUpdate] when another key changed and [NoChange] when none did.
//
// A changed property the resource specification doesn't know has the impact [NoChange], as upstream gives it (J.2-D5); that covers every property of a type the specification lacks, such as a Custom:: type, and every property of AWS::CloudFormation::CustomResource but ServiceToken and ServiceTimeout.
// So a resource can report [NoChange] while IsUpdate reports true, and CloudFormation updates it.
func (r *ResourceDifference) ChangeImpact() ResourceImpact {
	if r.Import {
		return WillImport
	}
	if r.OldType != r.NewType {
		switch {
		case r.OldType == "":
			return WillCreate
		case r.NewType == "":
			if o, ok := r.Old.(*Object); ok {
				if p, _ := o.Get("DeletionPolicy"); p == "Retain" || p == "RetainExceptOnCreate" {
					return WillOrphan
				}
			}
			return WillDestroy
		}
		return WillReplace
	}
	impact := NoChange
	if r.Other.DifferenceCount() > 0 {
		impact = WillUpdate
	}
	for _, p := range r.Properties.All() {
		impact = worstImpact(impact, p.Impact)
	}
	return impact
}

// badness ranks impacts, for worstImpact.
var badness = map[ResourceImpact]int{
	NoChange:    0,
	WillImport:  0,
	WillUpdate:  1,
	WillCreate:  2,
	WillOrphan:  3,
	MayReplace:  4,
	WillReplace: 5,
	WillDestroy: 6,
}

// worstImpact returns the worse of two impacts, as upstream's worstImpact does: an empty second impact leaves the first, and of two equally bad, or one not ranked, the second wins.
func worstImpact(one, two ResourceImpact) ResourceImpact {
	if two == "" {
		return one
	}
	b1, ok1 := badness[one]
	b2, ok2 := badness[two]
	if ok1 && ok2 && b1 > b2 {
		return one
	}
	return two
}

// DifferenceCount returns the number of changed properties and other keys.
func (r *ResourceDifference) DifferenceCount() int {
	return r.Properties.DifferenceCount() + r.Other.DifferenceCount()
}

// Differences yields the changed properties, then the changed other keys, each sorted by name as JavaScript sorts strings: upstream's forEachDifference.
// A difference with an Impact is a property's, except that a change-set overlay may put one among the other keys, as upstream's setOtherChange does.
func (r *ResourceDifference) Differences() iter.Seq2[string, *Difference] {
	return func(yield func(string, *Difference) bool) {
		for _, c := range []*Collection[*Difference]{r.Properties, r.Other} {
			var names []string
			for name := range c.Changes() {
				names = append(names, name)
			}
			slices.SortFunc(names, cfntemplate.CompareStrings)
			for _, name := range names {
				d, _ := c.Get(name)
				if !yield(name, d) {
					return
				}
			}
		}
	}
}

// change is what a [Collection] holds.
type change interface {
	IsDifferent() bool
	IsAddition() bool
	IsRemoval() bool
	IsUpdate() bool
}

// Collection holds a section's differences by name, changed or not, in JavaScript's key order: integer-like names first, in ascending order, then the rest in the order they were set.
// It is upstream's DifferenceCollection.
// It encodes as a JSON object from each name to its difference, every entry, changed or not, in that order.
// The zero value is an empty collection.
type Collection[D interface {
	IsDifferent() bool
	IsAddition() bool
	IsRemoval() bool
	IsUpdate() bool
}] struct {
	names []string // in the order they were set
	diffs map[string]D
}

// Get returns the named difference, changed or not, and whether there is one.
func (c *Collection[D]) Get(name string) (D, bool) {
	d, ok := c.diffs[name]
	return d, ok
}

// Set sets the named difference: an existing name keeps its position, and a new one goes last among the names that are not integer-like.
func (c *Collection[D]) Set(name string, d D) {
	if c.diffs == nil {
		c.diffs = map[string]D{}
	}
	if _, ok := c.diffs[name]; !ok {
		c.names = append(c.names, name)
	}
	c.diffs[name] = d
}

// Delete removes the named difference, if there is one.
func (c *Collection[D]) Delete(name string) {
	if _, ok := c.diffs[name]; !ok {
		return
	}
	delete(c.diffs, name)
	c.names = slices.DeleteFunc(c.names, func(n string) bool { return n == name })
}

// All yields every difference, changed or not.
func (c *Collection[D]) All() iter.Seq2[string, D] {
	return func(yield func(string, D) bool) {
		for _, name := range jsonjs.Order(c.names) {
			d, ok := c.diffs[name]
			if ok && !yield(name, d) {
				return
			}
		}
	}
}

// Changes yields the differences that differ.
func (c *Collection[D]) Changes() iter.Seq2[string, D] {
	return func(yield func(string, D) bool) {
		for name, d := range c.All() {
			if d.IsDifferent() && !yield(name, d) {
				return
			}
		}
	}
}

// Ordered yields the differences that differ: removals first, then additions, then updates, then the rest, each in JavaScript's key order, as upstream's forEachDifference visits them.
func (c *Collection[D]) Ordered() iter.Seq2[string, D] {
	return func(yield func(string, D) bool) {
		var removed, added, updated, others []string
		for name, d := range c.Changes() {
			switch {
			case d.IsAddition():
				added = append(added, name)
			case d.IsRemoval():
				removed = append(removed, name)
			case d.IsUpdate():
				updated = append(updated, name)
			default:
				others = append(others, name)
			}
		}
		for _, names := range [][]string{removed, added, updated, others} {
			for _, name := range names {
				if !yield(name, c.diffs[name]) {
					return
				}
			}
		}
	}
}

// DifferenceCount returns the number of differences that differ.
func (c *Collection[D]) DifferenceCount() int {
	n := 0
	for range c.Changes() {
		n++
	}
	return n
}

// MarshalJSONTo encodes c as a JSON object from each name to its difference, changed or not, in the order [Collection.All] yields them.
// encoding/json and encoding/json/v2 both use it.
func (c *Collection[D]) MarshalJSONTo(enc *jsontext.Encoder) error {
	if err := enc.WriteToken(jsontext.BeginObject); err != nil {
		return err
	}
	for name, d := range c.All() {
		if err := enc.WriteToken(jsontext.String(name)); err != nil {
			return err
		}
		if err := json.MarshalEncode(enc, d); err != nil {
			return err
		}
	}
	return enc.WriteToken(jsontext.EndObject)
}

// Filter returns a new collection of the differences that differ and that keep reports true for.
func (c *Collection[D]) Filter(keep func(D) bool) *Collection[D] {
	f := &Collection[D]{}
	for name, d := range c.Changes() {
		if keep(d) {
			f.Set(name, d)
		}
	}
	return f
}

// TemplateDiff is the difference between two templates: upstream's TemplateDiff.
//
// It encodes as JSON, with encoding/json or encoding/json/v2, as its exported fields by their Go names, so that a host can forward the payloads that carry it.
// Each [Collection] is an object from each name to its difference, every entry, changed or not, in JavaScript's key order.
// Each [Difference] and [ResourceDifference] is its fields, a missing side null with HasOld or HasNew false.
// Each template value is the JSON it was read from, its members in order, and the IAM and security-group changes are their exported fields.
// A nil difference, such as AWSTemplateFormatVersion when the two are equal, and a nil Move are null.
// Nothing derived is encoded, such as a resource's ChangeImpact or the diff's PermissionChange.
// encoding/json writes an empty Additions or Removals as null, and encoding/json/v2 as [].
// There is no decoder.
type TemplateDiff struct {
	// AWSTemplateFormatVersion, Description and Transform are the differences of those sections, nil when the two are equal.
	// Each value is a string: a string as it is, and any other value as JSON.stringify writes it.
	AWSTemplateFormatVersion, Description, Transform *Difference

	// Conditions, Mappings, Metadata, Outputs and Parameters hold each section's entries by name, and Unknown the sections the diff doesn't know, by section name.
	Conditions, Mappings, Metadata, Outputs, Parameters, Unknown *Collection[*Difference]

	// Resources holds each resource's difference by logical ID.
	Resources *Collection[*ResourceDifference]

	// IAM and SecurityGroups are the changes to IAM statements, managed policies and IAM Identity Center resources, and to security-group rules, read from the changed resources when the templates are diffed, as upstream's TemplateDiff constructor reads them (J.4-D2).
	// A change-set overlay, or filtering Resources afterwards, leaves them as they are.
	IAM            IAMChanges
	SecurityGroups SecurityGroupChanges
}

// DifferenceCount returns the number of differences: one for each of AWSTemplateFormatVersion, Description and Transform that is set, and each collection's changes.
func (d *TemplateDiff) DifferenceCount() int {
	n := 0
	for _, a := range []*Difference{d.AWSTemplateFormatVersion, d.Description, d.Transform} {
		if a != nil {
			n++
		}
	}
	for _, c := range []*Collection[*Difference]{d.Conditions, d.Mappings, d.Metadata, d.Outputs, d.Parameters, d.Unknown} {
		n += c.DifferenceCount()
	}
	return n + d.Resources.DifferenceCount()
}

// IsEmpty reports whether there are no differences.
func (d *TemplateDiff) IsEmpty() bool {
	return d.DifferenceCount() == 0
}
