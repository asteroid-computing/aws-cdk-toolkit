// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

import (
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// renderIntrinsics turns the CloudFormation intrinsics in v into text a person can read, as upstream's renderIntrinsics does, for the IAM and security-group extraction, its only user.
//
// A {"Ref": id} becomes "${id}", a {"Fn::GetAtt": [id, attr]} becomes "${id.attr}", a Fn::Join over a literal list is evaluated, a {"Ref": "AWS::NoValue"} is dropped from lists and objects, and any other intrinsic is written as JSON.stringify writes it, its arguments rendered.
// It reports false where upstream returns undefined: when v is {"Ref": "AWS::NoValue"}.
// Fn::GetAtt and Fn::Join of null read null as holding nothing, as of any other value without the elements they read, where upstream throws a TypeError (see jsIndex, J.4-D10).
func renderIntrinsics(v any) (any, bool) {
	if isNoValue(v) {
		return nil, false
	}
	switch v := v.(type) {
	case []any:
		return renderList(v), true
	case *Object:
		if fn, args, ok := intrinsic(v); ok {
			return renderIntrinsic(fn, args), true
		}
		r := &Object{}
		for _, k := range v.Keys() {
			e, _ := v.Get(k)
			if isNoValue(e) {
				continue
			}
			re, _ := renderIntrinsics(e)
			r.Set(k, re)
		}
		return r, true
	}
	return v, true
}

// renderList renders a list's elements, dropping each {"Ref": "AWS::NoValue"}.
func renderList(l []any) []any {
	r := []any{}
	for _, e := range l {
		if isNoValue(e) {
			continue
		}
		re, _ := renderIntrinsics(e)
		r = append(r, re)
	}
	return r
}

// renderIntrinsic renders one intrinsic function, as upstream's renderIntrinsics does once getIntrinsic has found it.
// Ref and Fn::GetAtt write their arguments as JavaScript concatenates them, unrendered, so a non-string reads as String writes it and a missing element of Fn::GetAtt's as "undefined".
func renderIntrinsic(fn string, args any) string {
	switch fn {
	case "Ref":
		return "${" + cfntemplate.ToString(args) + "}"
	case "Fn::GetAtt":
		id, hasID := jsIndex(args, 0)
		attr, hasAttr := jsIndex(args, 1)
		return "${" + concatString(id, hasID) + "." + concatString(attr, hasAttr) + "}"
	case "Fn::Join":
		separator, hasSeparator := jsIndex(args, 0)
		list, hasList := jsIndex(args, 1)
		return unFnJoin(separator, hasSeparator, list, hasList)
	}
	r, has := renderIntrinsics(args)
	return stringifyIntrinsic(fn, r, has)
}

// unFnJoin evaluates Fn::Join when its list is a literal list, as upstream's unCloudFormationFnJoin does: a missing separator joins with ",", as JavaScript's join does, and a null element is written as nothing.
// Otherwise it writes the intrinsic as JSON, its missing arguments as null.
func unFnJoin(separator any, hasSeparator bool, list any, hasList bool) string {
	if l, ok := list.([]any); ok {
		r := renderList(l)
		sep := ","
		if hasSeparator {
			sep = cfntemplate.ToString(separator)
		}
		s := make([]string, len(r))
		for i, e := range r {
			if e != nil {
				s[i] = cfntemplate.ToString(e)
			}
		}
		return strings.Join(s, sep)
	}
	// A missing argument is undefined, which renderIntrinsics keeps and JSON.stringify writes in a list as null.
	return stringifyIntrinsic("Fn::Join", renderList([]any{separator, list}), true)
}

// stringifyIntrinsic writes {fn: args} as JSON.stringify does; when args is missing, the member is left out, as JSON.stringify leaves out undefined.
func stringifyIntrinsic(fn string, args any, has bool) string {
	o := &Object{}
	if has {
		o.Set(fn, args)
	}
	// A rendered template value always formats.
	b, _ := cfntemplate.FormatJSON(o, "")
	return string(b)
}

// concatString returns v as JavaScript's + writes it into a string: a missing value as "undefined", and anything else as String writes it.
func concatString(v any, has bool) string {
	if !has {
		return "undefined"
	}
	return cfntemplate.ToString(v)
}

// intrinsic reports whether o is an intrinsic function, a one-member object whose key is Ref or starts with "Fn::", as upstream's getIntrinsic does, and returns its name and arguments.
func intrinsic(o *Object) (fn string, args any, ok bool) {
	if o.Len() != 1 {
		return "", nil, false
	}
	k := o.Keys()[0]
	if k != "Ref" && !strings.HasPrefix(k, "Fn::") {
		return "", nil, false
	}
	args, _ = o.Get(k)
	return k, args, true
}

// isNoValue reports whether v is {"Ref": "AWS::NoValue"}.
func isNoValue(v any) bool {
	o, ok := v.(*Object)
	if !ok || o == nil {
		return false
	}
	fn, args, ok := intrinsic(o)
	return ok && fn == "Ref" && args == "AWS::NoValue"
}

// jsIndex returns v[i] as JavaScript reads it, and whether it is defined: a list's element, a string's UTF-16 code unit as a string, or an object's member named i.
// Anything else, null included, has no elements.
//
// J.4-D10 fixes an upstream defect (#74): reading an element of null throws a TypeError in JavaScript, so upstream's diff of a template holding Fn::GetAtt or Fn::Join of null fails; here null holds nothing, so Fn::GetAtt of null is "${undefined.undefined}" and Fn::Join of null is written as {"Fn::Join":[null,null]}, as for any other value without elements.
func jsIndex(v any, i int) (any, bool) {
	switch v := v.(type) {
	case []any:
		if i < len(v) {
			return v[i], true
		}
	case string:
		if u := utf16.Encode([]rune(v)); i < len(u) {
			return string(utf16.Decode(u[i : i+1])), true
		}
	case *Object:
		return v.Get(strconv.Itoa(i))
	}
	return nil, false
}
