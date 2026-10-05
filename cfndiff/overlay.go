package cfndiff

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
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
func (o *overlay) apply(d *TemplateDiff) error {
	changed := map[string]bool{}
	for id := range d.Resources.Changes() {
		changed[id] = true
	}
	for id, r := range d.Resources.Ordered() {
		if err := o.refineImpacts(id, r); err != nil {
			return err
		}
		o.addProperties(id, r)
	}
	if err := o.addResources(d.Resources, changed); err != nil {
		return err
	}
	o.markImports(d.Resources)
	return nil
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

// refineImpacts replaces the impacts the template diff gave a resource's changed properties with those the change set gives, and hides its Metadata change: upstream's overrideDiffResourceChangeImpactWithChangeSetChangeImpact.
//
// A property the change set names takes its mode's impact, or keeps the template's for a mode other than the three.
// A property it doesn't name, or of a resource it doesn't have, is hidden when either value is resolved at deploy time, because CloudFormation knows how those resolve, and kept otherwise, because a static difference is a real change that a change set can fail to report.
// Upstream tells those two cases apart and treats them alike; here a resource the change set doesn't have names no property.
func (o *overlay) refineImpacts(id string, r *ResourceDifference) error {
	if skipsSAM(r) {
		return nil
	}
	res := o.resources[id]
	for _, name := range changedNames(r.Properties) {
		p, _ := r.Properties.Get(name)
		mode := res.mode(name)
		if impact, ok := modeImpact(mode); ok {
			p.Impact = impact
		} else if mode == "" {
			hideIfResolvedAtDeployTime(p)
		}
	}
	for _, name := range changedNames(r.Other) {
		if name != "Metadata" {
			continue
		}
		m, _ := r.Other.Get(name)
		hidden, err := hiddenMetadata(m)
		if err != nil {
			return fmt.Errorf("resource %s: %w", id, err)
		}
		r.Other.Set(name, hidden)
	}
	return nil
}

// hiddenMetadata returns the difference that hides a change to a resource's Metadata, the new value against itself, as upstream's overlay builds it.
//
// J.3-D3: this mirrors upstream pending review.
// When the new resource has no Metadata, upstream's Difference constructor throws, since both its values are undefined, and so the whole diff fails; so does this, with an error.
// That happens whenever a resource that stays loses its Metadata with a change set present, even an empty one: removing AWS::CloudFormation::Init from an instance, or turning off path metadata, which removes aws:cdk:path from every resource.
// The proposed fix keeps the existing difference, with Different cleared, when the new resource has no Metadata.
// The error is upstream's message without its final exclamation mark, which staticcheck refuses in an error string.
func hiddenMetadata(d *Difference) (*Difference, error) {
	if !d.HasNew {
		return nil, errors.New("oldValue and newValue are both undefined")
	}
	return newDifference(d.New, true, d.New, true), nil
}

// hideIfResolvedAtDeployTime gives a property's difference no impact, and makes it not different, when either of its values is resolved at deploy time.
func hideIfResolvedAtDeployTime(p *Difference) {
	if containsDeployTimeValue(p.Old) || containsDeployTimeValue(p.New) {
		p.Impact = NoChange
		p.Different = false
	}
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
// Each comes from the details naming the property, the last with a value winning, parsed as JSON where it parses; else from the context's Properties; else an empty object.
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
			before, after := detailValues(t)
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

// detailValues returns the values a detail gives its property, before and after, nil where it gives none.
//
// J.3-D5: this mirrors upstream pending review, giving a detail's values whatever its Path.
// A detail's Path can be below the property, and its values are then the element's: a policy whose Roles change only through a replaced role has a detail at /Properties/Roles/0, so its Roles show as going from "old-role" to "{{changeSet:KNOWN_AFTER_APPLY}}" where the contexts hold the lists, and with details for two elements the property shows the last element's value alone.
// Only the values shown are wrong; the impact, and whether the property counts as changed, come from the mode.
// The proposed fix gives a detail's values only when its Path is absent or is /Properties/<Name>, so the contexts' are used otherwise.
func detailValues(t *types.ResourceTargetDefinition) (before, after *string) {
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
func (o *overlay) addResources(c *Collection[*ResourceDifference], changed map[string]bool) error {
	for _, ch := range o.changes {
		rc := ch.ResourceChange
		if rc == nil || aws.ToString(rc.LogicalResourceId) == "" {
			continue
		}
		id := *rc.LogicalResourceId
		if rc.Action != types.ChangeActionModify || changed[id] || strings.Contains(aws.ToString(rc.ResourceType), "AWS::Serverless") {
			continue
		}
		r, err := o.resourceFromChange(rc)
		if err != nil {
			return err
		}
		if r != nil && r.IsDifferent() {
			c.Set(id, r)
		}
	}
	return nil
}

// resourceFromChange builds a resource's difference from its change alone, and refines it, or returns nil when the change has nothing to compare: upstream's resourceDifferenceFromChangeSetResource.
// The two sides are the before and after contexts with the change's type spliced in, or, without both, the details' values.
func (o *overlay) resourceFromChange(rc *types.ResourceChange) (*ResourceDifference, error) {
	id := *rc.LogicalResourceId
	old, new := resourceFromContext(rc.BeforeContext, rc), resourceFromContext(rc.AfterContext, rc)
	if old == nil || new == nil {
		old, new = resourcesFromDetails(rc)
		if old == nil {
			return nil, nil
		}
	}
	r := diffResource(id, old, true, new, true)
	if err := o.refineImpacts(id, r); err != nil {
		return nil, err
	}
	return r, nil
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
// It returns nil for both when no detail of a named property has a value.
func resourcesFromDetails(rc *types.ResourceChange) (old, new *Object) {
	oldProps, newProps := &Object{}, &Object{}
	hasData := false
	for _, d := range rc.Details {
		t := d.Target
		if t == nil || t.Attribute != types.ResourceAttributeProperties || aws.ToString(t.Name) == "" {
			continue
		}
		before, after := detailValues(t)
		if before != nil {
			oldProps.Set(*t.Name, parseChangeSetValue(*before))
			hasData = true
		}
		if after != nil {
			newProps.Set(*t.Name, parseChangeSetValue(*after))
			hasData = true
		}
	}
	if !hasData {
		return nil, nil
	}
	resource := func(props *Object) *Object {
		r := &Object{}
		r.Set("Type", changeResourceType(rc))
		r.Set("Properties", props)
		return r
	}
	return resource(oldProps), resource(newProps)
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
