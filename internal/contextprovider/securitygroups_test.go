// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package contextprovider

import (
	"encoding/xml"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

// The tests in this file port upstream's security-groups tests.

type securityGroupsXML struct {
	XMLName xml.Name           `xml:"DescribeSecurityGroupsResponse"`
	Groups  []securityGroupXML `xml:"securityGroupInfo>item"`
}

type securityGroupXML struct {
	ID     string          `xml:"groupId"`
	Egress []permissionXML `xml:"ipPermissionsEgress>item"`
}

type permissionXML struct {
	Protocol string   `xml:"ipProtocol"`
	V4       []string `xml:"ipRanges>item>cidrIp"`
	V6       []string `xml:"ipv6Ranges>item>cidrIpv6"`
}

var allEgress = []permissionXML{{Protocol: "-1", V4: []string{"0.0.0.0/0"}}, {Protocol: "-1", V6: []string{"::/0"}}}

func securityGroupFake(t *testing.T) *awsFake {
	f := newAWSFake(t)
	f.On("DescribeSecurityGroups", awsfake.XMLBody(securityGroupsXML{Groups: []securityGroupXML{{"sg-1234", allEgress}}}))
	return f
}

func TestSecurityGroup(t *testing.T) {
	tests := []struct {
		name   string
		props  string
		params map[string]string
	}{
		{"by id", `{"account":"1234","region":"us-east-1","securityGroupId":"sg-1234"}`, map[string]string{"GroupId.1": "sg-1234", "Filter.1.Name": ""}},
		{"by id and VPC", `{"account":"1234","region":"us-east-1","securityGroupId":"sg-1234","vpcId":"vpc-1234567"}`, map[string]string{"GroupId.1": "sg-1234", "Filter.1.Name": "vpc-id", "Filter.1.Value.1": "vpc-1234567"}},
		{"by name", `{"account":"1234","region":"us-east-1","securityGroupName":"my-security-group"}`, map[string]string{"GroupId.1": "", "Filter.1.Name": "group-name", "Filter.1.Value.1": "my-security-group"}},
		{"by name and VPC", `{"account":"1234","region":"us-east-1","securityGroupName":"my-security-group","vpcId":"vpc-1234567"}`, map[string]string{"Filter.1.Name": "vpc-id", "Filter.1.Value.1": "vpc-1234567", "Filter.2.Name": "group-name", "Filter.2.Value.1": "my-security-group"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := securityGroupFake(t)
			f.wantValue(securityGroupProvider{}, tt.props, `{"securityGroupId":"sg-1234","allowAllOutbound":true}`)
			awsfake.WantParams(t, f.CallsTo("DescribeSecurityGroups")[0], tt.params)
		})
	}
}

func TestSecurityGroupErrors(t *testing.T) {
	f := securityGroupFake(t)
	f.On("DescribeSecurityGroups", awsfake.XMLBody(securityGroupsXML{Groups: []securityGroupXML{{ID: "sg-1234", Egress: []permissionXML{{Protocol: "-1", V4: []string{"10.0.0.0/16"}}}}}}))
	f.wantValue(securityGroupProvider{}, `{"securityGroupId":"sg-1234"}`, `{"securityGroupId":"sg-1234","allowAllOutbound":false}`)

	f.On("DescribeSecurityGroups", awsfake.XMLBody(securityGroupsXML{}))
	_, err := f.value(securityGroupProvider{}, `{"account":"1234","region":"us-east-1","securityGroupId":"sg-1234"}`)
	wantError(t, err, "SecurityGroupNotFound", `^No security groups found matching \{"account":"1234","region":"us-east-1","securityGroupId":"sg-1234"\}$`)

	f.On("DescribeSecurityGroups", awsfake.XMLBody(securityGroupsXML{Groups: []securityGroupXML{{ID: "sg-1234"}, {ID: "sg-1234"}}}))
	_, err = f.value(securityGroupProvider{}, `{"securityGroupId":"sg-1234"}`)
	wantError(t, err, "MultipleSecurityGroupsFound", "^More than one security groups found matching ")

	_, err = f.value(securityGroupProvider{}, `{"securityGroupId":"sg-1234","securityGroupName":"my-security-group"}`)
	wantError(t, err, "ConflictingSecurityGroupFilters", "^'securityGroupId' and 'securityGroupName' can not be specified both when looking up a security group$")
	_, err = f.value(securityGroupProvider{}, `{"account":"1234","region":"us-east-1"}`)
	wantError(t, err, "MissingSecurityGroupFilter", "^'securityGroupId' or 'securityGroupName' must be specified to look up a security group$")
}

func TestAllowsAllEgress(t *testing.T) {
	perm := func(protocol string, v4, v6 []string) types.IpPermission {
		p := types.IpPermission{IpProtocol: aws.String(protocol)}
		for _, c := range v4 {
			p.IpRanges = append(p.IpRanges, types.IpRange{CidrIp: aws.String(c)})
		}
		for _, c := range v6 {
			p.Ipv6Ranges = append(p.Ipv6Ranges, types.Ipv6Range{CidrIpv6: aws.String(c)})
		}
		return p
	}
	tests := []struct {
		name string
		sg   types.SecurityGroup
		want bool
	}{
		{"separate rules", types.SecurityGroup{IpPermissionsEgress: []types.IpPermission{perm("-1", []string{"0.0.0.0/0"}, nil), perm("-1", nil, []string{"::/0"})}}, true},
		{"one rule", types.SecurityGroup{IpPermissionsEgress: []types.IpPermission{perm("-1", []string{"0.0.0.0/0"}, []string{"::/0"})}}, true},
		{"part of IPv4", types.SecurityGroup{IpPermissionsEgress: []types.IpPermission{perm("-1", []string{"10.0.0.0/16"}, nil)}}, false},
		{"ingress only", types.SecurityGroup{IpPermissions: []types.IpPermission{perm("TCP", []string{"0.0.0.0/0"}, nil)}}, false},
		{"one protocol", types.SecurityGroup{IpPermissionsEgress: []types.IpPermission{perm("tcp", []string{"0.0.0.0/0"}, []string{"::/0"})}}, false},
	}
	for _, tt := range tests {
		if got := allowsAllEgress(tt.sg); got != tt.want {
			t.Errorf("%s: allowsAllEgress = %v, want %v", tt.name, got, tt.want)
		}
	}
}
