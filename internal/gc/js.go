// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package gc

import (
	"errors"
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// The JavaScript the safety rules are written in: Number(string), a Date's time value, Number.prototype.toFixed and String(error).

// day is upstream's DAY, the milliseconds in a day.
const day = 24 * 60 * 60 * 1000

// maxTime is the largest magnitude a JavaScript Date holds, in milliseconds either side of the epoch.
const maxTime = 8.64e15

// cutoff returns the time value of new Date(now - days * DAY), as upstream computes both its cutoffs, and false when that is an invalid Date.
func cutoff(now int64, days float64) (int64, bool) {
	return timeClip(float64(now) - days*day)
}

// timeClip returns t as the time value of new Date(t): truncated toward zero, and false, an invalid Date, when it isn't finite or is beyond 8.64e15 either way.
func timeClip(t float64) (int64, bool) {
	if math.IsNaN(t) || math.Abs(t) > maxTime {
		return 0, false
	}
	return int64(t), true // the conversion truncates toward zero
}

// before reports whether new Date(t) < date for a date whose time value is limit, as JavaScript compares them: false when either is an invalid Date.
func before(t float64, limit int64, limitValid bool) bool {
	v, ok := timeClip(t)
	return ok && limitValid && v < limit
}

// jsNumber returns s as JavaScript's Number(s) reads it, NaN when it isn't a number.
//
// It is a copy of cfntemplate.StringToNumber, which the cfndiff stack adds to the port; when the two stacks meet, this goes and that is used.
// It follows ECMAScript's StringNumericLiteral grammar, which strconv.ParseFloat doesn't: surrounding white space and line terminators are trimmed, the empty string is 0, "0x", "0o" and "0b" prefixes are read without a sign, "Infinity" is read with one, and underscores, "inf" and hexadecimal floats are not numbers.
func jsNumber(s string) float64 {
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

// blank reports whether s is empty or holds only what Number trims, so that Number(s) is 0 without s naming a number.
func blank(s string) bool {
	return strings.TrimFunc(s, isJSSpace) == ""
}

// isJSSpace reports whether r is white space or a line terminator to JavaScript, which Number trims.
func isJSSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

// toFixed2 returns x, which is not negative, as JavaScript's x.toFixed(2) writes it: rounded half up on its exact value, where strconv rounds a tie to even.
func toFixed2(x float64) string {
	r := new(big.Rat).SetFloat64(x)
	r.Mul(r, big.NewRat(100, 1))
	r.Add(r, big.NewRat(1, 2))
	n := new(big.Int).Quo(r.Num(), r.Denom()) // floor, for a value that isn't negative
	s := n.String()
	if len(s) < 3 {
		s = strings.Repeat("0", 3-len(s)) + s
	}
	return s[:len(s)-2] + "." + s[len(s)-2:]
}

// jsString returns err as String(err) writes a JavaScript error, "<name>: <message>": an AWS error's name is its code, and a toolkit error's its Code.
func jsString(err error) string {
	if e, ok := err.(*cdkerr.Error); ok && e.Code != "" {
		return e.Code + ": " + e.Error()
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		return apiErr.ErrorCode() + ": " + apiErr.ErrorMessage()
	}
	return "Error: " + err.Error()
}
