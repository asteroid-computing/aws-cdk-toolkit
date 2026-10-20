// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

import (
	"strconv"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// isForEachKey reports whether a logical ID names a Fn::ForEach entry: upstream's isForEachKey.
func isForEachKey(logicalID string) bool {
	return strings.HasPrefix(logicalID, "Fn::ForEach::")
}

// forEach returns the lines for a changed Fn::ForEach entry, as upstream's ForEachDiffFormatter writes them (J.5-D8): what the loop expands to, its variable and collection, and the template fragment's first key and type, then its properties, or, for an update, a line for each changed property.
// An update shows only the new collection, as upstream's does.
//
// Upstream reads a fragment, or its Properties, that isn't an object through JavaScript's object model, finding a string's characters as members, and fails on null; here such a value reads as having no members, without JavaScript's artefacts, as D8 settles.
func (f *formatter) forEach(key string, r *ResourceDifference) []string {
	// A missing side is nil, which, like any value JavaScript judges false, upstream reads as an addition or a removal.
	kind := updateGlyph
	switch {
	case !truthy(r.Old):
		kind = additionGlyph
	case !truthy(r.New):
		kind = removalGlyph
	}
	glyph := f.glyph(kind)
	value := r.Old
	if r.New != nil {
		value = r.New
	}
	name := paint(f.color, key, cyan)
	loop, ok := value.([]any)
	if !ok || len(loop) < 2 {
		return []string{glyph + " " + name + " (unrecognized ForEach structure)"}
	}
	collection := loop[0]
	fragment, ok := loop[1].(*Object)
	if !ok || fragment.Len() == 0 {
		return []string{glyph + " " + name + " (empty ForEach template)"}
	}
	templateKey := fragment.Keys()[0]
	templateValue, _ := fragment.Get(templateKey)

	count := "dynamic count"
	if c, ok := collection.([]any); ok {
		count = strconv.Itoa(len(c)) + " resources"
	}
	typ := "Unknown"
	if t := jsMember(templateValue, "Type"); t != nil {
		typ = cfntemplate.ToString(t)
	}
	lines := []string{
		glyph + " " + name + " (expands to " + count + " at deploy time)",
		"    Loop variable: " + paint(f.color, strings.Replace(key, "Fn::ForEach::", "", 1), blue),
		"    Collection: " + f.forEachCollection(collection),
		"    └── " + templateKey + " " + paint(f.color, typ, cyan),
	}
	if kind == updateGlyph {
		for _, l := range f.forEachPropertyChanges(forEachProperties(r.Old), forEachProperties(r.New)) {
			lines = append(lines, "        "+l)
		}
		return lines
	}
	if props, ok := jsMember(templateValue, "Properties").(*Object); ok {
		for _, k := range props.Keys() {
			v, _ := props.Get(k)
			lines = append(lines, "        "+k+": "+f.forEachValue(v))
		}
	}
	return lines
}

// forEachCollection writes a loop's collection: a list of up to five elements, or any value that isn't a list, as JSON, and a longer list as its first three elements and how many more there are.
// Upstream joins the three with JavaScript's join, which writes a string without quotes and an object as "[object Object]"; here each is written as JSON, as a short list's elements are (J.5-D8).
func (f *formatter) forEachCollection(collection any) string {
	c, ok := collection.([]any)
	if !ok || len(c) <= 5 {
		return f.json(collection, "")
	}
	first := make([]string, 3)
	for i, e := range c[:3] {
		first[i] = f.json(e, "")
	}
	return "[" + strings.Join(first, ", ") + ", ... +" + strconv.Itoa(len(c)-3) + " more]"
}

// forEachProperties returns the Properties of the first entry of a Fn::ForEach value's template fragment, or an empty object when there are none.
func forEachProperties(value any) *Object {
	if loop, ok := value.([]any); ok && len(loop) >= 2 {
		if fragment, ok := loop[1].(*Object); ok && fragment.Len() > 0 {
			first, _ := fragment.Get(fragment.Keys()[0])
			if props, ok := jsMember(first, "Properties").(*Object); ok {
				return props
			}
		}
	}
	return &Object{}
}

// forEachPropertyChanges returns a line for each property added, removed or changed between two fragments' Properties, in the order of the old properties, then the new ones the old lack, as upstream's diffProperties does.
func (f *formatter) forEachPropertyChanges(old, new *Object) []string {
	var lines []string
	for _, k := range union(old.Keys(), new.Keys()) {
		ov, hasOld := old.Get(k)
		nv, hasNew := new.Get(k)
		switch {
		case !hasOld:
			lines = append(lines, f.glyph(additionGlyph)+" "+k+": "+f.forEachValue(nv))
		case !hasNew:
			lines = append(lines, f.glyph(removalGlyph)+" "+k+": "+f.forEachValue(ov))
		case !Equal(ov, nv):
			lines = append(lines, f.glyph(updateGlyph)+" "+k+": "+f.forEachValue(ov)+" → "+f.forEachValue(nv))
		}
	}
	return lines
}

// forEachValue writes a property's value as upstream's ForEach formatter does: a string as it is, and anything else as JSON.
func (f *formatter) forEachValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return f.json(v, "")
}
