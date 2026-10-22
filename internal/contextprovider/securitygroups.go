// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package contextprovider

import (
	"context"
	"slices"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

// securityGroupProvider finds the one security group with an ID or a name: upstream's SecurityGroupContextProviderPlugin.
type securityGroupProvider struct{}

func (securityGroupProvider) Value(ctx context.Context, q Query) (any, error) {
	var props struct {
		SecurityGroupID   string `json:"securityGroupId"`
		SecurityGroupName string `json:"securityGroupName"`
		VpcID             string `json:"vpcId"`
	}
	if err := decodeProps(q, &props); err != nil {
		return nil, err
	}
	if props.SecurityGroupID != "" && props.SecurityGroupName != "" {
		return nil, providerError("ConflictingSecurityGroupFilters", "'securityGroupId' and 'securityGroupName' can not be specified both when looking up a security group")
	}
	if props.SecurityGroupID == "" && props.SecurityGroupName == "" {
		return nil, providerError("MissingSecurityGroupFilter", "'securityGroupId' or 'securityGroupName' must be specified to look up a security group")
	}

	cfg, err := q.Config(ctx)
	if err != nil {
		return nil, err
	}
	in := &ec2.DescribeSecurityGroupsInput{}
	if props.SecurityGroupID != "" {
		in.GroupIds = []string{props.SecurityGroupID}
	}
	if props.VpcID != "" {
		in.Filters = append(in.Filters, types.Filter{Name: aws.String("vpc-id"), Values: []string{props.VpcID}})
	}
	if props.SecurityGroupName != "" {
		in.Filters = append(in.Filters, types.Filter{Name: aws.String("group-name"), Values: []string{props.SecurityGroupName}})
	}
	out, err := ec2.NewFromConfig(cfg).DescribeSecurityGroups(ctx, in)
	if err != nil {
		return nil, err
	}
	switch len(out.SecurityGroups) {
	case 0:
		return nil, providerError("SecurityGroupNotFound", "No security groups found matching %s", q.Props)
	case 1:
	default:
		return nil, providerError("MultipleSecurityGroupsFound", "More than one security groups found matching %s", q.Props)
	}
	sg := out.SecurityGroups[0]
	return struct {
		SecurityGroupID  string `json:"securityGroupId"`
		AllowAllOutbound bool   `json:"allowAllOutbound"`
	}{aws.ToString(sg.GroupId), allowsAllEgress(sg)}, nil
}

// allowsAllEgress reports whether the group lets all traffic out to every IPv4 and every IPv6 address: upstream's hasAllTrafficEgress.
func allowsAllEgress(sg types.SecurityGroup) bool {
	var v4, v6 bool
	for _, p := range sg.IpPermissionsEgress {
		if aws.ToString(p.IpProtocol) != "-1" {
			continue
		}
		v4 = v4 || slices.ContainsFunc(p.IpRanges, func(r types.IpRange) bool { return aws.ToString(r.CidrIp) == "0.0.0.0/0" })
		v6 = v6 || slices.ContainsFunc(p.Ipv6Ranges, func(r types.Ipv6Range) bool { return aws.ToString(r.CidrIpv6) == "::/0" })
	}
	return v4 && v6
}
