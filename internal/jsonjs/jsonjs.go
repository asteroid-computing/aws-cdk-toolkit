// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package jsonjs reads and writes JSON as JavaScript's JSON.parse and JSON.stringify do, for files this toolkit shares with the TypeScript CLI, such as cdk.context.json.
//
// JavaScript differs from encoding/json in three ways that show in a file:
//
//   - An object's keys come in JavaScript's order: integer-like keys first, in ascending numeric order, then the rest in insertion order.
//   - A duplicate key keeps its first position and takes its last value.
//   - Numbers are written in JavaScript's form, so 1.0 is written 1 and 1e2 is written 100.
//
// Strings are written as JSON.stringify writes them, except that a lone UTF-16 surrogate escape becomes U+FFFD, where JavaScript keeps the escape.
package jsonjs

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
)

// Object is a JSON object, with its members in JavaScript's order.
// The zero value is an empty object.
type Object struct {
	keys   []string
	values map[string]jsontext.Value
}

// ParseObject parses b, which must hold a JSON object, as JSON.parse would.
func ParseObject(b []byte) (*Object, error) {
	n, err := parse(b)
	if err != nil {
		return nil, err
	}
	if n.kind != '{' {
		return nil, errors.New("not a JSON object")
	}
	o := &Object{}
	for _, m := range n.members {
		v, err := m.value.encode()
		if err != nil {
			return nil, err
		}
		o.Set(m.name, v)
	}
	return o, nil
}

// Len returns the number of members.
func (o *Object) Len() int {
	return len(o.keys)
}

// Keys returns the member names, in JavaScript's order.
func (o *Object) Keys() []string {
	return slices.Clone(o.order())
}

// Get returns the value of the named member.
func (o *Object) Get(key string) (jsontext.Value, bool) {
	v, ok := o.values[key]
	return v, ok
}

// Set sets the named member: an existing one keeps its position, and a new one goes last among the members that are not integer-like.
func (o *Object) Set(key string, v jsontext.Value) {
	if o.values == nil {
		o.values = map[string]jsontext.Value{}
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

// Format returns the object as JSON.stringify(o, undefined, 2) writes it, followed by a newline when newline is set.
func (o *Object) Format(newline bool) ([]byte, error) {
	c, err := o.compact()
	if err != nil {
		return nil, err
	}
	out, err := Format(c)
	if err != nil {
		return nil, err
	}
	if newline {
		out = append(out, '\n')
	}
	return out, nil
}

// order returns the keys in JavaScript's order.
func (o *Object) order() []string {
	return Order(o.keys)
}

// Order returns keys, given in insertion order, in the order JavaScript gives an object's keys: integer-like keys first, in ascending order, then the others in insertion order.
func Order(keys []string) []string {
	var ints, others []string
	for _, k := range keys {
		if isArrayIndex(k) {
			ints = append(ints, k)
		} else {
			others = append(others, k)
		}
	}
	slices.SortFunc(ints, func(a, b string) int {
		if len(a) != len(b) {
			return len(a) - len(b)
		}
		return strings.Compare(a, b)
	})
	return append(ints, others...)
}

// Format returns v as JSON.stringify(JSON.parse(v), undefined, 2) writes it, with no final newline.
func Format(v []byte) ([]byte, error) {
	n, err := parse(v)
	if err != nil {
		return nil, err
	}
	out, err := n.encode()
	if err != nil {
		return nil, err
	}
	return Stringify(out, "  ")
}

// Stringify returns v, compact JSON whose objects already have their members in JavaScript's order, as JSON.stringify(JSON.parse(v), undefined, indent) writes it, with no final newline.
// An empty indent writes it compactly, as JSON.stringify(JSON.parse(v)) does.
func Stringify(v jsontext.Value, indent string) ([]byte, error) {
	out := slices.Clone(v)
	opts := []jsontext.Options{jsontext.CanonicalizeRawFloats(true), jsontext.CanonicalizeRawInts(true), jsontext.AllowInvalidUTF8(true)}
	if indent != "" {
		opts = append(opts, jsontext.WithIndent(indent))
	}
	if err := out.Format(opts...); err != nil {
		return nil, err
	}
	return out, nil
}

// Merge returns src merged into dst, as upstream's deepMerge merges a later settings layer into an earlier one.
// When both are objects, their members merge recursively; otherwise src replaces dst.
func Merge(dst, src jsontext.Value) (jsontext.Value, error) {
	if src.Kind() != '{' {
		return src, nil
	}
	s, err := ParseObject(src)
	if err != nil {
		return nil, err
	}
	d := &Object{}
	if dst.Kind() == '{' {
		if d, err = ParseObject(dst); err != nil {
			return nil, err
		}
	}
	for _, k := range s.keys {
		existing, _ := d.Get(k)
		merged, err := Merge(existing, s.values[k])
		if err != nil {
			return nil, err
		}
		d.Set(k, merged)
	}
	return d.compact()
}

// compact returns the object as compact JSON, in JavaScript's order.
func (o *Object) compact() (jsontext.Value, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range o.order() {
		if i > 0 {
			b.WriteByte(',')
		}
		name, err := jsontext.AppendQuote(nil, k)
		if err != nil {
			return nil, err
		}
		b.Write(name)
		b.WriteByte(':')
		b.Write(o.values[k])
	}
	b.WriteByte('}')
	return jsontext.Value(b.Bytes()), nil
}

// Truthy reports whether v is truthy as JavaScript judges a value: anything but false, null, 0 and the empty string.
func Truthy(v jsontext.Value) bool {
	switch v.Kind() {
	case 'f', 'n', 0:
		return false
	case '0':
		f, err := strconv.ParseFloat(string(v), 64)
		return err != nil || f != 0 // out of range is Infinity, which is truthy
	case '"':
		return len(bytes.TrimSpace(v)) > 2
	}
	return true
}

// node is a parsed JSON value: an object, with its members in source order, an array, or a scalar.
type node struct {
	kind    jsontext.Kind
	raw     jsontext.Value // for a scalar
	members []member       // for an object, duplicates collapsed
	elems   []*node        // for an array
}

type member struct {
	name  string
	value *node
}

func parse(b []byte) (*node, error) {
	d := jsontext.NewDecoder(bytes.NewReader(b), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	n, err := parseNode(d)
	if err != nil {
		return nil, err
	}
	if _, err := d.ReadToken(); err != io.EOF {
		return nil, errors.New("trailing data after JSON value")
	}
	return n, nil
}

func parseNode(d *jsontext.Decoder) (*node, error) {
	switch d.PeekKind() {
	case '{':
		if _, err := d.ReadToken(); err != nil {
			return nil, err
		}
		n := &node{kind: '{'}
		index := map[string]int{}
		for d.PeekKind() != '}' {
			tok, err := d.ReadToken()
			if err != nil {
				return nil, err
			}
			name := tok.String()
			v, err := parseNode(d)
			if err != nil {
				return nil, err
			}
			if i, ok := index[name]; ok {
				n.members[i].value = v
			} else {
				index[name] = len(n.members)
				n.members = append(n.members, member{name, v})
			}
		}
		_, err := d.ReadToken()
		return n, err
	case '[':
		if _, err := d.ReadToken(); err != nil {
			return nil, err
		}
		n := &node{kind: '['}
		for d.PeekKind() != ']' {
			e, err := parseNode(d)
			if err != nil {
				return nil, err
			}
			n.elems = append(n.elems, e)
		}
		_, err := d.ReadToken()
		return n, err
	}
	v, err := d.ReadValue()
	if err != nil {
		return nil, err
	}
	return &node{kind: v.Kind(), raw: slices.Clone(v)}, nil
}

// encode returns n as compact JSON, with every object's members in JavaScript's order.
func (n *node) encode() (jsontext.Value, error) {
	switch n.kind {
	case '{':
		o := &Object{}
		for _, m := range n.members {
			v, err := m.value.encode()
			if err != nil {
				return nil, err
			}
			o.Set(m.name, v)
		}
		return o.compact()
	case '[':
		var b bytes.Buffer
		b.WriteByte('[')
		for i, e := range n.elems {
			if i > 0 {
				b.WriteByte(',')
			}
			v, err := e.encode()
			if err != nil {
				return nil, err
			}
			b.Write(v)
		}
		b.WriteByte(']')
		return jsontext.Value(b.Bytes()), nil
	}
	return n.raw, nil
}

// isArrayIndex reports whether s is a JavaScript array index, which JavaScript orders before an object's other keys: the canonical decimal form of an integer from 0 to 2^32-2.
func isArrayIndex(s string) bool {
	if s == "" || (len(s) > 1 && s[0] == '0') {
		return false
	}
	n, err := strconv.ParseUint(s, 10, 64)
	return err == nil && n < 1<<32-1
}
