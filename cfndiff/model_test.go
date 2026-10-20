// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

import (
	"slices"
	"testing"
)

func TestCollection(t *testing.T) {
	var c Collection[*Difference]
	c.Set("b", newDifference("x", true, "y", true))
	c.Set("10", newDifference("x", true, "x", true))
	c.Set("a", newDifference(nil, false, "y", true))
	c.Set("2", newDifference("x", true, nil, false))
	c.Set("b", newDifference("x", true, "z", true)) // keeps its position
	if got, want := names(c.All()), []string{"2", "10", "b", "a"}; !slices.Equal(got, want) {
		t.Errorf("All = %q, want %q", got, want)
	}
	if got, want := names(c.Changes()), []string{"2", "b", "a"}; !slices.Equal(got, want) {
		t.Errorf("Changes = %q, want %q", got, want)
	}
	if got, want := names(c.Ordered()), []string{"2", "a", "b"}; !slices.Equal(got, want) {
		t.Errorf("Ordered = %q, want %q", got, want)
	}
	checkCount(t, "DifferenceCount", c.DifferenceCount(), 3)
	if b, ok := c.Get("b"); !ok || b.New != "z" {
		t.Errorf(`Get("b") = %v, %t`, b, ok)
	}
	if _, ok := c.Get("missing"); ok {
		t.Error(`Get("missing") found a difference`)
	}
	f := c.Filter(func(d *Difference) bool { return d.HasOld })
	if got, want := names(f.All()), []string{"2", "b"}; !slices.Equal(got, want) {
		t.Errorf("Filter = %q, want %q", got, want)
	}
	c.Delete("b")
	c.Delete("missing")
	if got, want := names(c.All()), []string{"2", "10", "a"}; !slices.Equal(got, want) {
		t.Errorf("after Delete, All = %q, want %q", got, want)
	}
	c.Set("b", newDifference("x", true, "y", true)) // goes last again
	if got, want := names(c.All()), []string{"2", "10", "a", "b"}; !slices.Equal(got, want) {
		t.Errorf("after Set, All = %q, want %q", got, want)
	}
	// Stopping early stops each sequence.
	for range c.All() {
		break
	}
	for range c.Changes() {
		break
	}
	for range c.Ordered() {
		break
	}
}

func TestDifference(t *testing.T) {
	tests := []struct {
		d                                    *Difference
		different, addition, removal, update bool
	}{
		{newDifference("a", true, "b", true), true, false, false, true},
		{newDifference("a", true, "a", true), false, false, false, true},
		{newDifference(nil, true, nil, true), false, false, false, true},
		{newDifference(nil, false, "a", true), true, true, false, false},
		{newDifference("a", true, nil, false), true, false, true, false},
		{newDifference(nil, false, nil, true), true, true, false, false},
		{newDifference("10", true, 10.0, true), false, false, false, true},
	}
	for _, tt := range tests {
		d := tt.d
		if d.IsDifferent() != tt.different || d.IsAddition() != tt.addition || d.IsRemoval() != tt.removal || d.IsUpdate() != tt.update {
			t.Errorf("%s: IsDifferent, IsAddition, IsRemoval, IsUpdate = %t, %t, %t, %t; want %t, %t, %t, %t", describe(t, d), d.IsDifferent(), d.IsAddition(), d.IsRemoval(), d.IsUpdate(), tt.different, tt.addition, tt.removal, tt.update)
		}
	}
}

func TestWorstImpact(t *testing.T) {
	tests := []struct{ one, two, want ResourceImpact }{
		{NoChange, "", NoChange},
		{WillReplace, "", WillReplace},
		{NoChange, WillUpdate, WillUpdate},
		{WillUpdate, NoChange, WillUpdate},
		{WillUpdate, WillCreate, WillCreate},
		{WillCreate, WillOrphan, WillOrphan},
		{WillOrphan, WillCreate, WillOrphan},
		{WillCreate, WillUpdate, WillCreate},
		{MayReplace, WillOrphan, MayReplace},
		{WillOrphan, MayReplace, MayReplace},
		{MayReplace, WillReplace, WillReplace},
		{WillReplace, MayReplace, WillReplace},
		{WillReplace, WillDestroy, WillDestroy},
		{WillDestroy, WillReplace, WillDestroy},
		// Of two equally bad, the second wins.
		{NoChange, WillImport, WillImport},
		{WillImport, NoChange, NoChange},
		// An impact without a rank loses to nothing.
		{WillDestroy, "OTHER", "OTHER"},
		{"OTHER", NoChange, NoChange},
	}
	for _, tt := range tests {
		if got := worstImpact(tt.one, tt.two); got != tt.want {
			t.Errorf("worstImpact(%s, %s) = %s, want %s", tt.one, tt.two, got, tt.want)
		}
	}
}

// resourceDifference returns a difference for a resource with a type on both sides, with the given property impacts and other changes.
func resourceDifference(impacts []ResourceImpact, otherChanged bool) *ResourceDifference {
	r := &ResourceDifference{Old: &Object{}, New: &Object{}, HasOld: true, HasNew: true, OldType: "T", NewType: "T", Properties: &Collection[*Difference]{}, Other: &Collection[*Difference]{}}
	for i, impact := range impacts {
		d := newDifference(float64(i), true, float64(i+1), true)
		d.Impact = impact
		r.Properties.Set(string(rune('a'+i)), d)
	}
	r.Other.Set("Type", newDifference("T", true, "T", true))
	if otherChanged {
		r.Other.Set("Condition", newDifference("A", true, "B", true))
	}
	return r
}

func TestChangeImpact(t *testing.T) {
	tests := []struct {
		name         string
		impacts      []ResourceImpact
		otherChanged bool
		want         ResourceImpact
	}{
		{"nothing", nil, false, NoChange},
		{"other key", nil, true, WillUpdate},
		{"other key and no-change property", []ResourceImpact{NoChange}, true, WillUpdate},
		{"worst property", []ResourceImpact{WillUpdate, WillReplace, MayReplace}, false, WillReplace},
		{"property over other key", []ResourceImpact{MayReplace}, true, MayReplace},
		{"empty impacts", []ResourceImpact{"", ""}, true, WillUpdate},
	}
	for _, tt := range tests {
		if got := resourceDifference(tt.impacts, tt.otherChanged).ChangeImpact(); got != tt.want {
			t.Errorf("%s: ChangeImpact = %s, want %s", tt.name, got, tt.want)
		}
	}
	// An unchanged property's impact counts too, as upstream reduces over every property.
	r := resourceDifference([]ResourceImpact{WillReplace}, false)
	p, _ := r.Properties.Get("a")
	p.Different = false
	checkImpact(t, "an unchanged property's impact", r.ChangeImpact(), WillReplace)

	r.Import = true
	checkImpact(t, "import", r.ChangeImpact(), WillImport)

	removed := func(policy string) *ResourceDifference {
		return &ResourceDifference{Old: parse(t, `{"Type": "T", "DeletionPolicy": `+policy+`}`), HasOld: true, OldType: "T", Properties: &Collection[*Difference]{}, Other: &Collection[*Difference]{}}
	}
	for policy, want := range map[string]ResourceImpact{`"Retain"`: WillOrphan, `"RetainExceptOnCreate"`: WillOrphan, `"Delete"`: WillDestroy, `"retain"`: WillDestroy, `"Snapshot"`: WillDestroy, `["Retain"]`: WillDestroy, `null`: WillDestroy} {
		checkImpact(t, "removal with DeletionPolicy "+policy, removed(policy).ChangeImpact(), want)
	}
	imported := removed(`"Retain"`)
	imported.Import = true
	checkImpact(t, "imported removal", imported.ChangeImpact(), WillImport)
	added := &ResourceDifference{New: &Object{}, HasNew: true, NewType: "T", Properties: &Collection[*Difference]{}, Other: &Collection[*Difference]{}}
	checkImpact(t, "addition", added.ChangeImpact(), WillCreate)
}

func TestResourceDifference(t *testing.T) {
	r := resourceDifference([]ResourceImpact{WillUpdate}, false)
	if !r.IsDifferent() || !r.IsUpdate() || r.IsAddition() || r.IsRemoval() || r.TypeChanged() {
		t.Errorf("a property change: IsDifferent, IsUpdate, IsAddition, IsRemoval, TypeChanged = %t, %t, %t, %t, %t", r.IsDifferent(), r.IsUpdate(), r.IsAddition(), r.IsRemoval(), r.TypeChanged())
	}
	// Unlike a Difference, an unchanged resource isn't an update.
	same := resourceDifference(nil, false)
	if same.IsDifferent() || same.IsUpdate() {
		t.Errorf("an unchanged resource: IsDifferent = %t, IsUpdate = %t", same.IsDifferent(), same.IsUpdate())
	}
	checkCount(t, "DifferenceCount", resourceDifference([]ResourceImpact{WillUpdate, NoChange}, true).DifferenceCount(), 3)
	added := &ResourceDifference{New: &Object{}, HasNew: true, NewType: "T", Properties: &Collection[*Difference]{}, Other: &Collection[*Difference]{}}
	if !added.IsDifferent() || added.IsUpdate() || !added.IsAddition() || added.TypeChanged() {
		t.Errorf("an addition: IsDifferent, IsUpdate, IsAddition, TypeChanged = %t, %t, %t, %t", added.IsDifferent(), added.IsUpdate(), added.IsAddition(), added.TypeChanged())
	}
	changed := resourceDifference(nil, false)
	changed.NewType = "U"
	if !changed.IsDifferent() || !changed.TypeChanged() || !changed.IsUpdate() {
		t.Errorf("a type change: IsDifferent, TypeChanged, IsUpdate = %t, %t, %t", changed.IsDifferent(), changed.TypeChanged(), changed.IsUpdate())
	}
}

// Differences yields the changed properties, then the changed other keys, each sorted as JavaScript sorts strings.
func TestDifferences(t *testing.T) {
	r := &ResourceDifference{Properties: &Collection[*Difference]{}, Other: &Collection[*Difference]{}}
	for _, name := range []string{"b", "￿", "\U0001F600", "a", "same"} {
		d := newDifference("x", true, "y", true)
		if name == "same" {
			d = newDifference("x", true, "x", true)
		}
		r.Properties.Set(name, d)
	}
	r.Other.Set("Metadata", newDifference(1.0, true, 2.0, true))
	r.Other.Set("DependsOn", newDifference(nil, false, []any{"A"}, true))
	r.Other.Set("Type", newDifference("T", true, "T", true))
	got := names(r.Differences())
	if want := []string{"a", "b", "\U0001F600", "￿", "DependsOn", "Metadata"}; !slices.Equal(got, want) {
		t.Errorf("Differences = %q, want %q", got, want)
	}
	for range r.Differences() {
		break
	}
}

func TestTemplateDiffDifferenceCount(t *testing.T) {
	d := fullDiff(t, `{"Description": "a", "Resources": {"Q": {"Type": "AWS::SQS::Queue"}}}`, `{"Description": "b", "Resources": {"Q": {"Type": "AWS::SQS::Queue"}, "R": {"Type": "AWS::SQS::Queue"}}, "Other": 1}`)
	checkCount(t, "DifferenceCount", d.DifferenceCount(), 3)
	if d.IsEmpty() {
		t.Error("IsEmpty = true")
	}
	// An attribute difference counts once it is set, as upstream counts it, even if a change-set overlay clears it.
	d.Description.Different = false
	checkCount(t, "DifferenceCount with a cleared attribute", d.DifferenceCount(), 3)
}
