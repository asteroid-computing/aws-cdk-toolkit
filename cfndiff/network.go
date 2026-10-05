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
	var rows [][]string
	add := func(sign, dir string, rules []*SecurityGroupRule) {
		for _, r := range rules {
			rows = append(rows, []string{sign, r.GroupID, dir, r.DescribeProtocol(), r.DescribePeer()})
		}
	}
	add("+", "In", c.Ingress.Additions)
	add("+", "Out", c.Egress.Additions)
	add("-", "In", c.Ingress.Removals)
	add("-", "Out", c.Egress.Removals)
	sortRows(rows, func(a, b []string) int { return cmp.Compare(directionRank(a[2]), directionRank(b[2])) })
	return append([][]string{{"", "Group", "Dir", "Protocol", "Peer"}}, rows...)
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
// A rule that isn't an object has no members, and a null one returns an error, where upstream's constructor throws a TypeError (J.4-D10).
func newSecurityGroupRule(v any, groupRef string) (*SecurityGroupRule, error) {
	if v == nil {
		return nil, typeError("Cannot read properties of null (reading 'IpProtocol')")
	}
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
	return r, nil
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

// readInlineRules reads a group's inline rules, as upstream's readInlineRules does: nothing unless the value is a list, and a rule that doesn't render to an object or null, such as one inside an Fn::If, is skipped.
// A null rule returns an error, as upstream throws (J.4-D10).
func readInlineRules(rules any, _ bool, logicalID string) ([]*SecurityGroupRule, error) {
	// Anything but a list, a missing value included, has no rules.
	l, _ := rules.([]any)
	ref := "${" + logicalID + ".GroupId}"
	var r []*SecurityGroupRule
	for _, e := range l {
		rendered, has, err := renderIntrinsics(e)
		if err != nil {
			return nil, err
		}
		if !has || !isJSObject(rendered) {
			continue
		}
		rule, err := newSecurityGroupRule(rendered, ref)
		if err != nil {
			return nil, err
		}
		r = append(r, rule)
	}
	return r, nil
}

// isJSObject reports whether JavaScript's typeof is "object" for v: for null, a list or an object.
func isJSObject(v any) bool {
	switch v.(type) {
	case nil, []any, *Object:
		return true
	}
	return false
}

// readRuleResource reads an AWS::EC2::SecurityGroupIngress or SecurityGroupEgress resource's properties, as upstream's readRuleResource does: nothing when they are missing or false-like.
func readRuleResource(properties any, has bool) ([]*SecurityGroupRule, error) {
	if !has || !truthy(properties) {
		return nil, nil
	}
	rendered, has, err := renderIntrinsics(properties)
	if err != nil {
		return nil, err
	}
	if !has {
		// Properties of {"Ref": "AWS::NoValue"} render to undefined, whose members the rule reads.
		return nil, typeError("Cannot read properties of undefined (reading 'IpProtocol')")
	}
	r, err := newSecurityGroupRule(rendered, "")
	if err != nil {
		return nil, err
	}
	return []*SecurityGroupRule{r}, nil
}

// newSecurityGroupChanges reads the rule changes from the scrutinized property and resource changes, as upstream's SecurityGroupChanges constructor does: inline rules first, ingress then egress, then rule resources, each change's old value before its new.
func newSecurityGroupChanges(ingressProps, egressProps []scrutinizedPropertyChange, ingressResources, egressResources []scrutinizedResourceChange) (SecurityGroupChanges, error) {
	var ingress, egress elements[*SecurityGroupRule]
	for _, c := range []struct {
		dst   *elements[*SecurityGroupRule]
		props []scrutinizedPropertyChange
	}{{&ingress, ingressProps}, {&egress, egressProps}} {
		for _, p := range c.props {
			if err := c.dst.add(func(v any, has bool) ([]*SecurityGroupRule, error) {
				return readInlineRules(v, has, p.logicalID)
			}, p.old, p.hasOld, p.new, p.hasNew); err != nil {
				return SecurityGroupChanges{}, p.failed(err)
			}
		}
	}
	for _, c := range []struct {
		dst       *elements[*SecurityGroupRule]
		resources []scrutinizedResourceChange
	}{{&ingress, ingressResources}, {&egress, egressResources}} {
		for _, r := range c.resources {
			if err := c.dst.add(readRuleResource, r.old, r.hasOld, r.new, r.hasNew); err != nil {
				return SecurityGroupChanges{}, r.failed(err)
			}
		}
	}
	return SecurityGroupChanges{Ingress: ingress.changes(), Egress: egress.changes()}, nil
}
