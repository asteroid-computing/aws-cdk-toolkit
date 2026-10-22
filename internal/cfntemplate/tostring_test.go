// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfntemplate

import (
	"encoding/json"
	"math"
	"os"
	"testing"
)

// ToString agrees with Node's String(v) on every value in the oracle's table; regenerate it with tostring.mjs.
func TestToString(t *testing.T) {
	b, err := os.ReadFile("testdata/js/tostring.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows [][2]string
	if err := json.Unmarshal(b, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) < 40 {
		t.Fatalf("the oracle has %d rows", len(rows))
	}
	for _, row := range rows {
		v, err := ParseJSON([]byte(row[0]))
		if err != nil {
			t.Fatalf("ParseJSON(%s): %v", row[0], err)
		}
		if got := ToString(v); got != row[1] {
			t.Errorf("ToString(%s) = %q, want %q", row[0], got, row[1])
		}
	}
}

// The numbers JSON can't hold, as String writes them.
func TestToStringBeyondJSON(t *testing.T) {
	for _, tt := range []struct {
		v    float64
		want string
	}{
		{math.NaN(), "NaN"},
		{math.Inf(1), "Infinity"},
		{math.Inf(-1), "-Infinity"},
	} {
		if got := ToString(tt.v); got != tt.want {
			t.Errorf("ToString(%v) = %q, want %q", tt.v, got, tt.want)
		}
	}
}
