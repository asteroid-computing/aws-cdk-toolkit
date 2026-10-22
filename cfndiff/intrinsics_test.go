// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

// The first nine tests in this file are ported from upstream's packages/@aws-cdk/cloudformation-diff/test/render-intrinsics.test.ts at the pinned commit, which J.4-D5 moves from J.5 to J.4; each names its upstream test.

import (
	"os"
	"strings"
	"testing"
)

// render renders a value written as JSON, writing the result as JSON, or "undefined" where upstream returns undefined.
func render(t *testing.T, s string) string {
	t.Helper()
	v, has := renderIntrinsics(parse(t, s))
	if !has {
		return "undefined"
	}
	return format(t, v)
}

func checkRender(t *testing.T, in, want string) {
	t.Helper()
	if got := render(t, in); got != want {
		t.Errorf("renderIntrinsics(%s) = %s, want %s", in, got, want)
	}
}

// render-intrinsics.test.ts: "resolves Ref".
func TestRenderResolvesRef(t *testing.T) {
	checkRender(t, `{"Ref": "SomeLogicalId"}`, `"${SomeLogicalId}"`)
}

// render-intrinsics.test.ts: "resolves Fn::GetAtt".
func TestRenderResolvesGetAtt(t *testing.T) {
	checkRender(t, `{"Fn::GetAtt": ["SomeLogicalId", "Attribute"]}`, `"${SomeLogicalId.Attribute}"`)
}

// render-intrinsics.test.ts: "resolves Fn::Join".
func TestRenderResolvesJoin(t *testing.T) {
	checkRender(t, `{"Fn::Join": ["/", ["a", "b", "c"]]}`, `"a/b/c"`)
}

// render-intrinsics.test.ts: "removes AWS::NoValue from Fn::Join".
func TestRenderRemovesNoValueFromJoin(t *testing.T) {
	checkRender(t, `{"Fn::Join": ["/", ["a", {"Ref": "AWS::NoValue"}, "b", "c"]]}`, `"a/b/c"`)
}

// render-intrinsics.test.ts: "does not resolve Fn::Join if the second argument is not a list literal".
func TestRenderJoinOfNonList(t *testing.T) {
	checkRender(t, `{"Fn::Join": ["/", {"Ref": "ListParameter"}]}`, `"{\"Fn::Join\":[\"/\",\"${ListParameter}\"]}"`)
}

// render-intrinsics.test.ts: "deep resolves intrinsics in object".
func TestRenderDeepInObject(t *testing.T) {
	checkRender(t, `{"Deeper1": {"Ref": "SomeLogicalId"}, "Deeper2": "Do not replace"}`, `{"Deeper1":"${SomeLogicalId}","Deeper2":"Do not replace"}`)
}

// render-intrinsics.test.ts: "deep resolves intrinsics in array".
func TestRenderDeepInArray(t *testing.T) {
	checkRender(t, `[{"Ref": "SomeLogicalId"}, "Do not replace"]`, `["${SomeLogicalId}","Do not replace"]`)
}

// render-intrinsics.test.ts: "removes NoValue from object".
func TestRenderRemovesNoValueFromObject(t *testing.T) {
	checkRender(t, `{"Deeper1": {"Ref": "SomeLogicalId"}, "Deeper2": {"Ref": "AWS::NoValue"}}`, `{"Deeper1":"${SomeLogicalId}"}`)
}

// render-intrinsics.test.ts: "removes NoValue from array".
func TestRenderRemovesNoValueFromArray(t *testing.T) {
	checkRender(t, `[{"Ref": "SomeLogicalId"}, {"Ref": "AWS::NoValue"}]`, `["${SomeLogicalId}"]`)
}

// d10Renders are the oracle's rows on which upstream's renderIntrinsics throws a TypeError, reading an element of null, and the fixed answer, which reads null as holding nothing (see jsIndex, J.4-D10).
var d10Renders = map[string]string{
	`{"Fn::GetAtt": null}`:      `"${undefined.undefined}"`,
	`{"Fn::Join": null}`:        `"{\"Fn::Join\":[null,null]}"`,
	`[{"Fn::GetAtt": null}]`:    `["${undefined.undefined}"]`,
	`{"a": {"Fn::Join": null}}`: `{"a":"{\"Fn::Join\":[null,null]}"}`,
}

// renderIntrinsics agrees with upstream's on every value in the oracle's table, which runs upstream's own code under Node; regenerate it with render.mjs.
// The table holds the language's conversions J.4-D10 mirrors: String of a non-string Ref, an object inside Fn::Join, a missing Fn::GetAtt attribute, a string indexed as Fn::GetAtt's list.
// The table is upstream's answer, unfixed: on the rows in d10Renders, where upstream throws, the fixed answer is expected instead.
func TestRenderMatchesUpstream(t *testing.T) {
	b, err := os.ReadFile("testdata/security/render.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	rows := parse(t, string(b)).([]any)
	if len(rows) < 30 {
		t.Fatalf("the oracle has %d rows", len(rows))
	}
	for _, row := range rows {
		r := row.([]any)
		in, want := r[0].(string), r[1].(string)
		if fixed, ok := d10Renders[in]; ok {
			if !strings.HasPrefix(want, "TypeError: ") {
				t.Errorf("upstream renders %s as %s, not a TypeError; remove it from d10Renders", in, want)
			}
			want = fixed
		}
		v, has := renderIntrinsics(parse(t, in))
		got := "undefined"
		if has {
			got = format(t, v)
		}
		if got != want {
			t.Errorf("renderIntrinsics(%s) = %s, want %s", in, got, want)
		}
	}
}
