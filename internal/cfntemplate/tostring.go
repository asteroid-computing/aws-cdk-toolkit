// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfntemplate

import (
	"strconv"
	"strings"
)

// ToString returns v as JavaScript's String(v) writes a template value: null as "null", a number as String writes it, an array as its elements joined with ",", a null element written as nothing, and an object as "[object Object]" (EJ-4, J.4-D1).
// It is what upstream gets wherever it turns a template value into text by the language's rules: concatenation, a template literal, join or toString.
func ToString(v any) string {
	switch v := v.(type) {
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(v)
	case float64:
		return jsNumberString(v)
	case string:
		return v
	case []any:
		s := make([]string, len(v))
		for i, e := range v {
			if e != nil {
				s[i] = ToString(e)
			}
		}
		return strings.Join(s, ",")
	}
	return "[object Object]"
}
