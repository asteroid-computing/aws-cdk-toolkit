// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfntemplate

import (
	"bytes"
	"encoding/json/jsontext"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
)

// The expected outputs are what Node writes for JSON.stringify(JSON.parse(in)), with an indent of "", " " and "  ".
func TestFormatJSON(t *testing.T) {
	tests := []struct{ in, compact, one, two string }{
		{`{"b": 1, "10": true, "2": null, "a": {"z": 1, "1": 2}}`, `{"2":null,"10":true,"b":1,"a":{"1":2,"z":1}}`, "{\n \"2\": null,\n \"10\": true,\n \"b\": 1,\n \"a\": {\n  \"1\": 2,\n  \"z\": 1\n }\n}", "{\n  \"2\": null,\n  \"10\": true,\n  \"b\": 1,\n  \"a\": {\n    \"1\": 2,\n    \"z\": 1\n  }\n}"},
		{`[1.0, 1e2, 1e21, 1E-7, -0, 0.1, 12345678901234567890, 2.50, 1e400, -1e400, 5e-324, 1e-400]`, `[1,100,1e+21,1e-7,0,0.1,12345678901234567000,2.5,null,null,5e-324,0]`, "[\n 1,\n 100,\n 1e+21,\n 1e-7,\n 0,\n 0.1,\n 12345678901234567000,\n 2.5,\n null,\n null,\n 5e-324,\n 0\n]", "[\n  1,\n  100,\n  1e+21,\n  1e-7,\n  0,\n  0.1,\n  12345678901234567000,\n  2.5,\n  null,\n  null,\n  5e-324,\n  0\n]"},
		{`"Aé   <>& \/ \u0001 \b\f\n\r\t \" \\ 😀"`, "\"Aé   <>& / \\u0001 \\b\\f\\n\\r\\t \\\" \\\\ \U0001F600\"", "\"Aé   <>& / \\u0001 \\b\\f\\n\\r\\t \\\" \\\\ \U0001F600\"", "\"Aé   <>& / \\u0001 \\b\\f\\n\\r\\t \\\" \\\\ \U0001F600\""},
		{`{"a": 1, "b": 2, "a": 3}`, `{"a":3,"b":2}`, "{\n \"a\": 3,\n \"b\": 2\n}", "{\n  \"a\": 3,\n  \"b\": 2\n}"},
		{`{"e": {}, "f": [], "g": [[]]}`, `{"e":{},"f":[],"g":[[]]}`, "{\n \"e\": {},\n \"f\": [],\n \"g\": [\n  []\n ]\n}", "{\n  \"e\": {},\n  \"f\": [],\n  \"g\": [\n    []\n  ]\n}"},
		{`{"4294967295": 1, "4294967294": 2, "01": 3, "1": 4}`, `{"1":4,"4294967294":2,"4294967295":1,"01":3}`, "{\n \"1\": 4,\n \"4294967294\": 2,\n \"4294967295\": 1,\n \"01\": 3\n}", "{\n  \"1\": 4,\n  \"4294967294\": 2,\n  \"4294967295\": 1,\n  \"01\": 3\n}"},
		{` true `, `true`, `true`, `true`},
	}
	for _, tt := range tests {
		v, err := ParseJSON([]byte(tt.in))
		if err != nil {
			t.Errorf("ParseJSON(%s): %v", tt.in, err)
			continue
		}
		for _, f := range []struct{ indent, want string }{{"", tt.compact}, {" ", tt.one}, {"  ", tt.two}} {
			if got, err := FormatJSON(v, f.indent); err != nil || string(got) != f.want {
				t.Errorf("FormatJSON(ParseJSON(%s), %q) = %s, %v; want\n%s", tt.in, f.indent, got, err, f.want)
			}
		}
	}
}

func TestParseJSON(t *testing.T) {
	v, err := ParseJSON([]byte(`{"n": null, "b": [false, 0.30000000000000004, "s"], "o": {"x": 1}}`))
	if err != nil {
		t.Fatal(err)
	}
	o := v.(*Object)
	if got := o.Keys(); !slices.Equal(got, []string{"n", "b", "o"}) {
		t.Errorf("Keys = %q", got)
	}
	if n, ok := o.Get("n"); !ok || n != nil {
		t.Errorf(`Get("n") = %v, %t; want nil, true`, n, ok)
	}
	if _, ok := o.Get("missing"); ok {
		t.Error(`Get("missing") found a member`)
	}
	if b, _ := o.Get("b"); !slices.Equal(b.([]any), []any{false, 0.30000000000000004, "s"}) {
		t.Errorf(`Get("b") = %v`, b)
	}
	inf, err := ParseJSON([]byte(`-1e400`))
	if err != nil || !math.IsInf(inf.(float64), -1) {
		t.Errorf("ParseJSON(-1e400) = %v, %v; want -Inf", inf, err)
	}
	for _, bad := range []string{``, `{`, `{} {}`, `{"a": 1,}`, `[1,]`, `NaN`, `"\x00"`} {
		if _, err := ParseJSON([]byte(bad)); err == nil {
			t.Errorf("ParseJSON(%q) succeeded", bad)
		}
	}
}

func TestObject(t *testing.T) {
	var o Object
	o.Set("b", 1.0)
	o.Set("a", 2.0)
	o.Set("b", 3.0)
	o.Set("7", nil)
	o.Delete("a")
	o.Delete("missing")
	if got := o.Keys(); !slices.Equal(got, []string{"7", "b"}) || o.Len() != 2 {
		t.Errorf("Keys = %q, Len = %d", got, o.Len())
	}
	got, err := FormatJSON(&o, "")
	if err != nil || string(got) != `{"7":null,"b":3}` {
		t.Errorf("FormatJSON = %s, %v", got, err)
	}
	if got, err := FormatJSON(&Object{}, "  "); err != nil || string(got) != "{}" {
		t.Errorf("FormatJSON of an empty object = %s, %v", got, err)
	}
}

func TestFormatJSONRejectsOtherValues(t *testing.T) {
	for _, v := range []any{1, map[string]any{}, []string{"a"}, []any{struct{}{}}} {
		if got, err := FormatJSON(v, ""); err == nil {
			t.Errorf("FormatJSON(%#v) = %s; want an error", v, got)
		}
	}
}

// handFormatted are the fixture templates that JSON.stringify didn't write: upstream wrote some objects on one line, as { "Ref": "X" }.
// They are compared with the whitespace between tokens removed.
var handFormatted = []string{
	"testdata/nested-stack-templates/one-lambda-version-stack.nested.template.json",
	"testdata/nested-stack-templates/one-output-one-param-stack.nested.template.json",
	"testdata/nested-stack-templates/one-output-stack.nested.template.json",
}

// The fixture templates are written as JSON.stringify writes them: aws-cdk-lib's with an indent of one space and no final newline, and most of upstream's hand-written ones with two spaces and a newline.
// Each must come back byte for byte, in the indent it was written with, or for those in handFormatted, token for token.
func TestFixtureTemplatesRoundTrip(t *testing.T) {
	templates := fixtures.Templates(t)
	tested := 0
	for name, b := range templates {
		if len(b) == 0 {
			continue // upstream's cloud-assembly-api fixtures have empty templates, which nothing reads
		}
		tested++
		t.Run(name, func(t *testing.T) {
			v, err := ParseJSON(b)
			if err != nil {
				t.Fatal(err)
			}
			indent, newline := layout(b)
			want := b
			if slices.Contains(handFormatted, name) {
				indent, newline = "", false
				compact := jsontext.Value(slices.Clone(b))
				if err := compact.Compact(); err != nil {
					t.Fatal(err)
				}
				want = compact
			}
			got, err := FormatJSON(v, indent)
			if err != nil {
				t.Fatal(err)
			}
			if newline {
				got = append(got, '\n')
			}
			if !bytes.Equal(got, want) {
				t.Errorf("round trip with indent %q differs:\n%s", indent, firstDifference(got, want))
			}
		})
	}
	if tested < 40 {
		t.Errorf("round-tripped %d of %d fixture templates; want at least 40", tested, len(templates))
	}
}

// layout returns the indent a JSON object was written with, taken from its first member, and whether it ends with a newline.
func layout(b []byte) (string, bool) {
	newline := bytes.HasSuffix(b, []byte("\n"))
	rest, ok := bytes.CutPrefix(b, []byte("{\n"))
	if !ok {
		return "", newline
	}
	return string(rest[:len(rest)-len(bytes.TrimLeft(rest, " \t"))]), newline
}

// firstDifference describes where got and want first differ.
func firstDifference(got, want []byte) string {
	i := 0
	for i < len(got) && i < len(want) && got[i] == want[i] {
		i++
	}
	start := max(0, i-60)
	return "got:  " + string(got[start:min(len(got), i+60)]) + "\nwant: " + string(want[start:min(len(want), i+60)])
}

func TestReadTemplateFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	o, err := ReadTemplateFile(write("ok.json", `{"Resources": {}}`))
	if err != nil || !slices.Equal(o.Keys(), []string{"Resources"}) {
		t.Errorf("ReadTemplateFile = %v, %v", o, err)
	}
	for _, p := range []string{write("array.json", `[]`), write("bad.json", `{`), filepath.Join(dir, "missing.json")} {
		if _, err := ReadTemplateFile(p); err == nil {
			t.Errorf("ReadTemplateFile(%s) succeeded", filepath.Base(p))
		}
	}
}
