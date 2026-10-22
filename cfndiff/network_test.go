// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

// The tests in this file are ported from upstream's packages/@aws-cdk/cloudformation-diff/test/network/rule.test.ts and test/network/detect-changes.test.ts at the pinned commit, as J.4-D11 lists them; each names its upstream test.
// rule.test.ts's two fast-check properties, "equality is reflexive" and "equality is symmetric", are FuzzRuleEqual.

import (
	"testing"
)

// rule reads a rule resource's properties written as JSON.
func rule(t testing.TB, s string) *SecurityGroupRule {
	t.Helper()
	return newSecurityGroupRule(parse(t, s), "")
}

func checkPeer(t *testing.T, r *SecurityGroupRule, kind, value string) {
	t.Helper()
	if r.Peer == nil || r.Peer.Kind != kind || r.Peer.Value != value {
		t.Errorf("Peer = %+v, want %s %s", r.Peer, kind, value)
	}
}

// rule.test.ts: "can parse cidr-ip".
func TestRuleParsesCidrIP(t *testing.T) {
	r := rule(t, `{"GroupId": "sg-1234", "IpProtocol": "tcp", "FromPort": 10, "ToPort": 20, "CidrIp": "1.2.3.4/8"}`)
	if r.GroupID != "sg-1234" || r.IPProtocol != "tcp" || r.FromPort != 10.0 || r.ToPort != 20.0 {
		t.Errorf("rule = %+v", r)
	}
	checkPeer(t, r, "cidr-ip", "1.2.3.4/8")
}

// rule.test.ts: "can parse cidr-ip 6".
func TestRuleParsesCidrIPv6(t *testing.T) {
	checkPeer(t, rule(t, `{"CidrIpv6": "::/0"}`), "cidr-ip", "::/0")
}

// rule.test.ts: "can parse securityGroup".
func TestRuleParsesSecurityGroup(t *testing.T) {
	for _, key := range []string{"DestinationSecurityGroupId", "SourceSecurityGroupId"} {
		checkPeer(t, rule(t, `{"`+key+`": "sg-1234"}`), "security-group", "sg-1234")
	}
}

// rule.test.ts: "can parse prefixlist".
func TestRuleParsesPrefixList(t *testing.T) {
	for _, key := range []string{"DestinationPrefixListId", "SourcePrefixListId"} {
		checkPeer(t, rule(t, `{"`+key+`": "pl-1"}`), "prefix-list", "pl-1")
	}
}

// rule.test.ts: "can describe protocol".
func TestRuleDescribesProtocol(t *testing.T) {
	for _, tt := range []struct{ rule, want string }{
		{`{"IpProtocol": -1}`, "Everything"},
		{`{"IpProtocol": "-1"}`, "Everything"},
		{`{"FromPort": -1}`, "All *UNKNOWN*"},
		{`{"IpProtocol": "tcp", "FromPort": -1, "ToPort": -1}`, "All TCP"},
		{`{"IpProtocol": "tcp", "FromPort": 10, "ToPort": 20}`, "TCP 10-20"},
		{`{"IpProtocol": "tcp", "FromPort": 10, "ToPort": 10}`, "TCP 10"},
	} {
		if got := rule(t, tt.rule).DescribeProtocol(); got != tt.want {
			t.Errorf("DescribeProtocol(%s) = %q, want %q", tt.rule, got, tt.want)
		}
	}
}

// FuzzRuleEqual replaces rule.test.ts's fast-check properties "equality is reflexive" and "equality is symmetric": two rules read from the same value are equal, and equality is symmetric.
// The seeds have the shapes of test-arbitraries.ts' arbitraryRule and twoArbitraryRules, with the nulls, strings and lists the extraction also meets.
func FuzzRuleEqual(f *testing.F) {
	for _, seed := range [][2]string{
		{`{"IpProtocol": "tcp", "FromPort": 80, "ToPort": 81, "CidrIp": "0.0.0.0/0"}`, `{"IpProtocol": "tcp", "FromPort": 80, "ToPort": 81, "CidrIp": "0.0.0.0/0"}`},
		{`{"IpProtocol": "udp", "FromPort": 81, "ToPort": 82, "DestinationSecurityGroupId": "sg-1234"}`, `{"IpProtocol": "udp", "FromPort": 81, "ToPort": 82, "DestinationPrefixListId": "pl-1"}`},
		{`{"IpProtocol": "icmp", "FromPort": 80, "ToPort": 82, "CidrIp": "1.2.3.4/8", "DestinationPrefixListId": "pl-1"}`, `{"IpProtocol": "icmp", "FromPort": "80", "ToPort": 82, "CidrIp": "1.2.3.4/8"}`},
		{`{"FromPort": null, "GroupId": ""}`, `{"GroupId": 0}`},
		{`{"IpProtocol": [6], "CidrIp": null}`, `{"IpProtocol": "6", "CidrIp": "null"}`},
		{`"text"`, `[]`},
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
		ra := newSecurityGroupRule(va, "")
		if !ra.Equal(ra) {
			t.Errorf("%s: not equal to itself", a)
		}
		rb := newSecurityGroupRule(vb, "")
		if ra.Equal(rb) != rb.Equal(ra) {
			t.Errorf("%s and %s: equality isn't symmetric", a, b)
		}
	})
}

// network/detect-changes.test.ts: "detect addition of all types of rules".
func TestDetectAdditionOfAllRuleTypes(t *testing.T) {
	d := fullDiff(t, `{}`, templateOf(
		"SG", cfnResource("AWS::EC2::SecurityGroup", `{
			"SecurityGroupIngress": [{"CidrIp": "1.2.3.4/8", "FromPort": 80, "ToPort": 80, "IpProtocol": "tcp"}],
			"SecurityGroupEgress": [{"DestinationSecurityGroupId": {"Fn::GetAtt": ["ThatOtherGroup", "GroupId"]}, "FromPort": 80, "ToPort": 80, "IpProtocol": "tcp"}]
		}`),
		"InRule", cfnResource("AWS::EC2::SecurityGroupIngress", `{"GroupId": {"Fn::GetAtt": ["SG", "GroupId"]}, "FromPort": -1, "ToPort": -1, "IpProtocol": "icmp", "SourcePrefixListId": "pl-1234"}`),
		"OutRule", cfnResource("AWS::EC2::SecurityGroupEgress", `{"GroupId": {"Fn::GetAtt": ["SG", "GroupId"]}, "FromPort": -1, "ToPort": -1, "IpProtocol": "udp", "CidrIp": "7.8.9.0/24"}`),
	))
	checkJSON(t, "security groups", securityGroupJSON(d.SecurityGroups), `{
		"ingressRuleAdditions": [
			{"groupId": "${SG.GroupId}", "ipProtocol": "tcp", "fromPort": 80, "toPort": 80, "peer": {"kind": "cidr-ip", "ip": "1.2.3.4/8"}},
			{"groupId": "${SG.GroupId}", "ipProtocol": "icmp", "fromPort": -1, "toPort": -1, "peer": {"kind": "prefix-list", "prefixListId": "pl-1234"}}
		],
		"egressRuleAdditions": [
			{"groupId": "${SG.GroupId}", "ipProtocol": "tcp", "fromPort": 80, "toPort": 80, "peer": {"kind": "security-group", "securityGroupId": "${ThatOtherGroup.GroupId}"}},
			{"groupId": "${SG.GroupId}", "ipProtocol": "udp", "fromPort": -1, "toPort": -1, "peer": {"kind": "cidr-ip", "ip": "7.8.9.0/24"}}
		]
	}`)
}

// network/detect-changes.test.ts: "detect a rule moving from one security group to a different one".
func TestDetectRuleMovingBetweenGroups(t *testing.T) {
	// A rule with the same protocol, port and peer moves from WebSG to DbSG: it is a removal from WebSG and an addition to DbSG, not unchanged because its shape matches.
	sshRule := `{"SecurityGroupIngress": [{"CidrIp": "10.0.0.0/24", "FromPort": 22, "ToPort": 22, "IpProtocol": "tcp"}]}`
	d := fullDiff(t,
		templateOf("WebSG", cfnResource("AWS::EC2::SecurityGroup", sshRule), "DbSG", cfnResource("AWS::EC2::SecurityGroup", `{}`)),
		templateOf("WebSG", cfnResource("AWS::EC2::SecurityGroup", `{}`), "DbSG", cfnResource("AWS::EC2::SecurityGroup", sshRule)),
	)
	checkJSON(t, "security groups", securityGroupJSON(d.SecurityGroups), `{
		"ingressRuleAdditions": [{"groupId": "${DbSG.GroupId}", "ipProtocol": "tcp", "fromPort": 22, "toPort": 22, "peer": {"kind": "cidr-ip", "ip": "10.0.0.0/24"}}],
		"ingressRuleRemovals": [{"groupId": "${WebSG.GroupId}", "ipProtocol": "tcp", "fromPort": 22, "toPort": 22, "peer": {"kind": "cidr-ip", "ip": "10.0.0.0/24"}}]
	}`)
}
