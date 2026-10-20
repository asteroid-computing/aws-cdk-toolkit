// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cloudassembly

import (
	"context"
	"strings"
)

// The placeholders a cloud assembly uses for values only known at deployment, such as in role ARNs and asset destinations.
const (
	PlaceholderRegion    = "${AWS::Region}"
	PlaceholderAccountID = "${AWS::AccountId}"
	PlaceholderPartition = "${AWS::Partition}"
)

// PlaceholderValues are the values that replace the placeholders.
type PlaceholderValues struct {
	Region    string
	AccountID string
	Partition string
}

// PlaceholderResolver looks up the values that replace the placeholders, such as by asking STS which account the credentials belong to.
// [ResolvePlaceholders] calls only the methods for the placeholders a value holds.
type PlaceholderResolver interface {
	Region(ctx context.Context) (string, error)
	AccountID(ctx context.Context) (string, error)
	Partition(ctx context.Context) (string, error)
}

// ReplacePlaceholders returns value with every placeholder replaced by its value in v.
// The value is a string, a []string or map[string]string, or a JSON-shaped value made of map[string]any and []any, whose strings are replaced wherever they are; it is copied, not changed.
// Values of other types, such as numbers or structs, are returned as they are.
func ReplacePlaceholders[T any](value T, v PlaceholderValues) T {
	r := strings.NewReplacer(PlaceholderRegion, v.Region, PlaceholderAccountID, v.AccountID, PlaceholderPartition, v.Partition)
	out, _ := mapStrings(any(value), r.Replace).(T) // the zero T for a nil value
	return out
}

// ResolvePlaceholders is [ReplacePlaceholders] with the values looked up by r, and only those value holds.
// It returns the first error r returns.
//
// Upstream looks for a placeholder with indexOf(...) > 1, so it misses one at the start of a string, or one character in, and replaces it with "WONTHAPPEN".
// This finds a placeholder wherever it is.
func ResolvePlaceholders[T any](ctx context.Context, value T, r PlaceholderResolver) (T, error) {
	var needRegion, needAccount, needPartition bool
	mapStrings(any(value), func(s string) string {
		needRegion = needRegion || strings.Contains(s, PlaceholderRegion)
		needAccount = needAccount || strings.Contains(s, PlaceholderAccountID)
		needPartition = needPartition || strings.Contains(s, PlaceholderPartition)
		return s
	})
	var v PlaceholderValues
	var err error
	if needRegion {
		if v.Region, err = r.Region(ctx); err != nil {
			return value, err
		}
	}
	if needAccount {
		if v.AccountID, err = r.AccountID(ctx); err != nil {
			return value, err
		}
	}
	if needPartition {
		if v.Partition, err = r.Partition(ctx); err != nil {
			return value, err
		}
	}
	return ReplacePlaceholders(value, v), nil
}

// mapStrings returns a copy of a JSON-shaped value with f applied to every string in it.
func mapStrings(value any, f func(string) string) any {
	switch v := value.(type) {
	case string:
		return f(v)
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = mapStrings(e, f)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = mapStrings(e, f)
		}
		return out
	case map[string]string:
		out := make(map[string]string, len(v))
		for k, e := range v {
			out[k] = f(e)
		}
		return out
	case []string:
		out := make([]string, len(v))
		for i, e := range v {
			out[i] = f(e)
		}
		return out
	}
	return value
}
