// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package gc

import (
	"errors"
	"fmt"
	"math"
	"testing"

	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// jsNumber agrees with Node's Number(s); the values are Node's.
func TestJSNumber(t *testing.T) {
	nan := math.NaN()
	for _, tc := range []struct {
		s    string
		want float64
	}{
		{"", 0},
		{" \t\n" + string(rune(0xa0)) + string(rune(0xfeff)) + string(rune(0x2028)), 0},
		{"0", 0},
		{"-0", math.Copysign(0, -1)},
		{"946684800000", 946684800000},
		{" 12 ", 12},
		{"+12", 12},
		{"-12.5", -12.5},
		{"1e3", 1000},
		{"1E+3", 1000},
		{"1e-3", 0.001},
		{".5", 0.5},
		{"5.", 5},
		{"0x1F", 31},
		{"0X1f", 31},
		{"0o17", 15},
		{"0b101", 5},
		{"-0x1F", nan},
		{"0x", nan},
		{"0xG", nan},
		{"Infinity", math.Inf(1)},
		{"-Infinity", math.Inf(-1)},
		{"+Infinity", math.Inf(1)},
		{"infinity", nan},
		{"inf", nan},
		{"NaN", nan},
		{"1_000", nan},
		{"1,000", nan},
		{"12abc", nan},
		{"abc", nan},
		{".", nan},
		{"e5", nan},
		{"1e", nan},
		{"--1", nan},
		{"2000-01-01T00:00:00.000Z", nan},
		{"1e400", math.Inf(1)},
		{"0x1p3", nan},
	} {
		got := jsNumber(tc.s)
		if fmt.Sprint(got) != fmt.Sprint(tc.want) || math.Signbit(got) != math.Signbit(tc.want) {
			t.Errorf("jsNumber(%q) = %v, want %v", tc.s, got, tc.want)
		}
	}
}

// timeClip is a Date's: truncated toward zero, and invalid beyond 8.64e15 either way, or for NaN.
func TestTimeClip(t *testing.T) {
	for _, tc := range []struct {
		t    float64
		want int64
		ok   bool
	}{
		{0, 0, true},
		{1.9, 1, true},
		{-1.9, -1, true},
		{-0.5, 0, true},
		{8.64e15, 8_640_000_000_000_000, true},
		{-8.64e15, -8_640_000_000_000_000, true},
		{8.64e15 + 1, 0, false},
		{-8.64e15 - 1, 0, false},
		{math.Inf(1), 0, false},
		{math.Inf(-1), 0, false},
		{math.NaN(), 0, false},
	} {
		got, ok := timeClip(tc.t)
		if got != tc.want || ok != tc.ok {
			t.Errorf("timeClip(%v) = %d, %v, want %d, %v", tc.t, got, ok, tc.want, tc.ok)
		}
	}
}

// A cutoff is the start less days of 86,400,000 ms, as a Date.
func TestCutoff(t *testing.T) {
	for _, tc := range []struct {
		days float64
		want int64
		ok   bool
	}{
		{0, epochMillis, true},
		{1, epochMillis - 86_400_000, true},
		{3, epochMillis - 3*86_400_000, true},
		{0.5, epochMillis - 43_200_000, true},
		{-1, epochMillis + 86_400_000, true},
		{1.0 / (1 << 27), epochMillis - 1, true},
		{-1.0 / (1 << 27), epochMillis, true},
		{1e9, 0, false},
		{math.NaN(), 0, false},
	} {
		got, ok := cutoff(epochMillis, tc.days)
		if got != tc.want || ok != tc.ok {
			t.Errorf("cutoff(%v days) = %d, %v, want %d, %v", tc.days, got, ok, tc.want, tc.ok)
		}
	}
}

// before compares as Dates do: false when either is invalid.
func TestBefore(t *testing.T) {
	for _, tc := range []struct {
		t          float64
		limit      int64
		limitValid bool
		want       bool
	}{
		{1, 2, true, true},
		{2, 2, true, false},
		{3, 2, true, false},
		{1, 2, false, false},
		{math.NaN(), 2, true, false},
		{-9e15, 2, true, false},
	} {
		if got := before(tc.t, tc.limit, tc.limitValid); got != tc.want {
			t.Errorf("before(%v, %d, %v) = %v, want %v", tc.t, tc.limit, tc.limitValid, got, tc.want)
		}
	}
}

// toFixed2 rounds as JavaScript's toFixed(2) does: half up on the exact value of the double, so 0.125, which is exact, rounds up, and 1.005, which is a little less, rounds down.
func TestToFixed2(t *testing.T) {
	for _, tc := range []struct {
		x    float64
		want string
	}{
		{0, "0.00"},
		{0.125, "0.13"},
		{0.375, "0.38"},
		{0.005, "0.01"}, // 0.005000000000000000104
		{1.005, "1.00"}, // 1.00499999999999989
		{2.675, "2.67"},
		{0.994, "0.99"},
		{0.995, "0.99"}, // 0.99499999999999999556
		{0.9951, "1.00"},
		{99.995, "100.00"}, // 99.99500000000000454747
		{12.3, "12.30"},
		{50, "50.00"},
		{100, "100.00"},
		{1234567.891, "1234567.89"},
		{2.0 / 3 * 100, "66.67"},
	} {
		if got := toFixed2(tc.x); got != tc.want {
			t.Errorf("toFixed2(%v) = %q, want %q", tc.x, got, tc.want)
		}
	}
}

// jsString writes an error as String(err) writes a JavaScript error.
func TestJSString(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "Code", Msg: "message"}, "Code: message"},
		{&cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: "message"}, "Error: message"},
		{fmt.Errorf("operation error: %w", &smithy.GenericAPIError{Code: "AccessDenied", Message: "Access Denied"}), "AccessDenied: Access Denied"},
		{errors.New("plain"), "Error: plain"},
	} {
		if got := jsString(tc.err); got != tc.want {
			t.Errorf("jsString(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
