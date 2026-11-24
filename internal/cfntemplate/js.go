// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfntemplate

import (
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

// StringToNumber returns s as JavaScript's Number(s) reads it, NaN when it isn't a number.
//
// It follows ECMAScript's StringNumericLiteral grammar, which strconv.ParseFloat doesn't: surrounding white space and line terminators are trimmed, the empty string is 0, "0x", "0o" and "0b" prefixes are read without a sign, "Infinity" is read with one, and underscores, "inf" and hexadecimal floats are not numbers.
func StringToNumber(s string) float64 {
	s = strings.TrimFunc(s, isJSSpace)
	if s == "" {
		return 0
	}
	if len(s) > 2 && s[0] == '0' {
		base := 0
		switch s[1] {
		case 'x', 'X':
			base = 16
		case 'o', 'O':
			base = 8
		case 'b', 'B':
			base = 2
		}
		if base != 0 {
			return nonDecimal(s[2:], base)
		}
	}
	unsigned := strings.TrimLeft(s[:1], "+-") + s[1:]
	if unsigned == "Infinity" {
		if s[0] == '-' {
			return math.Inf(-1)
		}
		return math.Inf(1)
	}
	if !isDecimal(unsigned) {
		return math.NaN()
	}
	// The grammar is checked, so the only error is a value out of range, for which ParseFloat returns the infinity or zero JavaScript gives.
	f, _ := strconv.ParseFloat(s, 64)
	return f
}

// nonDecimal returns digits, in the given base, as the nearest float64, or NaN if they aren't digits in that base.
func nonDecimal(digits string, base int) float64 {
	if strings.ContainsAny(digits, "+-_") {
		return math.NaN()
	}
	i, ok := new(big.Int).SetString(digits, base)
	if !ok {
		return math.NaN()
	}
	f, _ := new(big.Float).SetInt(i).Float64()
	return f
}

// isDecimal reports whether s, without its sign, is a StrUnsignedDecimalLiteral other than Infinity: digits with an optional fraction, or a fraction alone, then an optional exponent.
func isDecimal(s string) bool {
	digits := func() int {
		n := 0
		for n < len(s) && s[n] >= '0' && s[n] <= '9' {
			n++
		}
		s = s[n:]
		return n
	}
	n := digits()
	if strings.HasPrefix(s, ".") {
		s = s[1:]
		n += digits()
	}
	if n == 0 {
		return false
	}
	if strings.HasPrefix(s, "e") || strings.HasPrefix(s, "E") {
		s = strings.TrimPrefix(strings.TrimPrefix(s[1:], "+"), "-")
		if digits() == 0 {
			return false
		}
	}
	return s == ""
}

// CompareStrings compares a and b by UTF-16 code units, as JavaScript's < and default sort do, returning -1, 0 or +1.
// It differs from Go's byte order only between a character above U+FFFF, which JavaScript holds as a surrogate pair, and one from U+E000 to U+FFFF.
func CompareStrings(a, b string) int {
	return slices.Compare(utf16.Encode([]rune(a)), utf16.Encode([]rune(b)))
}

// Clone returns a deep copy of a template value: every [*Object] and slice in it is copied, so that changing the copy leaves v as it was.
func Clone(v any) any {
	switch v := v.(type) {
	case []any:
		c := make([]any, len(v))
		for i, e := range v {
			c[i] = Clone(e)
		}
		return c
	case *Object:
		if v == nil {
			return v
		}
		c := &Object{keys: slices.Clone(v.keys), values: make(map[string]any, len(v.values))}
		for k, e := range v.values {
			c.values[k] = Clone(e)
		}
		return c
	}
	return v
}

// MarshalJSON writes o as [FormatJSON] does, compactly, with its members in JavaScript's order, so that a template value in a payload encodes as the template it is (EJ-2).
func (o *Object) MarshalJSON() ([]byte, error) {
	if o == nil {
		return []byte("null"), nil
	}
	return FormatJSON(o, "")
}

// isJSSpace reports whether r is white space or a line terminator to JavaScript's \s.
func isJSSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}
