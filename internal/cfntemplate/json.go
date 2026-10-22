// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfntemplate

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/jsonjs"
)

// ParseJSON parses b as JSON.parse does, into a template value.
// A number too large for a float64 is infinite, as JavaScript's Infinity.
func ParseJSON(b []byte) (any, error) {
	d := jsontext.NewDecoder(bytes.NewReader(b), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	v, err := parseValue(d)
	if err != nil {
		return nil, err
	}
	if _, err := d.ReadToken(); err != io.EOF {
		return nil, errors.New("trailing data after JSON value")
	}
	return v, nil
}

// ReadTemplateFile reads the JSON template in the named file, as the cloud assembly reads a stack's template.
func ReadTemplateFile(name string) (*Object, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	v, err := ParseJSON(b)
	if err != nil {
		return nil, fmt.Errorf("decoding %s: %w", name, err)
	}
	o, ok := v.(*Object)
	if !ok {
		return nil, fmt.Errorf("decoding %s: not a JSON object", name)
	}
	return o, nil
}

func parseValue(d *jsontext.Decoder) (any, error) {
	switch d.PeekKind() {
	case '{':
		if _, err := d.ReadToken(); err != nil {
			return nil, err
		}
		o := &Object{}
		for d.PeekKind() != '}' {
			tok, err := d.ReadToken()
			if err != nil {
				return nil, err
			}
			name := tok.String()
			v, err := parseValue(d)
			if err != nil {
				return nil, err
			}
			o.Set(name, v)
		}
		_, err := d.ReadToken()
		return o, err
	case '[':
		if _, err := d.ReadToken(); err != nil {
			return nil, err
		}
		a := []any{}
		for d.PeekKind() != ']' {
			v, err := parseValue(d)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
		_, err := d.ReadToken()
		return a, err
	}
	tok, err := d.ReadToken()
	if err != nil {
		return nil, err
	}
	switch tok.Kind() {
	case 'n':
		return nil, nil
	case 't', 'f':
		return tok.Bool(), nil
	case '"':
		return tok.String(), nil
	}
	f, err := tok.Float()
	if err != nil && !math.IsInf(f, 0) {
		return nil, err
	}
	return f, nil
}

// FormatJSON returns v as JSON.stringify(v, undefined, indent) writes it, with no final newline; an empty indent writes it compactly, as JSON.stringify(v) does.
// An infinite number is written null, as JavaScript writes Infinity.
// It fails if v, or anything in it, is not a template value.
func FormatJSON(v any, indent string) ([]byte, error) {
	b, err := appendCompact(nil, v)
	if err != nil {
		return nil, err
	}
	return jsonjs.Stringify(b, indent)
}

// appendCompact appends v to b as compact JSON, with each object's members in JavaScript's order and numbers in any form jsonjs.Stringify canonicalizes.
func appendCompact(b []byte, v any) ([]byte, error) {
	switch v := v.(type) {
	case nil:
		return append(b, "null"...), nil
	case bool:
		return strconv.AppendBool(b, v), nil
	case float64:
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return append(b, "null"...), nil
		}
		return strconv.AppendFloat(b, v, 'g', -1, 64), nil
	case string:
		return appendString(b, v), nil
	case []any:
		b = append(b, '[')
		for i, e := range v {
			if i > 0 {
				b = append(b, ',')
			}
			var err error
			if b, err = appendCompact(b, e); err != nil {
				return nil, err
			}
		}
		return append(b, ']'), nil
	case *Object:
		b = append(b, '{')
		for i, k := range v.Keys() {
			if i > 0 {
				b = append(b, ',')
			}
			b = appendString(b, k)
			b = append(b, ':')
			var err error
			if b, err = appendCompact(b, v.values[k]); err != nil {
				return nil, err
			}
		}
		return append(b, '}'), nil
	}
	return nil, fmt.Errorf("%T is not a template value", v)
}

// appendString appends s as a JSON string.
// Invalid UTF-8, which a JavaScript string can't hold, is written as U+FFFD, as Node would decode it, so AppendQuote's error for it is ignored.
func appendString(b []byte, s string) []byte {
	b, _ = jsontext.AppendQuote(b, s)
	return b
}
