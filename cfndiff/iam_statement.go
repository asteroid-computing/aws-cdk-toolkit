// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

import (
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// Effect is a statement's effect: upstream's Effect.
type Effect string

// The effects a statement can have.
const (
	// EffectUnknown is the effect of a statement whose Effect is neither Allow nor Deny, such as an intrinsic, and of one that isn't an object.
	EffectUnknown Effect = "Unknown"
	EffectAllow   Effect = "Allow"
	EffectDeny    Effect = "Deny"
)

// Statement is an IAM policy statement, its intrinsics rendered as text: upstream's Statement.
type Statement struct {
	// SID is the statement's Sid, empty when it is absent or isn't a string.
	SID string

	Effect Effect

	// Resources, Actions and Principals are the statement's targets: each the Not… key's values when the statement has that key, and the positive key's otherwise.
	Resources, Actions, Principals Targets

	// Condition is the statement's Condition, a template value, nil when it is absent.
	Condition any

	// Unparsed is the statement's text when it isn't an object, such as an Fn::If around it, which renders as JSON; its targets are then empty but for the defaults the reader puts in them.
	Unparsed string

	// hasSID, hasCondition and unparsed record what upstream's undefined records: a Sid that is a string, a Condition that is present, and a statement that is text, even empty text.
	hasSID, hasCondition, unparsed bool
}

// Targets are a statement's resources, actions or principals: upstream's Targets.
type Targets struct {
	// Values are the targets as text, sorted as JavaScript sorts strings.
	// A principal object's values are written with their key, as "AWS:arn" or "Service:sns.amazonaws.com".
	Values []string

	// Not reports that the values come from NotResource, NotAction or NotPrincipal.
	Not bool
}

// RenderedStatement is a statement as the summary table shows it: upstream's RenderedStatement.
type RenderedStatement struct {
	Resource, Effect, Action, Principal, Condition string
}

// newStatement reads a rendered statement, as upstream's Statement constructor does: text becomes an unparsed statement, and anything else is read as an object, which a list is with no members.
// A null statement, a number or a boolean is no statement, and it returns nil (J.4-D10, see parseStatements).
func newStatement(v any) *Statement {
	switch v := v.(type) {
	case string:
		return &Statement{Effect: EffectUnknown, Unparsed: v, unparsed: true}
	case nil, bool, float64:
		return nil
	}
	s := &Statement{Effect: EffectUnknown}
	if sid, ok := jsMember(v, "Sid").(string); ok {
		s.SID, s.hasSID = sid, true
	}
	if e := jsMember(v, "Effect"); e == "Allow" || e == "Deny" {
		s.Effect = Effect(e.(string))
	}
	s.Resources = newTargets(v, "Resource", "NotResource")
	s.Actions = newTargets(v, "Action", "NotAction")
	s.Principals = newTargets(v, "Principal", "NotPrincipal")
	if o, ok := v.(*Object); ok {
		s.Condition, s.hasCondition = o.Get("Condition")
	}
	return s
}

// jsMember returns v's named member, or nil if v isn't an object or has no such member.
func jsMember(v any, name string) any {
	if o, ok := v.(*Object); ok {
		m, _ := o.Get(name)
		return m
	}
	return nil
}

// newTargets reads one of a statement's targets: the negative key's values when the statement has that key, whatever its value, and the positive key's otherwise, as upstream's Targets constructor does.
func newTargets(statement any, positive, negative string) Targets {
	o, _ := statement.(*Object)
	if o == nil {
		return Targets{Values: []string{}}
	}
	t := Targets{}
	if v, ok := o.Get(negative); ok {
		t.Values, t.Not = forceListOfStrings(v, true), true
	} else {
		v, ok := o.Get(positive)
		t.Values = forceListOfStrings(v, ok)
	}
	t.sort()
	return t
}

// forceListOfStrings reads a target's value as upstream's forceListOfStrings does: a string as itself, a missing value or null as nothing, a list's elements each as their own values joined with ",", an object's members as "key:value" for each of the member's values, and anything else as String writes it.
func forceListOfStrings(v any, has bool) []string {
	if !has {
		return []string{}
	}
	switch v := v.(type) {
	case string:
		return []string{v}
	case nil:
		return []string{}
	case []any:
		r := make([]string, len(v))
		for i, e := range v {
			r[i] = strings.Join(forceListOfStrings(e, true), ",")
		}
		return r
	case *Object:
		r := []string{}
		for _, k := range v.Keys() {
			e, _ := v.Get(k)
			for _, s := range forceListOfStrings(e, true) {
				r = append(r, k+":"+s)
			}
		}
		return r
	}
	return []string{cfntemplate.ToString(v)}
}

// sort sorts the values as JavaScript's default sort does.
func (t *Targets) sort() {
	slices.SortStableFunc(t.Values, cfntemplate.CompareStrings)
}

// Equal reports whether two targets are equal: both negative or both positive, with the same values.
func (t Targets) Equal(o Targets) bool {
	return t.Not == o.Not && slices.Equal(t.Values, o.Values)
}

// replaceEmpty puts r in the values if there are none.
func (t *Targets) replaceEmpty(r string) {
	if len(t.Values) == 0 {
		t.Values = append(t.Values, r)
	}
}

// replaceStar replaces each "*" value with r.
func (t *Targets) replaceStar(r string) {
	for i, v := range t.Values {
		if v == "*" {
			t.Values[i] = r
		}
	}
	t.sort()
}

// render writes the values one to a line, each after "NOT " when the targets are negative.
func (t Targets) render() string {
	if !t.Not {
		return strings.Join(t.Values, "\n")
	}
	s := make([]string, len(t.Values))
	for i, v := range t.Values {
		s[i] = "NOT " + v
	}
	return strings.Join(s, "\n")
}

// Equal reports whether two statements are equal, as upstream's Statement.equal does: the same Sid, effect, text and targets, and conditions equal as fast-deep-equal compares them (J.4-D4).
func (s *Statement) Equal(o *Statement) bool {
	return s.hasSID == o.hasSID && s.SID == o.SID &&
		s.Effect == o.Effect &&
		s.unparsed == o.unparsed && s.Unparsed == o.Unparsed &&
		s.Resources.Equal(o.Resources) &&
		s.Actions.Equal(o.Actions) &&
		s.Principals.Equal(o.Principals) &&
		conditionsEqual(s, o)
}

// conditionsEqual compares two statements' conditions, as upstream's deepEqual(this.condition, other.condition) does, but with a null Condition equal to a missing one.
//
// J.4-D10 fixes an upstream defect (#74): fast-deep-equal tells null from undefined, so upstream reads a statement whose Condition is null as different from the same statement without one, and a change between the two adds one statement and removes the other.
// CloudFormation rejects a null condition, so the two mean the same.
func conditionsEqual(a, b *Statement) bool {
	if a.Condition == nil && b.Condition == nil {
		return true
	}
	return a.hasCondition == b.hasCondition && fastDeepEqual(a.Condition, b.Condition)
}

// IsNegative reports whether the statement narrows permissions rather than granting them: upstream's isNegativeStatement.
// A statement is negative when any of its targets is a Not… one, inverted unless its effect is Allow, so for a statement whose effect is unknown the answer means little; [IAMChanges.PermissionsBroadened] counts such a statement as broadening, added or removed (J.4-D7).
func (s *Statement) IsNegative() bool {
	return isNegativeStatement(s.Effect, s.Actions.Not || s.Principals.Not || s.Resources.Not)
}

// isNegativeStatement decides whether a statement is negative from its effect and whether any of its targets is a Not… one, as upstream's does.
//
// It inverts for every effect but Allow, so a statement whose effect is unknown, such as one inside an Fn::If or one whose Effect is a Ref, is negative unless it has a Not… target, though upstream's comment says the result is inverted only for Deny.
// Nothing here reads that answer for an unknown effect: whether such a statement broadens permissions is decided by broadens (J.4-D7).
func isNegativeStatement(effect Effect, notTarget bool) bool {
	if effect == EffectAllow {
		return notTarget
	}
	return !notTarget
}

// Render returns the statement as the summary table's cells: upstream's Statement.render.
// An unparsed statement, unless its text is empty, shows its text as the resource and only its principals besides.
func (s *Statement) Render() RenderedStatement {
	if s.Unparsed != "" {
		return RenderedStatement{Resource: s.Unparsed, Principal: s.Principals.render()}
	}
	return RenderedStatement{
		Resource:  s.Resources.render(),
		Effect:    string(s.Effect),
		Action:    s.Actions.render(),
		Principal: s.Principals.render(),
		Condition: renderCondition(s.Condition),
	}
}

// renderCondition writes a condition for the summary table, as upstream's renderCondition does: JSON with a two-space indent, without its outer braces and one level of indent, and nothing for a condition that is missing, false-like or has no members.
func renderCondition(c any) string {
	switch c := c.(type) {
	case *Object:
		if c.Len() == 0 {
			return ""
		}
	case []any:
		if len(c) == 0 {
			return ""
		}
	default:
		// Upstream writes a non-empty string as JSON on one line, which then loses its only line; every other value is false-like or has no keys.
		return ""
	}
	// A rendered template value always formats.
	b, _ := cfntemplate.FormatJSON(c, "  ")
	lines := strings.Split(string(b), "\n")
	lines = lines[1 : len(lines)-1]
	for i, l := range lines {
		lines[i] = l[min(2, len(l)):]
	}
	return strings.Join(lines, "\n")
}

// parseStatements reads a rendered statement or list of statements, as upstream's parseStatements does: a missing value is none.
// A statement that is null, a number or a boolean is skipped.
//
// J.4-D10 fixes an upstream defect (#74): upstream's Statement constructor throws a TypeError reading a member of null, or using the in operator on a number or a boolean, so the diff of a template holding such a statement fails.
func parseStatements(v any, has bool) []*Statement {
	if !has {
		return nil
	}
	l, ok := v.([]any)
	if !ok {
		l = []any{v}
	}
	r := make([]*Statement, 0, len(l))
	for _, e := range l {
		if s := newStatement(e); s != nil {
			r = append(r, s)
		}
	}
	return r
}

// accountNumber matches what upstream's parseLambdaPermission reads as an account number.
var accountNumber = regexp.MustCompile(`^[0-9]{12}$`)

// parseLambdaPermission builds the statement an AWS::Lambda::Permission's rendered properties stand for, as upstream's parseLambdaPermission does: what Lambda adds to the function's policy when AddPermission is called.
// The principal is "*", an account's root for twelve digits, or else a service; SourceArn becomes an ArnLike condition, and SourceAccount a StringEquals condition, which EventSourceToken's replaces.
func parseLambdaPermission(x any) *Statement {
	member := func(name string) (any, bool) {
		if o, ok := x.(*Object); ok {
			return o.Get(name)
		}
		return nil, false
	}
	st := &Object{}
	st.Set("Effect", "Allow")
	if v, ok := member("Action"); ok {
		st.Set("Action", v)
	}
	if v, ok := member("FunctionName"); ok {
		st.Set("Resource", v)
	}
	if p, ok := member("Principal"); ok {
		switch {
		case p == "*":
			st.Set("Principal", "*")
		case accountNumber.MatchString(cfntemplate.ToString(p)):
			aws := &Object{}
			aws.Set("AWS", "arn:aws:iam::"+cfntemplate.ToString(p)+":root")
			st.Set("Principal", aws)
		default:
			service := &Object{}
			service.Set("Service", p)
			st.Set("Principal", service)
		}
	}
	condition := func(operator, key string, v any) {
		c, ok := jsMember(st, "Condition").(*Object)
		if !ok {
			c = &Object{}
			st.Set("Condition", c)
		}
		o := &Object{}
		o.Set(key, v)
		c.Set(operator, o)
	}
	if v, ok := member("SourceArn"); ok {
		condition("ArnLike", "AWS:SourceArn", v)
	}
	if v, ok := member("SourceAccount"); ok {
		condition("StringEquals", "AWS:SourceAccount", v)
	}
	if v, ok := member("EventSourceToken"); ok {
		condition("StringEquals", "lambda:EventSourceToken", v)
	}
	return newStatement(st)
}

// fastDeepEqual compares two template values as fast-deep-equal does, which upstream's statements and IAM Identity Center records use (J.4-D4): values of the same kind, scalars equal as JavaScript's === makes them, NaN equal to itself, lists element by element in order, and objects with the same members in any order.
// Unlike [Equal], it has no coercions and no DependsOn rule.
func fastDeepEqual(a, b any) bool {
	switch a := a.(type) {
	case nil:
		return b == nil
	case bool, string:
		return a == b
	case float64:
		bf, ok := b.(float64)
		return ok && (a == bf || math.IsNaN(a) && math.IsNaN(bf))
	case []any:
		bl, ok := b.([]any)
		if !ok || len(a) != len(bl) {
			return false
		}
		for i := range a {
			if !fastDeepEqual(a[i], bl[i]) {
				return false
			}
		}
		return true
	case *Object:
		bo, ok := b.(*Object)
		if !ok || a.Len() != bo.Len() {
			return false
		}
		for _, k := range a.Keys() {
			av, _ := a.Get(k)
			bv, ok := bo.Get(k)
			if !ok || !fastDeepEqual(av, bv) {
				return false
			}
		}
		return true
	}
	return false
}
