// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

// The unit tests in this file are ported from upstream's packages/@aws-cdk/cloudformation-diff/test/iam/statement.test.ts at the pinned commit, as J.4-D11 lists them; each names its upstream test.
// Its two fast-check properties, "equality is reflexive" and "equality is symmetric", are FuzzStatementEqual.

import (
	"slices"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// statement reads a statement written as JSON.
func statement(t testing.TB, s string) *Statement {
	t.Helper()
	st := newStatement(parse(t, s))
	if st == nil {
		t.Fatalf("newStatement(%s) is no statement", s)
	}
	return st
}

func checkTargets(t *testing.T, what string, got Targets, values []string, not bool) {
	t.Helper()
	if !slices.Equal(got.Values, values) || got.Not != not {
		t.Errorf("%s = %q not=%t, want %q not=%t", what, got.Values, got.Not, values, not)
	}
}

// statement.test.ts: "can parse all positive fields".
func TestStatementParsesPositiveFields(t *testing.T) {
	s := statement(t, `{"Sid": "Sid", "Effect": "Allow", "Resource": ["resource"], "Action": ["action"], "Principal": [{"AWS": "arn"}], "Condition": {"StringEquals": {"Amzn-This": "That"}}}`)
	if s.SID != "Sid" || s.Effect != EffectAllow {
		t.Errorf("SID, Effect = %q, %q", s.SID, s.Effect)
	}
	checkTargets(t, "resources", s.Resources, []string{"resource"}, false)
	checkTargets(t, "actions", s.Actions, []string{"action"}, false)
	checkTargets(t, "principals", s.Principals, []string{"AWS:arn"}, false)
	checkJSON(t, "condition", s.Condition, `{"StringEquals": {"Amzn-This": "That"}}`)
}

// statement.test.ts: "parses strings as singleton lists".
func TestStatementParsesStringsAsSingletons(t *testing.T) {
	checkTargets(t, "resources", statement(t, `{"Resource": "resource"}`).Resources, []string{"resource"}, false)
}

// statement.test.ts: "correctly parses NotFields".
func TestStatementParsesNotFields(t *testing.T) {
	s := statement(t, `{"NotResource": ["resource"], "NotAction": ["action"], "NotPrincipal": [{"AWS": "arn"}]}`)
	if !s.Resources.Not || !s.Actions.Not || !s.Principals.Not {
		t.Errorf("Not = %t, %t, %t, want all true", s.Resources.Not, s.Actions.Not, s.Principals.Not)
	}
}

func lambdaStatement(t *testing.T, s string) *Statement {
	t.Helper()
	return parseLambdaPermission(parse(t, s))
}

// statement.test.ts: "parse all LambdaPermission fields".
func TestParseLambdaPermissionFields(t *testing.T) {
	s := lambdaStatement(t, `{"Action": "lambda:CallMeMaybe", "FunctionName": "Function", "Principal": "*", "SourceAccount": "123456789012", "SourceArn": "arn"}`)
	checkTargets(t, "actions", s.Actions, []string{"lambda:CallMeMaybe"}, false)
	checkTargets(t, "resources", s.Resources, []string{"Function"}, false)
	checkTargets(t, "principals", s.Principals, []string{"*"}, false)
	checkJSON(t, "condition", s.Condition, `{"ArnLike": {"AWS:SourceArn": "arn"}, "StringEquals": {"AWS:SourceAccount": "123456789012"}}`)
}

// statement.test.ts: "parse lambda eventsourcetoken".
func TestParseLambdaEventSourceToken(t *testing.T) {
	s := lambdaStatement(t, `{"Action": "lambda:CallMeMaybe", "FunctionName": "Function", "EventSourceToken": "token", "Principal": "*"}`)
	checkJSON(t, "condition", s.Condition, `{"StringEquals": {"lambda:EventSourceToken": "token"}}`)
}

// statement.test.ts: "stringify complex condition".
func TestRenderComplexCondition(t *testing.T) {
	got := strings.Split(renderCondition(parse(t, `{"StringEquals": {"AWS:SourceAccount": "${AWS::AccountId}"}, "ArnLike": {"AWS:SourceArn": "${MyBucket.Arn}"}}`)), "\n")
	want := []string{
		`"StringEquals": {`,
		`  "AWS:SourceAccount": "${AWS::AccountId}"`,
		`},`,
		`"ArnLike": {`,
		`  "AWS:SourceArn": "${MyBucket.Arn}"`,
		`}`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("renderCondition = %q\nwant %q", got, want)
	}
}

// statement.test.ts: "an Allow statement with a NotPrincipal is negative".
func TestAllowWithNotPrincipalIsNegative(t *testing.T) {
	if !statement(t, `{"Effect": "Allow", "Resource": "resource", "NotPrincipal": {"AWS": "me"}}`).IsNegative() {
		t.Error("IsNegative() = false, want true")
	}
}

// statement.test.ts: "a Deny statement with a NotPrincipal is positive".
func TestDenyWithNotPrincipalIsPositive(t *testing.T) {
	// In effect, this is a roundabout way of saying only the given principal should be allowed: everyone who's not me can't do this.
	if statement(t, `{"Effect": "Deny", "Resource": "resource", "NotPrincipal": {"AWS": "me"}}`).IsNegative() {
		t.Error("IsNegative() = true, want false")
	}
}

// FuzzStatementEqual replaces statement.test.ts's fast-check properties "equality is reflexive" and "equality is symmetric": two statements read from the same value are equal, and equality is symmetric.
// The seeds have the shapes of test-arbitraries.ts' arbitraryStatement and twoArbitraryStatements, with the intrinsics, nulls and unknown effects the extraction also meets.
func FuzzStatementEqual(f *testing.F) {
	for _, seed := range [][2]string{
		{`{"Sid": "a", "Effect": "Allow", "Resource": ["arn:aws:s3:::b"], "Action": ["s3:Get*"], "Principal": [{"AWS": "arn:aws:iam::1:root"}], "Condition": {"StringEquals": {"a": "b"}}}`, `{"Sid": "a", "Effect": "Allow", "Resource": ["arn:aws:s3:::b"], "Action": ["s3:Get*"], "Principal": [{"AWS": "arn:aws:iam::1:root"}], "Condition": {"StringEquals": {"a": "b"}}}`},
		{`{"Effect": "Deny", "NotResource": ["x", "y"], "NotAction": ["s3:*"], "NotPrincipal": ["*"]}`, `{"Effect": "Deny", "NotResource": ["y", "x"], "NotAction": ["s3:*"], "NotPrincipal": ["*"]}`},
		{`{"Effect": "Allow", "Action": "a", "Condition": null}`, `{"Effect": "Allow", "Action": "a"}`},
		{`{"Sid": "", "Effect": {"Ref": "E"}, "Action": [["a", "b"], {"AWS": ["c", "d"]}, 1, true]}`, `{"Effect": "Unknown", "Action": [["a", "b"], {"AWS": ["c", "d"]}, 1, true]}`},
		{`"{\"Fn::If\":[\"C\",{\"Effect\":\"Allow\"}]}"`, `""`},
		{`[]`, `{"Effect": "Allow"}`},
		{`{"Effect": "Allow", "Condition": {"a": {"b": "1"}}}`, `{"Effect": "Allow", "Condition": {"a": {"b": 1}}}`},
	} {
		f.Add(seed[0], seed[1])
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		va, ok := parseFuzz(a)
		if !ok {
			return
		}
		vb, ok := parseFuzz(b)
		if !ok {
			return
		}
		sa := newStatement(va)
		if sa == nil {
			return
		}
		again := newStatement(va)
		if !sa.Equal(again) {
			t.Errorf("%s: not equal to itself", a)
		}
		sb := newStatement(vb)
		if sb == nil {
			return
		}
		if sa.Equal(sb) != sb.Equal(sa) {
			t.Errorf("%s and %s: equality isn't symmetric", a, b)
		}
	})
}

// parseFuzz reads a fuzzed JSON value, reporting false for input that isn't JSON.
func parseFuzz(s string) (any, bool) {
	v, err := cfntemplate.ParseJSON([]byte(s))
	return v, err == nil
}
