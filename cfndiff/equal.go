// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

import (
	"math"
	"strconv"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// Equal reports whether two template values are equal as CloudFormation compares them: upstream's deepEqual (J.2-D3).
//
//   - Two scalars are equal when they are the same string, bool or number, 0 and -0 alike, or both null; an *Object is equal to itself, as JavaScript's === makes it.
//   - A string and a bool are equal when the string is "true" or "false" and matches, since CloudFormation accepts a string in a boolean field.
//   - A string and a number are equal when JavaScript's Number() reads the string as the number, since CloudFormation treats 10 and "10" alike; upstream applies the rule whenever either value is a string, which this doesn't (see equalAsNumbers, J.2-D4).
//   - Otherwise values of different kinds differ, arrays are equal element by element, and objects are equal when they have the same members with equal values, in any order.
//   - A member named DependsOn, at any depth, compares a one-element array equal to its element, and two arrays equal when they hold the same elements in any order, duplicates counted.
//     Two DependsOn values neither of which is an array are not equal, as upstream has it; [FullDiff] reads a DependsOn string as a one-element array before it compares.
func Equal(a, b any) bool {
	if strictEqual(a, b) {
		return true
	}
	if stringMatchesBool(a, b) || stringMatchesBool(b, a) {
		return true
	}
	if equalAsNumbers(a, b) {
		return true
	}
	switch a := a.(type) {
	case []any:
		b, ok := b.([]any)
		if !ok || len(a) != len(b) {
			return false
		}
		for i := range a {
			if !Equal(a[i], b[i]) {
				return false
			}
		}
		return true
	case *Object:
		b, ok := b.(*Object)
		if !ok || a.Len() != b.Len() {
			return false
		}
		for _, k := range a.Keys() {
			bv, ok := b.Get(k)
			if !ok {
				return false
			}
			av, _ := a.Get(k)
			if k == "DependsOn" {
				if !dependsOnEqual(av, bv) {
					return false
				}
				continue
			}
			if !Equal(av, bv) {
				return false
			}
		}
		return true
	}
	return false
}

// equalPresent is [Equal] for values that may be missing, which upstream reads as undefined: a missing value equals only another missing one.
func equalPresent(a any, hasA bool, b any, hasB bool) bool {
	if !hasA || !hasB {
		return hasA == hasB
	}
	return Equal(a, b)
}

// strictEqual is JavaScript's === on template values: the same scalar, or the same object.
func strictEqual(a, b any) bool {
	switch a := a.(type) {
	case nil:
		return b == nil
	case bool, string, float64:
		return a == b
	case *Object:
		b, ok := b.(*Object)
		return ok && a == b
	}
	return false
}

// stringMatchesBool reports whether s is a string and b a bool that JavaScript's toString writes as s.
func stringMatchesBool(s, b any) bool {
	str, ok := s.(string)
	if !ok {
		return false
	}
	bv, ok := b.(bool)
	return ok && str == strconv.FormatBool(bv)
}

// equalAsNumbers is deepEqual's numeric rule, as J.2-D4 fixes it: a string and a number are equal when JavaScript's Number() reads the string as the number, so 10 and "10" are equal, and so are "0o17" and 15, which EJ-2 relies on.
//
// J.2-D4 fixes an upstream defect (#72): upstream applies the rule whenever either value is a string, comparing Number() of both.
// That makes two different strings equal when they read as the same number, such as "1.10" and "1.1", "007" and "7", or "" and "  ", so a change between them, to an SSM parameter's value for example, is reported as no change, even with a change set that reports it; and, through Number() of other values, it makes "" and null, "0" and false, "1" and true, "5" and ["5"], and "" and [] equal.
func equalAsNumbers(a, b any) bool {
	if s, ok := a.(string); ok {
		n, ok := b.(float64)
		return ok && cfntemplate.StringToNumber(s) == n
	}
	if s, ok := b.(string); ok {
		n, ok := a.(float64)
		return ok && cfntemplate.StringToNumber(s) == n
	}
	return false
}

// jsString returns v as JavaScript's String(v) writes it: an array as its elements joined by commas, null among them written as nothing, and an object as "[object Object]".
func jsString(v any) string {
	switch v := v.(type) {
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(v)
	case string:
		return v
	case float64:
		switch {
		case math.IsNaN(v):
			return "NaN"
		case math.IsInf(v, 1):
			return "Infinity"
		case math.IsInf(v, -1):
			return "-Infinity"
		}
		// A finite number always formats.
		b, _ := cfntemplate.FormatJSON(v, "")
		return string(b)
	case []any:
		s := make([]string, len(v))
		for i, e := range v {
			if e != nil {
				s[i] = jsString(e)
			}
		}
		return strings.Join(s, ",")
	}
	return "[object Object]"
}

// dependsOnEqual compares two DependsOn values, as upstream's dependsOnEqual does: a one-element array equals its element, two arrays are equal when each element of one matches a distinct element of the other, and two values neither of which is an array are not equal.
func dependsOnEqual(a, b any) bool {
	aa, aIsArray := a.([]any)
	ba, bIsArray := b.([]any)
	switch {
	case aIsArray && bIsArray:
		if len(aa) != len(ba) {
			return false
		}
		unmatched := make([]bool, len(ba))
		for i := range unmatched {
			unmatched[i] = true
		}
	next:
		for _, l := range aa {
			for i, r := range ba {
				if unmatched[i] && Equal(l, r) {
					unmatched[i] = false
					continue next
				}
			}
			return false
		}
		return true
	case aIsArray:
		return len(aa) == 1 && Equal(aa[0], b)
	case bIsArray:
		return len(ba) == 1 && Equal(ba[0], a)
	}
	return false
}
