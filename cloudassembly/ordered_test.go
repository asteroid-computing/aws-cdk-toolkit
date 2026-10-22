// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cloudassembly

import (
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"
)

func TestOrderedMapKeepsOrder(t *testing.T) {
	const in = `{"zebra":1,"apple":2,"10":3,"2":4}`
	var m OrderedMap[int]
	if err := json.Unmarshal([]byte(in), &m); err != nil {
		t.Fatal(err)
	}
	if got, want := slices.Collect(m.Keys()), []string{"zebra", "apple", "10", "2"}; !slices.Equal(got, want) {
		t.Errorf("Keys() = %q, want file order %q", got, want)
	}
	if v, ok := m.Get("apple"); !ok || v != 2 {
		t.Errorf(`Get("apple") = %d, %v; want 2, true`, v, ok)
	}
	if _, ok := m.Get("missing"); ok {
		t.Error(`Get("missing") found a member`)
	}

	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != in {
		t.Errorf("Marshal = %s, want %s", out, in)
	}
}

func TestOrderedMapSet(t *testing.T) {
	var m OrderedMap[string]
	m.Set("b", "1")
	m.Set("a", "2")
	m.Set("b", "3")
	if got, want := slices.Collect(m.Keys()), []string{"b", "a"}; !slices.Equal(got, want) {
		t.Errorf("Keys() = %q, want %q: replacing a value keeps its place", got, want)
	}
	var values []string
	for _, v := range m.All() {
		values = append(values, v)
	}
	if want := []string{"3", "2"}; !slices.Equal(values, want) {
		t.Errorf("All() values = %q, want %q", values, want)
	}
	if m.Len() != 2 {
		t.Errorf("Len() = %d, want 2", m.Len())
	}
}

func TestOrderedMapEmptyAndNull(t *testing.T) {
	type wrapper struct {
		M OrderedMap[int] `json:"m,omitzero"`
	}
	for _, tt := range []struct{ in, out string }{
		{`{}`, `{}`},             // absent stays absent
		{`{"m":null}`, `{}`},     // null is an empty map, left out
		{`{"m":{}}`, `{"m":{}}`}, // an empty object is kept
		{`{"m":{"a":1}}`, `{"m":{"a":1}}`},
	} {
		var w wrapper
		if err := json.Unmarshal([]byte(tt.in), &w); err != nil {
			t.Errorf("Unmarshal(%s): %v", tt.in, err)
			continue
		}
		// Marshal a value, not a pointer: the map must still encode as an object when it is not addressable.
		out, err := json.Marshal(w)
		if err != nil {
			t.Errorf("Marshal after %s: %v", tt.in, err)
			continue
		}
		if string(out) != tt.out {
			t.Errorf("round trip of %s = %s, want %s", tt.in, out, tt.out)
		}
	}
}

func TestOrderedMapErrors(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{`{"a":1,"a":2}`, "duplicate"},
		{`[1,2]`, "want an object"},
		{`{"a":"x"}`, "JSON string into Go int"}, // json/v2 varies its wording on purpose, so match past the verb
	} {
		var m OrderedMap[int]
		if err := json.Unmarshal([]byte(tt.in), &m); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("Unmarshal(%s) error = %v, want one containing %q", tt.in, err, tt.want)
		}
	}
}
