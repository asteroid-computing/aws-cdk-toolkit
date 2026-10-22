// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cloudassembly

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"iter"
)

// OrderedMap is a JSON object that keeps its members in order.
// The manifests use it where upstream's behaviour depends on the order of an object's members, such as the artifacts, which the toolkit lists and selects in manifest order.
//
// It decodes from a JSON object, or null for an empty map, and encodes as a JSON object in the same order.
// Like a Go map, it rejects duplicate member names when decoding.
// The zero value is an empty map, ready to use.
type OrderedMap[V any] struct {
	keys   []string
	values map[string]V
}

// Len returns the number of members.
func (m OrderedMap[V]) Len() int {
	return len(m.keys)
}

// Get returns the value of the member named key, and whether there is one.
func (m OrderedMap[V]) Get(key string) (V, bool) {
	v, ok := m.values[key]
	return v, ok
}

// Set sets the value of the member named key: in place if there is one, or as a new last member if not.
func (m *OrderedMap[V]) Set(key string, v V) {
	if m.values == nil {
		m.values = map[string]V{}
	}
	if _, ok := m.values[key]; !ok {
		m.keys = append(m.keys, key)
	}
	m.values[key] = v
}

// Keys returns the member names in order.
func (m OrderedMap[V]) Keys() iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, k := range m.keys {
			if !yield(k) {
				return
			}
		}
	}
}

// All returns the members in order.
func (m OrderedMap[V]) All() iter.Seq2[string, V] {
	return func(yield func(string, V) bool) {
		for _, k := range m.keys {
			if !yield(k, m.values[k]) {
				return
			}
		}
	}
}

// MarshalJSONTo encodes m as a JSON object with its members in order.
// It has a value receiver, like [time.Time.MarshalJSON], so that an OrderedMap inside a value that is not addressable still encodes as an object.
func (m OrderedMap[V]) MarshalJSONTo(enc *jsontext.Encoder) error {
	if err := enc.WriteToken(jsontext.BeginObject); err != nil {
		return err
	}
	for _, k := range m.keys {
		if err := enc.WriteToken(jsontext.String(k)); err != nil {
			return err
		}
		v := m.values[k]
		if err := json.MarshalEncode(enc, &v); err != nil {
			return err
		}
	}
	return enc.WriteToken(jsontext.EndObject)
}

// UnmarshalJSONFrom decodes a JSON object into m, replacing its contents, or empties m for a JSON null.
func (m *OrderedMap[V]) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	tok, err := dec.ReadToken()
	if err != nil {
		return err
	}
	switch tok.Kind() {
	case 'n':
		*m = OrderedMap[V]{}
		return nil
	case '{':
	default:
		return fmt.Errorf("cannot decode JSON %v into an ordered map: want an object", tok.Kind())
	}
	*m = OrderedMap[V]{values: map[string]V{}}
	for dec.PeekKind() != '}' {
		tok, err := dec.ReadToken()
		if err != nil {
			return err
		}
		name := tok.String() // before decoding the value, which invalidates tok
		var v V
		if err := json.UnmarshalDecode(dec, &v); err != nil {
			return err
		}
		m.keys = append(m.keys, name)
		m.values[name] = v
	}
	_, err = dec.ReadToken()
	return err
}
