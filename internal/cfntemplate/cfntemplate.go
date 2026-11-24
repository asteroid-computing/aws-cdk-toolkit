// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package cfntemplate holds CloudFormation templates as values, and reads and writes them as upstream does.
//
// Upstream has no template type: a template is whatever JSON.parse returns, a plain JavaScript object.
// This package gives templates the same behaviour, so that deploy, diff and the reports of Synth see what upstream's code sees:
//
//   - A value is nil (JSON's null), a bool, a float64, a string, a []any, or an [*Object]; nothing else is a template value, and [FormatJSON] fails on anything else.
//   - Numbers are float64, as JavaScript's are, rather than json.Number: 1.0 and 1 are the same value and are both written 1, and integers beyond 2^53 lose precision, as they do in the CDK CLI.
//     Every user of a template, diff above all, needs JavaScript's semantics, which a number's text would make each of them reimplement.
//   - An object is an [*Object], whose members are in JavaScript's order: integer-like keys first, in ascending order, then the rest in insertion order.
//     A duplicate key keeps its first position and takes its last value.
//     A member that is missing, which JavaScript reads as undefined, differs from one holding nil, which is null.
//   - [ParseJSON] and [FormatJSON] read and write JSON as JSON.parse and JSON.stringify do, with the key order and number formatting of internal/jsonjs.
//     Strings are as JSON.stringify writes them, except that a lone UTF-16 surrogate escape becomes U+FFFD, where JavaScript keeps the escape.
//   - [ParseYAML] reads YAML or JSON as upstream's deserializeStructure does, with CloudFormation's short-form tags, using go.yaml.in/yaml/v4's node API; [FormatYAML] writes YAML as upstream's toYAML does, byte for byte, with an emitter of its own that mirrors the stringifier of upstream's yaml package at 2.9.1, since no Go library writes what that package writes.
//   - [StringToNumber], [CompareStrings], [Clone] and [ToString] are the JavaScript the diff's rules are written in: Number(string), the default sort's order of strings, a deep copy, and String(v) (EJ-4).
//     [Object.MarshalJSON] writes an object as [FormatJSON] does, so that a template value in a payload encodes as the template it is (EJ-2).
//     Their tests compare them with Node, through testdata/js/oracle.mjs and tostring.mjs and the tables they write.
//
// [Object] is a separate type from internal/jsonjs's, whose members hold raw JSON: settings files such as cdk.context.json are merged and written back without being decoded, while a template's values are compared, rewritten and written as YAML, which needs them decoded.
// Both share jsonjs's key order.
package cfntemplate

import (
	"slices"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/jsonjs"
)

// Object is a JSON object in a template, with its members in JavaScript's order.
// The zero value is an empty object.
type Object struct {
	keys   []string // in insertion order
	values map[string]any
}

// Len returns the number of members.
func (o *Object) Len() int {
	return len(o.keys)
}

// Keys returns the member names, in JavaScript's order.
func (o *Object) Keys() []string {
	return jsonjs.Order(o.keys)
}

// Get returns the value of the named member, and whether there is one.
func (o *Object) Get(key string) (any, bool) {
	v, ok := o.values[key]
	return v, ok
}

// Set sets the named member: an existing one keeps its position, and a new one goes last among the members that are not integer-like.
func (o *Object) Set(key string, v any) {
	if o.values == nil {
		o.values = map[string]any{}
	}
	if _, ok := o.values[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.values[key] = v
}

// Delete removes the named member, if there is one.
func (o *Object) Delete(key string) {
	if _, ok := o.values[key]; !ok {
		return
	}
	delete(o.values, key)
	o.keys = slices.DeleteFunc(o.keys, func(k string) bool { return k == key })
}
