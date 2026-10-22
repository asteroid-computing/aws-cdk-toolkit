// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json/jsontext"
	"reflect"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/toolkit"
)

func TestJSString(t *testing.T) {
	for _, tc := range []struct {
		json, want string
	}{
		{`"text"`, "text"},
		{`""`, ""},
		{`true`, "true"},
		{`false`, "false"},
		{`null`, "null"},
		{`123`, "123"},
		{`1.50`, "1.5"},
		{`-0`, "0"},
		{`1e21`, "1e+21"},
		{`0.0000001`, "1e-7"},
		{`123456789012345678901`, "123456789012345680000"},
		{`["aws", "aws-cn"]`, "aws,aws-cn"},
		{`[]`, ""},
		{`[null, 1, [2, [3, null]], {"a": 1}, true]`, ",1,2,3,,[object Object],true"},
		{`{"key": "value"}`, "[object Object]"},
	} {
		if got := jsString(jsontext.Value(tc.json)); got != tc.want {
			t.Errorf("jsString(%s) = %q, want %q", tc.json, got, tc.want)
		}
	}
	if got := jsString(nil); got != "undefined" {
		t.Errorf("jsString(nil) = %q, want undefined", got)
	}
}

func TestFlagRows(t *testing.T) {
	v := func(s string) jsontext.Value { return jsontext.Value(s) }
	got := flagRows([]toolkit.FeatureFlag{
		{Module: "m", Name: "unset", RecommendedValue: v("true")},
		{Module: "m", Name: "unconfigured", RecommendedValue: v(`["a", "b"]`), UnconfiguredBehavesLike: v(`"strong"`)},
		{Module: "n", Name: "configured", UserValue: v("false"), UnconfiguredBehavesLike: v("true")},
	})
	want := []flagRow{
		{Module: "m", Name: "unset", Recommended: "true", User: "<unset>", Effective: "false"},
		{Module: "m", Name: "unconfigured", Recommended: "a,b", User: "<unset>", Effective: "strong"},
		{Module: "n", Name: "configured", Recommended: "undefined", User: "false", Effective: "false"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("flagRows() = %+v,\nwant %+v", got, want)
	}
}
