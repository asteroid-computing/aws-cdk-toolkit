// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

import (
	"cmp"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// SecurityGroupChanges are a diff's changes to security-group rules, inline in a group or as rule resources: upstream's SecurityGroupChanges.
type SecurityGroupChanges struct {
	Ingress, Egress Changes[*SecurityGroupRule]
}

// HasChanges reports whether a rule was added or removed.
func (c *SecurityGroupChanges) HasChanges() bool {
	return c.Ingress.HasChanges() || c.Egress.HasChanges()
}

// RulesAdded reports whether a rule was added, which broadens permissions.
func (c *SecurityGroupChanges) RulesAdded() bool {
	return c.Ingress.HasAdditions() || c.Egress.HasAdditions()
}

// Summarize returns the table of rule changes, as upstream's summarize does, without colour: a header, then a row for each addition, marked "+", and each removal, marked "-", sorted by group and then ingress before egress (see sortRows, J.4-D6).
func (c *SecurityGroupChanges) Summarize() [][]string {
	return c.summarize(nil)
}

// summarize is Summarize, with a last column, "Defined in", that shows the resource that defines each rule as describe gives it from the logical ID, unless describe is nil.
func (c *SecurityGroupChanges) summarize(describe func(logicalID string) string) [][]string {
	var rows [][]string
	add := func(sign, dir string, from Changes[*SecurityGroupRule], rules []*SecurityGroupRule) {
		for _, r := range rules {
			rows = append(rows, definedIn([]string{sign, r.GroupID, dir, r.DescribeProtocol(), r.DescribePeer()}, from, r, describe))
		}
	}
	add("+", "In", c.Ingress, c.Ingress.Additions)
	add("+", "Out", c.Egress, c.Egress.Additions)
	add("-", "In", c.Ingress, c.Ingress.Removals)
	add("-", "Out", c.Egress, c.Egress.Removals)
	sortRows(rows, func(a, b []string) int { return cmp.Compare(directionRank(a[2]), directionRank(b[2])) })
	return append([][]string{definedInHeader([]string{"", "Group", "Dir", "Protocol", "Peer"}, describe)}, rows...)
}

// directionRank ranks ingress before egress, as upstream's comparator does, by looking for "In" in the cell.
func directionRank(dir string) int {
	if strings.Contains(dir, "In") {
		return 0
	}
	return 1
}

// SecurityGroupRule is an ingress or egress rule, its intrinsics rendered as text: upstream's SecurityGroupRule.
type SecurityGroupRule struct {
	// GroupID is the group the rule belongs to: its GroupId, or for an inline rule its group's, as "${Id.GroupId}", or "*unknown*".
	GroupID string

	// IPProtocol is the rule's IpProtocol as text, or "*unknown*" when it has none.
	IPProtocol string

	// FromPort and ToPort are the rule's ports, or ICMP type and code, as template values, nil when absent.
	FromPort, ToPort any

	// Peer is the first of the rule's peers, nil when it names none.
	Peer *RulePeer

	// groupID is the group as upstream holds it, compared as JavaScript's === compares it; hasFromPort and hasToPort tell an absent port from a null one.
	groupID                any
	hasFromPort, hasToPort bool
}

// RulePeer is the other side of a rule: upstream's RulePeer.
type RulePeer struct {
	// Kind is "cidr-ip", "security-group" or "prefix-list".
	Kind string

	// Value is the address range, group or prefix list, as text.
	Value string

	// value is the peer as upstream holds it, compared as JavaScript's === compares it.
	value any
}

// rulePeers are the keys a rule's peer is read from, in the order upstream looks for them.
var rulePeers = []struct{ kind, key string }{
	{"cidr-ip", "CidrIp"},
	{"cidr-ip", "CidrIpv6"},
	{"security-group", "DestinationSecurityGroupId"},
	{"security-group", "SourceSecurityGroupId"},
	{"prefix-list", "DestinationPrefixListId"},
	{"prefix-list", "SourcePrefixListId"},
}

// newSecurityGroupRule reads a rendered rule, as upstream's SecurityGroupRule constructor does; groupRef is the group of an inline rule, empty for a rule resource.
// A rule that isn't an object has no members; the readers never pass null, which is no rule (J.4-D10).
func newSecurityGroupRule(v any, groupRef string) *SecurityGroupRule {
	o, _ := v.(*Object)
	if o == nil {
		o = &Object{}
	}
	r := &SecurityGroupRule{IPProtocol: "*unknown*", groupID: "*unknown*"}
	if p, _ := o.Get("IpProtocol"); p != nil {
		if s := cfntemplate.ToString(p); s != "" {
			r.IPProtocol = s
		}
	}
	r.FromPort, r.hasFromPort = o.Get("FromPort")
	r.ToPort, r.hasToPort = o.Get("ToPort")
	if g, _ := o.Get("GroupId"); truthy(g) {
		r.groupID = g
	} else if groupRef != "" {
		r.groupID = groupRef
	}
	r.GroupID = cfntemplate.ToString(r.groupID)
	for _, p := range rulePeers {
		if pv, ok := o.Get(p.key); ok {
			r.Peer = &RulePeer{Kind: p.kind, Value: cfntemplate.ToString(pv), value: pv}
			break
		}
	}
	return r
}

// Equal reports whether two rules are equal, as upstream's equal does: the same group, protocol, ports and peer, each compared as JavaScript's === compares them.
func (r *SecurityGroupRule) Equal(o *SecurityGroupRule) bool {
	return jsStrictEqual(r.groupID, true, o.groupID, true) &&
		r.IPProtocol == o.IPProtocol &&
		jsStrictEqual(r.FromPort, r.hasFromPort, o.FromPort, o.hasFromPort) &&
		jsStrictEqual(r.ToPort, r.hasToPort, o.ToPort, o.hasToPort) &&
		peerEqual(r.Peer, o.Peer)
}

func peerEqual(a, b *RulePeer) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Kind == b.Kind && jsStrictEqual(a.value, true, b.value, true)
}

// jsStrictEqual compares two template values, each of which may be missing, as JavaScript's === compares them: scalars by value, and lists and objects only with themselves, which two rendered values never are, since rendering makes every list and object anew.
func jsStrictEqual(a any, hasA bool, b any, hasB bool) bool {
	if !hasA || !hasB {
		return hasA == hasB
	}
	return strictEqual(a, b)
}

// DescribeProtocol describes the rule's protocol and ports, as upstream's describeProtocol does: "Everything" for protocol -1, "All TCP" for port -1, "TCP 80" for one port and "TCP 80-90" for a range, a missing port written as "undefined".
func (r *SecurityGroupRule) DescribeProtocol() string {
	if r.IPProtocol == "-1" {
		return "Everything"
	}
	p := strings.ToUpper(r.IPProtocol)
	if r.FromPort == -1.0 {
		return "All " + p
	}
	from := concatString(r.FromPort, r.hasFromPort)
	if jsStrictEqual(r.FromPort, r.hasFromPort, r.ToPort, r.hasToPort) {
		return p + " " + from
	}
	return p + " " + from + "-" + concatString(r.ToPort, r.hasToPort)
}

// DescribePeer describes the rule's peer, as upstream's describePeer does: "Everyone (IPv4)" and "Everyone (IPv6)" for the open ranges, the peer's value for anything else, and "?" when there is none.
func (r *SecurityGroupRule) DescribePeer() string {
	switch {
	case r.Peer == nil:
		return "?"
	case r.Peer.Kind == "cidr-ip" && r.Peer.value == "0.0.0.0/0":
		return "Everyone (IPv4)"
	case r.Peer.Kind == "cidr-ip" && r.Peer.value == "::/0":
		return "Everyone (IPv6)"
	}
	return r.Peer.Value
}

// readInlineRules reads a group's inline rules, as upstream's readInlineRules does: nothing unless the value is a list, and a rule that doesn't render to a list or an object, such as one inside an Fn::If, is skipped.
//
// J.4-D10 fixes an upstream defect (#74): upstream skips only a rule whose typeof isn't "object", so it reads a null rule's members and throws a TypeError, and the diff of a template holding one fails; here a null rule is skipped too.
func readInlineRules(rules any, _ bool, logicalID string) []*SecurityGroupRule {
	// Anything but a list, a missing value included, has no rules.
	l, _ := rules.([]any)
	ref := "${" + logicalID + ".GroupId}"
	var r []*SecurityGroupRule
	for _, e := range l {
		switch rendered, _ := renderIntrinsics(e); rendered.(type) {
		case []any, *Object:
			r = append(r, newSecurityGroupRule(rendered, ref))
		}
	}
	return r
}

// readRuleResource reads an AWS::EC2::SecurityGroupIngress or SecurityGroupEgress resource's properties, as upstream's readRuleResource does: nothing when they are missing or false-like.
// Properties of {"Ref": "AWS::NoValue"}, which render to nothing, are no rule either, where upstream reads their members and throws (J.4-D10).
func readRuleResource(properties any, has bool) []*SecurityGroupRule {
	if !has || !truthy(properties) {
		return nil
	}
	rendered, has := renderIntrinsics(properties)
	if !has {
		return nil
	}
	return []*SecurityGroupRule{newSecurityGroupRule(rendered, "")}
}

// newSecurityGroupChanges reads the rule changes from the scrutinized property and resource changes, as upstream's SecurityGroupChanges constructor does: inline rules first, ingress then egress, then rule resources, each change's old value before its new.
func newSecurityGroupChanges(ingressProps, egressProps []scrutinizedPropertyChange, ingressResources, egressResources []scrutinizedResourceChange) SecurityGroupChanges {
	var ingress, egress elements[*SecurityGroupRule]
	for _, c := range []struct {
		dst   *elements[*SecurityGroupRule]
		props []scrutinizedPropertyChange
	}{{&ingress, ingressProps}, {&egress, egressProps}} {
		for _, p := range c.props {
			c.dst.add(p.logicalID, func(v any, has bool) []*SecurityGroupRule {
				return readInlineRules(v, has, p.logicalID)
			}, p.old, p.hasOld, p.new, p.hasNew)
		}
	}
	for _, c := range []struct {
		dst       *elements[*SecurityGroupRule]
		resources []scrutinizedResourceChange
	}{{&ingress, ingressResources}, {&egress, egressResources}} {
		for _, r := range c.resources {
			c.dst.add(r.logicalID, readRuleResource, r.old, r.hasOld, r.new, r.hasNew)
		}
	}
	return SecurityGroupChanges{Ingress: ingress.changes(), Egress: egress.changes()}
}
