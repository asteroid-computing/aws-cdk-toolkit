// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfntemplate

import (
	"encoding/json/v2"
	"math"
	"os"
	"slices"
	"testing"
)

// oracle is what testdata/js/oracle.mjs writes: Number(s) for each string, written as String does, with negative zero as "-0", and the strings in the order the default sort gives.
type oracle struct {
	Number [][2]string `json:"number"`
	Sort   []string    `json:"sort"`
}

func readOracle(t *testing.T) oracle {
	t.Helper()
	b, err := os.ReadFile("testdata/js/oracle.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var o oracle
	if err := json.Unmarshal(b, &o); err != nil {
		t.Fatal(err)
	}
	return o
}

// oracleNumber returns f as the oracle writes it: as JavaScript's String(f) does, but with negative zero as "-0".
func oracleNumber(f float64) string {
	if f == 0 && math.Signbit(f) {
		return "-0"
	}
	return jsNumberString(f)
}

// StringToNumber agrees with Node's Number(s) on every string in the oracle's table; regenerate it with oracle.mjs.
func TestStringToNumber(t *testing.T) {
	rows := readOracle(t).Number
	if len(rows) < 100 {
		t.Fatalf("the oracle has %d rows", len(rows))
	}
	for _, row := range rows {
		if got := oracleNumber(StringToNumber(row[0])); got != row[1] {
			t.Errorf("StringToNumber(%q) = %s, want %s", row[0], got, row[1])
		}
	}
}

// CompareStrings sorts as Node's default sort does; regenerate the oracle with oracle.mjs.
func TestCompareStrings(t *testing.T) {
	want := readOracle(t).Sort
	got := slices.Clone(want)
	slices.Reverse(got)
	slices.SortStableFunc(got, CompareStrings)
	if !slices.Equal(got, want) {
		t.Errorf("sorted = %q\nwant %q", got, want)
	}
	for _, tt := range []struct {
		a, b string
		want int
	}{
		{"a", "a", 0},
		{"a", "b", -1},
		{"b", "a", 1},
		{"\U0001F600", "￿", -1},
		{"￿", "\U0001F600", 1},
		{"", "a", -1},
	} {
		if got := CompareStrings(tt.a, tt.b); got != tt.want {
			t.Errorf("CompareStrings(%q, %q) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
	}
}

func TestClone(t *testing.T) {
	v, err := ParseJSON([]byte(`{"b": [1, {"c": "d"}], "2": null, "a": {"x": [true]}}`))
	if err != nil {
		t.Fatal(err)
	}
	before, _ := FormatJSON(v, "")
	c := Clone(v)
	if got, _ := FormatJSON(c, ""); string(got) != string(before) {
		t.Fatalf("Clone = %s, want %s", got, before)
	}
	// Changing the copy at every depth leaves the original as it was.
	o := c.(*Object)
	b, _ := o.Get("b")
	b.([]any)[0] = 2.0
	inner := b.([]any)[1].(*Object)
	inner.Set("c", "changed")
	inner.Set("e", "added")
	a, _ := o.Get("a")
	x, _ := a.(*Object).Get("x")
	x.([]any)[0] = false
	o.Delete("2")
	o.Set("z", 1.0)
	if got, _ := FormatJSON(v, ""); string(got) != string(before) {
		t.Errorf("after changing the clone, the original is %s, want %s", got, before)
	}
	if got := o.Keys(); !slices.Equal(got, []string{"b", "a", "z"}) {
		t.Errorf("clone's Keys = %q", got)
	}
	if got := Clone(nil); got != nil {
		t.Errorf("Clone(nil) = %v", got)
	}
	if got := Clone((*Object)(nil)); got.(*Object) != nil {
		t.Errorf("Clone of a nil *Object = %v", got)
	}
}

// MarshalJSON writes an Object as FormatJSON does, members in JavaScript's order, wherever encoding/json meets it.
func TestObjectMarshalJSON(t *testing.T) {
	v, err := ParseJSON([]byte(`{"b": 1.0, "10": [true, null], "2": {"z": "s", "a": 1e2}}`))
	if err != nil {
		t.Fatal(err)
	}
	payload := struct {
		Template any     `json:"template"`
		Nil      *Object `json:"nil"`
	}{Template: v}
	got, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"template":{"2":{"z":"s","a":100},"10":[true,null],"b":1},"nil":null}`; string(got) != want {
		t.Errorf("json.Marshal = %s, want %s", got, want)
	}
	if got, err := (*Object)(nil).MarshalJSON(); err != nil || string(got) != "null" {
		t.Errorf("MarshalJSON of a nil *Object = %s, %v; want null", got, err)
	}
}
