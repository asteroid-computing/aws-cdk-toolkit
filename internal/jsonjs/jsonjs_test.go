// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package jsonjs

import (
	"encoding/json/jsontext"
	"slices"
	"testing"
)

// The expected outputs are what Node's JSON.stringify(JSON.parse(in), undefined, 2) writes.
func TestFormat(t *testing.T) {
	tests := []struct{ in, want string }{
		{`{"b": 1, "10": true, "2": null, "a": {"z": 1, "1": 2}}`, "{\n  \"2\": null,\n  \"10\": true,\n  \"b\": 1,\n  \"a\": {\n    \"1\": 2,\n    \"z\": 1\n  }\n}"},
		{`[1.0, 1e2, 1e21, 1E-7, -0, 0.1, 12345678901234567890, 2.50]`, "[\n  1,\n  100,\n  1e+21,\n  1e-7,\n  0,\n  0.1,\n  12345678901234567000,\n  2.5\n]"},
		{`"Aé   <>& \/ \u0001 \b\f\n\r\t \" \\ 😀"`, "\"Aé   <>& / \\u0001 \\b\\f\\n\\r\\t \\\" \\\\ \U0001F600\""},
		{`{"a": 1, "b": 2, "a": 3}`, "{\n  \"a\": 3,\n  \"b\": 2\n}"},
		{`{"e": {}, "f": []}`, "{\n  \"e\": {},\n  \"f\": []\n}"},
		{`{"4294967295": 1, "4294967294": 2, "01": 3, "1": 4}`, "{\n  \"1\": 4,\n  \"4294967294\": 2,\n  \"4294967295\": 1,\n  \"01\": 3\n}"},
	}
	for _, tt := range tests {
		got, err := Format([]byte(tt.in))
		if err != nil || string(got) != tt.want {
			t.Errorf("Format(%s) = %s, %v; want\n%s", tt.in, got, err, tt.want)
		}
	}
	for _, bad := range []string{``, `{`, `{} {}`, `{"a": 1,}`} {
		if _, err := Format([]byte(bad)); err == nil {
			t.Errorf("Format(%q) succeeded", bad)
		}
	}
}

func TestObject(t *testing.T) {
	o, err := ParseObject([]byte(`{"b": 1, "a": 2}`))
	if err != nil {
		t.Fatal(err)
	}
	o.Set("a", jsontext.Value(`3`))
	o.Set("c", jsontext.Value(`4`))
	o.Set("7", jsontext.Value(`5`))
	o.Delete("b")
	o.Delete("missing")
	if got := o.Keys(); !slices.Equal(got, []string{"7", "a", "c"}) {
		t.Errorf("Keys = %q", got)
	}
	got, err := o.Format(true)
	if err != nil || string(got) != "{\n  \"7\": 5,\n  \"a\": 3,\n  \"c\": 4\n}\n" {
		t.Errorf("Format = %q, %v", got, err)
	}
	var empty Object
	if got, err := empty.Format(true); err != nil || string(got) != "{}\n" {
		t.Errorf("empty Format = %q, %v", got, err)
	}
	if _, err := ParseObject([]byte(`[]`)); err == nil {
		t.Error("ParseObject of an array succeeded")
	}
}

func TestMerge(t *testing.T) {
	tests := []struct{ dst, src, want string }{
		{`{"a": 1, "o": {"x": 1, "y": 1}}`, `{"b": 2, "o": {"y": 2, "z": 2}}`, `{"a":1,"o":{"x":1,"y":2,"z":2},"b":2}`},
		{`{"a": [1, 2]}`, `{"a": [3]}`, `{"a":[3]}`},
		{`"scalar"`, `{"a": 1}`, `{"a":1}`},
		{`{"a": 1}`, `"scalar"`, `"scalar"`},
		{``, `{"a": {"b": 1}}`, `{"a":{"b":1}}`},
		{`{"a": {"b": 1}}`, `{"a": null}`, `{"a":null}`},
	}
	for _, tt := range tests {
		got, err := Merge(jsontext.Value(tt.dst), jsontext.Value(tt.src))
		if err != nil || string(got) != tt.want {
			t.Errorf("Merge(%s, %s) = %s, %v; want %s", tt.dst, tt.src, got, err, tt.want)
		}
	}
}

func TestTruthy(t *testing.T) {
	for v, want := range map[string]bool{`true`: true, `false`: false, `null`: false, `0`: false, `-0`: false, `0.0`: false, `1`: true, `1e999`: true, `""`: false, `" "`: true, `"0"`: true, `{}`: true, `[]`: true} {
		if got := Truthy(jsontext.Value(v)); got != want {
			t.Errorf("Truthy(%s) = %v, want %v", v, got, want)
		}
	}
}
