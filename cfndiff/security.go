package cfndiff

import (
	"cmp"
	"fmt"
	"maps"
	"slices"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/spec"
)

// PermissionChange is what a diff does to permissions: toolkit-lib's PermissionChangeType, whose string values these are, since they appear in payloads (J.4-D3).
type PermissionChange string

// The permission changes a diff can make.
const (
	// PermissionChangeNone means no IAM statement, managed policy, IAM Identity Center resource or security-group rule was added or removed.
	PermissionChangeNone PermissionChange = "none"
	// PermissionChangeBroadening means permissions were broadened: see [TemplateDiff.PermissionsBroadened].
	PermissionChangeBroadening PermissionChange = "broadening"
	// PermissionChangeNonBroadening means permissions changed without being broadened.
	PermissionChangeNonBroadening PermissionChange = "non-broadening"
)

// PermissionsBroadened reports whether the diff broadens permissions, as upstream's permissionsBroadened does: IAM permissions were broadened (see [IAMChanges.PermissionsBroadened]), or a security-group rule was added.
func (d *TemplateDiff) PermissionsBroadened() bool {
	return d.IAM.PermissionsBroadened() || d.SecurityGroups.RulesAdded()
}

// PermissionsAnyChanges reports whether the diff adds or removes any IAM statement, managed policy, IAM Identity Center resource or security-group rule, as upstream's permissionsAnyChanges does.
func (d *TemplateDiff) PermissionsAnyChanges() bool {
	return d.IAM.HasChanges() || d.SecurityGroups.HasChanges()
}

// PermissionChange returns what the diff does to permissions, as toolkit-lib's permissionTypeFromDiff decides it: broadening before any other change.
func (d *TemplateDiff) PermissionChange() PermissionChange {
	switch {
	case d.PermissionsBroadened():
		return PermissionChangeBroadening
	case d.PermissionsAnyChanges():
		return PermissionChangeNonBroadening
	}
	return PermissionChangeNone
}

// Changes are the elements of one kind a diff adds and removes, in the order they were found: upstream's DiffableCollection, once calculated.
type Changes[T any] struct {
	Additions, Removals []T
}

// HasChanges reports whether an element was added or removed.
func (c Changes[T]) HasChanges() bool {
	return len(c.Additions)+len(c.Removals) > 0
}

// HasAdditions reports whether an element was added.
func (c Changes[T]) HasAdditions() bool {
	return len(c.Additions) > 0
}

// HasRemovals reports whether an element was removed.
func (c Changes[T]) HasRemovals() bool {
	return len(c.Removals) > 0
}

// elements gathers the old and new elements of one kind, as upstream's DiffableCollection does before it is calculated.
type elements[T interface{ Equal(T) bool }] struct {
	old, new []T
}

// add reads a change's old value, then its new one, adding what read returns for each.
func (e *elements[T]) add(read func(v any, has bool) ([]T, error), old any, hasOld bool, new any, hasNew bool) error {
	o, err := read(old, hasOld)
	if err != nil {
		return err
	}
	e.old = append(e.old, o...)
	n, err := read(new, hasNew)
	if err != nil {
		return err
	}
	e.new = append(e.new, n...)
	return nil
}

// changes calculates what was added and removed, as upstream's calculateDiff does: the new elements equal to no old one, and the old elements equal to no new one, each in the order gathered, so an element that appears on both sides cancels however many times it appears.
func (e *elements[T]) changes() Changes[T] {
	return Changes[T]{Additions: difference(e.new, e.old), Removals: difference(e.old, e.new)}
}

func difference[T interface{ Equal(T) bool }](xs, others []T) []T {
	var r []T
	for _, x := range xs {
		if !slices.ContainsFunc(others, func(o T) bool { return o.Equal(x) }) {
			r = append(r, x)
		}
	}
	return r
}

// sortRows sorts a summary table's rows by their second cell, the resource or group, as JavaScript's < compares strings, then by then if it isn't nil, keeping the order of rows that tie, as upstream's tables sort.
//
// J.4-D6: this mirrors upstream pending review, leaving to J.5 the order upstream gives with colour on.
// Upstream colours each cell green or red before it sorts, so the sort compares the colour's escape code first: with colour on every removal comes before every addition, each group sorted by resource, and with colour off, which these rows are, additions and removals interleave by resource.
// To mirror upstream with colour on, J.5 sorts the coloured rows again, stably, on their coloured second cell (and, for security groups, direction), which puts every row marked "-" first; the proposed fix is for J.5 to colour these rows without sorting them again, so the order is the same with colour on or off.
func sortRows(rows [][]string, then func(a, b []string) int) {
	slices.SortStableFunc(rows, func(a, b []string) int {
		if c := cfntemplate.CompareStrings(a[1], b[1]); c != 0 || then == nil {
			return c
		}
		return then(a, b)
	})
}

// scrutinizedPropertyChange is a scrutinized property's old and new values on a changed resource: upstream's PropertyChange.
type scrutinizedPropertyChange struct {
	logicalID, resourceType, property string
	scrutiny                          spec.PropertyScrutiny
	old, new                          any
	hasOld, hasNew                    bool
}

// scrutinizedResourceChange is a scrutinized resource's old and new properties: upstream's ResourceChange.
type scrutinizedResourceChange struct {
	logicalID, resourceType string
	scrutiny                spec.ResourceScrutiny
	old, new                any
	hasOld, hasNew          bool
}

// scrutinizedProperties returns the changes to every property with one of the given scrutinies on each changed resource, as upstream's scrutinizablePropertyChanges does: resources in the collection's order, and each type's properties in internal/spec's order, sorted by name (J.4-D9).
// A resource whose type changed, or that has no type the specification knows, is skipped; a resource added or removed has its missing side's values missing.
func scrutinizedProperties(resources *Collection[*ResourceDifference], wanted ...spec.PropertyScrutiny) []scrutinizedPropertyChange {
	var r []scrutinizedPropertyChange
	for id, rd := range resources.Changes() {
		if rd.TypeChanged() {
			continue
		}
		typ := cmp.Or(rd.OldType, rd.NewType)
		model, ok := spec.Lookup(typ)
		if !ok {
			continue
		}
		oldProps, hasOldProps := resourceProperties(rd.Old, rd.HasOld)
		newProps, hasNewProps := resourceProperties(rd.New, rd.HasNew)
		for _, name := range slices.Sorted(maps.Keys(model.Properties)) {
			s := model.Properties[name].Scrutiny
			if !slices.Contains(wanted, s) {
				continue
			}
			c := scrutinizedPropertyChange{logicalID: id, resourceType: typ, property: name, scrutiny: s}
			c.old, c.hasOld = propertyValue(oldProps, hasOldProps, name)
			c.new, c.hasNew = propertyValue(newProps, hasNewProps, name)
			r = append(r, c)
		}
	}
	return r
}

// scrutinizedResources returns the changes to every changed resource whose type has one of the given scrutinies, as upstream's scrutinizableResourceChanges does, in the collection's order.
// A resource whose type changed counts as the removal of a resource of its old type and the addition of one of its new.
func scrutinizedResources(resources *Collection[*ResourceDifference], wanted ...spec.ResourceScrutiny) []scrutinizedResourceChange {
	var r []scrutinizedResourceChange
	for id, rd := range resources.Changes() {
		oldProps, hasOldProps := resourceProperties(rd.Old, rd.HasOld)
		newProps, hasNewProps := resourceProperties(rd.New, rd.HasNew)
		add := func(typ string, hasOld, hasNew bool) {
			model, ok := spec.Lookup(typ)
			if !ok || !slices.Contains(wanted, model.Scrutiny) {
				return
			}
			c := scrutinizedResourceChange{logicalID: id, resourceType: typ, scrutiny: model.Scrutiny}
			if hasOld {
				c.old, c.hasOld = oldProps, hasOldProps
			}
			if hasNew {
				c.new, c.hasNew = newProps, hasNewProps
			}
			r = append(r, c)
		}
		if rd.TypeChanged() {
			add(rd.OldType, true, false)
			add(rd.NewType, false, true)
			continue
		}
		add(cmp.Or(rd.OldType, rd.NewType), true, true)
	}
	return r
}

// resourceProperties returns a resource's Properties as upstream's oldProperties and newProperties read them, value && value.Properties: missing for a missing resource, the value itself for a false-like one, and otherwise its Properties, missing if it has none.
func resourceProperties(v any, has bool) (any, bool) {
	if !has {
		return nil, false
	}
	if !truthy(v) {
		return v, true
	}
	if o, ok := v.(*Object); ok {
		return o.Get("Properties")
	}
	return nil, false
}

// propertyValue returns a property of a resource's Properties, as upstream's properties?.[name] reads it: missing unless the properties are an object with that member.
func propertyValue(properties any, has bool, name string) (any, bool) {
	if o, ok := properties.(*Object); ok && has {
		return o.Get(name)
	}
	return nil, false
}

// failed names the property whose reading failed in err.
func (c scrutinizedPropertyChange) failed(err error) error {
	return fmt.Errorf("resource %s (%s), property %s: %w", c.logicalID, c.resourceType, c.property, err)
}

// failed names the resource whose reading failed in err.
func (c scrutinizedResourceChange) failed(err error) error {
	return fmt.Errorf("resource %s (%s): %w", c.logicalID, c.resourceType, err)
}

// setPermissionChanges computes the IAM and security-group changes from the diff's resources, as upstream's TemplateDiff constructor does (J.4-D2).
// Where upstream's extraction throws, it returns the error, naming the resource, and the diff fails, as upstream's does (J.4-D10).
func (d *TemplateDiff) setPermissionChanges() error {
	iam, err := newIAMChanges(
		scrutinizedProperties(d.Resources, iamPropertyScrutinies...),
		scrutinizedResources(d.Resources, iamResourceScrutinies...),
	)
	if err != nil {
		return fmt.Errorf("reading the IAM changes: %w", err)
	}
	sg, err := newSecurityGroupChanges(
		scrutinizedProperties(d.Resources, spec.PropertyIngressRules),
		scrutinizedProperties(d.Resources, spec.PropertyEgressRules),
		scrutinizedResources(d.Resources, spec.ResourceIngressRuleResource),
		scrutinizedResources(d.Resources, spec.ResourceEgressRuleResource),
	)
	if err != nil {
		return fmt.Errorf("reading the security-group changes: %w", err)
	}
	d.IAM, d.SecurityGroups = iam, sg
	return nil
}
