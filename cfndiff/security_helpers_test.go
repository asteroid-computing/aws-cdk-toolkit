package cfndiff

import (
	"slices"
	"strings"
	"testing"
)

// The helpers in this file write the IAM and security-group changes as upstream's tests compare them: IamChanges._toJson unwrapped as their unwrapParsed does, and SecurityGroupChanges.toJson.

// poldoc returns a policy document holding the statements, written as JSON: upstream's test helper poldoc.
func poldoc(statements ...string) string {
	return `{"Version": "2012-10-17", "Statement": [` + strings.Join(statements, ",") + `]}`
}

// cfnResource returns a resource of the type with the properties, written as JSON: upstream's test helper resource.
func cfnResource(typ, properties string) string {
	return `{"Type": "` + typ + `", "Properties": ` + properties + `}`
}

// templateOf returns a template whose Resources are the named resources, in order, written as JSON: upstream's test helper template.
func templateOf(resources ...string) string {
	var members []string
	for i := 0; i+1 < len(resources); i += 2 {
		members = append(members, `"`+resources[i]+`": `+resources[i+1])
	}
	return `{"Resources": {` + strings.Join(members, ",") + `}}`
}

// targetsJSON writes targets as Targets._toJson does.
func targetsJSON(t Targets) *Object {
	o := &Object{}
	o.Set("not", t.Not)
	values := make([]any, len(t.Values))
	for i, v := range t.Values {
		values[i] = v
	}
	o.Set("values", values)
	return o
}

// statementJSON writes a statement as Statement._toJson does, unwrapped: the parsed statement's fields, or, for an unparsed one whose text isn't empty, {"type": "unparseable", "repr": text}.
func statementJSON(s *Statement) *Object {
	o := &Object{}
	if s.Unparsed != "" {
		o.Set("type", "unparseable")
		o.Set("repr", s.Unparsed)
		return o
	}
	if s.hasSID {
		o.Set("sid", s.SID)
	}
	o.Set("effect", string(s.Effect))
	o.Set("resources", targetsJSON(s.Resources))
	o.Set("principals", targetsJSON(s.Principals))
	o.Set("actions", targetsJSON(s.Actions))
	if s.hasCondition {
		o.Set("condition", s.Condition)
	}
	return o
}

// iamJSON writes IAM changes as unwrapParsed(IamChanges._toJson()) does: only the non-empty lists of statement and managed-policy additions and removals.
func iamJSON(c IAMChanges) *Object {
	o := &Object{}
	statements := func(name string, ss []*Statement) {
		if len(ss) > 0 {
			l := make([]any, len(ss))
			for i, s := range ss {
				l[i] = statementJSON(s)
			}
			o.Set(name, l)
		}
	}
	policies := func(name string, as []*ManagedPolicyAttachment) {
		if len(as) > 0 {
			l := make([]any, len(as))
			for i, a := range as {
				p := &Object{}
				p.Set("identityArn", a.IdentityARN)
				p.Set("managedPolicyArn", a.ManagedPolicyARN)
				l[i] = p
			}
			o.Set(name, l)
		}
	}
	policies("managedPolicyAdditions", c.ManagedPolicies.Additions)
	policies("managedPolicyRemovals", c.ManagedPolicies.Removals)
	statements("statementAdditions", c.Statements.Additions)
	statements("statementRemovals", c.Statements.Removals)
	return o
}

// ruleJSON writes a rule as SecurityGroupRule.toJson does, with deepRemoveUndefined's omissions.
func ruleJSON(r *SecurityGroupRule) *Object {
	o := &Object{}
	o.Set("groupId", r.groupID)
	o.Set("ipProtocol", r.IPProtocol)
	if r.hasFromPort {
		o.Set("fromPort", r.FromPort)
	}
	if r.hasToPort {
		o.Set("toPort", r.ToPort)
	}
	if r.Peer != nil {
		p := &Object{}
		p.Set("kind", r.Peer.Kind)
		p.Set(map[string]string{"cidr-ip": "ip", "security-group": "securityGroupId", "prefix-list": "prefixListId"}[r.Peer.Kind], r.Peer.value)
		o.Set("peer", p)
	}
	return o
}

// securityGroupJSON writes security-group changes as SecurityGroupChanges.toJson does.
func securityGroupJSON(c SecurityGroupChanges) *Object {
	o := &Object{}
	rules := func(name string, rs []*SecurityGroupRule) {
		if len(rs) > 0 {
			l := make([]any, len(rs))
			for i, r := range rs {
				l[i] = ruleJSON(r)
			}
			o.Set(name, l)
		}
	}
	rules("ingressRuleAdditions", c.Ingress.Additions)
	rules("ingressRuleRemovals", c.Ingress.Removals)
	rules("egressRuleAdditions", c.Egress.Additions)
	rules("egressRuleRemovals", c.Egress.Removals)
	return o
}

// checkJSON compares a value with JSON as jest's toEqual does: objects with the same members in any order, lists in order.
func checkJSON(t *testing.T, what string, got any, want string) {
	t.Helper()
	if w := parse(t, want); !fastDeepEqual(got, w) {
		t.Errorf("%s = %s\nwant %s", what, format(t, got), format(t, w))
	}
}

// diffOK returns FullDiff of two templates written as JSON, failing the test if it fails.
func diffOK(t *testing.T, current, new string) *TemplateDiff {
	t.Helper()
	return fullDiff(t, current, new)
}

// rowsOK returns a function that returns a summary table, failing the test if summarizing it failed, so that rowsOK(t)(c.SummarizeSSOPermissionSets()) reads as one call.
func rowsOK(t *testing.T) func([][]string, error) [][]string {
	return func(rows [][]string, err error) [][]string {
		t.Helper()
		if err != nil {
			t.Fatalf("summarizing: %v", err)
		}
		return rows
	}
}

// checkRows compares a summary table with the rows upstream's test expects.
func checkRows(t *testing.T, what string, got, want [][]string) {
	t.Helper()
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("%s = %q\nwant %q", what, got, want)
	}
}
