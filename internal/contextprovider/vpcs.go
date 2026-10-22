// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package contextprovider

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

// vpcProvider describes the one VPC matching a filter, with its subnets grouped by type and name: upstream's VpcNetworkContextProviderPlugin.
//
// It differs from upstream in two ways.
// It reads every page of the EC2 calls, where upstream reads the first.
// A VPC without subnets is a provider error, where upstream fails with a TypeError, unless the query asks for asymmetric subnets.
type vpcProvider struct{}

type vpcQuery struct {
	Filter                  map[string]string `json:"filter"`
	SubnetGroupNameTag      string            `json:"subnetGroupNameTag"`
	ReturnAsymmetricSubnets bool              `json:"returnAsymmetricSubnets"`
	ReturnVpnGateways       *bool             `json:"returnVpnGateways"`
}

// vpcContext is the value a VPC lookup returns, aws-cdk-lib's VpcContextResponse, its fields in upstream's order so that cdk.context.json is written as the TypeScript CLI writes it.
type vpcContext struct {
	VpcID                       string        `json:"vpcId"`
	VpcCidrBlock                string        `json:"vpcCidrBlock,omitzero"`
	OwnerAccountID              string        `json:"ownerAccountId,omitzero"`
	AvailabilityZones           []string      `json:"availabilityZones"`
	IsolatedSubnetIDs           []string      `json:"isolatedSubnetIds,omitzero"`
	IsolatedSubnetNames         []string      `json:"isolatedSubnetNames,omitzero"`
	IsolatedSubnetRouteTableIDs []string      `json:"isolatedSubnetRouteTableIds,omitzero"`
	PrivateSubnetIDs            []string      `json:"privateSubnetIds,omitzero"`
	PrivateSubnetNames          []string      `json:"privateSubnetNames,omitzero"`
	PrivateSubnetRouteTableIDs  []string      `json:"privateSubnetRouteTableIds,omitzero"`
	PublicSubnetIDs             []string      `json:"publicSubnetIds,omitzero"`
	PublicSubnetNames           []string      `json:"publicSubnetNames,omitzero"`
	PublicSubnetRouteTableIDs   []string      `json:"publicSubnetRouteTableIds,omitzero"`
	VpnGatewayID                string        `json:"vpnGatewayId,omitzero"`
	SubnetGroups                []subnetGroup `json:"subnetGroups,omitzero"`
}

// subnetGroup is one group of an asymmetric VPC: aws-cdk-lib's VpcSubnetGroup.
type subnetGroup struct {
	Name    string             `json:"name"`
	Type    string             `json:"type"`
	Subnets []asymmetricSubnet `json:"subnets"`
}

type asymmetricSubnet struct {
	SubnetID         string `json:"subnetId"`
	Cidr             string `json:"cidr,omitzero"`
	AvailabilityZone string `json:"availabilityZone"`
	RouteTableID     string `json:"routeTableId"`
}

// The subnet types, as aws-cdk-lib's aws-cdk:subnet-type tag and VpcSubnetGroupType spell them.
const (
	subnetPublic   = "Public"
	subnetPrivate  = "Private"
	subnetIsolated = "Isolated"
)

type subnet struct {
	az, cidr, typ, name, id, routeTableID string
}

func (vpcProvider) Value(ctx context.Context, q Query) (any, error) {
	var props vpcQuery
	if err := decodeProps(q, &props); err != nil {
		return nil, err
	}
	cfg, err := q.Config(ctx)
	if err != nil {
		return nil, err
	}
	client := ec2.NewFromConfig(cfg)
	vpc, err := findVpc(ctx, q, client, props)
	if err != nil {
		return nil, err
	}
	return readVpc(ctx, q, client, vpc, props)
}

func findVpc(ctx context.Context, q Query, client *ec2.Client, props vpcQuery) (types.Vpc, error) {
	in := &ec2.DescribeVpcsInput{}
	for _, k := range slices.Sorted(maps.Keys(props.Filter)) {
		in.Filters = append(in.Filters, types.Filter{Name: aws.String(k), Values: []string{props.Filter[k]}})
	}
	if err := q.Messages.Debug(ctx, "Listing VPCs in "+q.Environment.Account+":"+q.Environment.Region); err != nil {
		return types.Vpc{}, err
	}
	var vpcs []types.Vpc
	for p := ec2.NewDescribeVpcsPaginator(client, in); p.HasMorePages(); {
		page, err := p.NextPage(ctx)
		if err != nil {
			return types.Vpc{}, err
		}
		vpcs = append(vpcs, page.Vpcs...)
	}
	switch len(vpcs) {
	case 0:
		return types.Vpc{}, providerError("VpcNotFound", "Could not find any VPCs matching %s", q.Props)
	case 1:
		return vpcs[0], nil
	default:
		return types.Vpc{}, providerError("MultipleVpcsFound", "Found %d VPCs matching %s; please narrow the search criteria", len(vpcs), q.Props)
	}
}

func readVpc(ctx context.Context, q Query, client *ec2.Client, vpc types.Vpc, props vpcQuery) (*vpcContext, error) {
	vpcID := aws.ToString(vpc.VpcId)
	if err := q.Messages.Debug(ctx, "Describing VPC "+vpcID); err != nil {
		return nil, err
	}
	byVpc := []types.Filter{{Name: aws.String("vpc-id"), Values: []string{vpcID}}}

	var listed []types.Subnet
	for p := ec2.NewDescribeSubnetsPaginator(client, &ec2.DescribeSubnetsInput{Filters: byVpc}); p.HasMorePages(); {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		listed = append(listed, page.Subnets...)
	}
	var tables routeTables
	for p := ec2.NewDescribeRouteTablesPaginator(client, &ec2.DescribeRouteTablesInput{Filters: byVpc}); p.HasMorePages(); {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		tables.tables = append(tables.tables, page.RouteTables...)
	}
	tables.findMain()

	// Each subnet's type is its aws-cdk:subnet-type tag; without one, it is Public if it maps public IPs or routes to an internet gateway, Private if it routes 0.0.0.0/0 to a NAT or transit gateway, and Isolated otherwise.
	// Its name is its subnet group name tag, or its type.
	subnets := make([]subnet, 0, len(listed))
	for _, s := range listed {
		id := aws.ToString(s.SubnetId)
		typ, tagged := tag("aws-cdk:subnet-type", s.Tags)
		switch {
		case tagged:
		case aws.ToBool(s.MapPublicIpOnLaunch), tables.routesTo(id, toInternetGateway):
			typ = subnetPublic
		case tables.routesTo(id, toNatGateway), tables.routesTo(id, toTransitGateway):
			typ = subnetPrivate
		default:
			typ = subnetIsolated
		}
		if typ != subnetPublic && typ != subnetPrivate && typ != subnetIsolated {
			return nil, providerError("InvalidSubnetType", "Subnet %s has invalid subnet type %s (must be %s, %s or %s)", deref(s.SubnetArn), typ, subnetPublic, subnetPrivate, subnetIsolated)
		}
		if props.SubnetGroupNameTag != "" {
			if v, _ := tag(props.SubnetGroupNameTag, s.Tags); v == "" {
				return nil, providerError("MissingSubnetGroupTag", "Invalid subnetGroupNameTag: Subnet %s does not have an associated tag with Key='%s'", deref(s.SubnetArn), props.SubnetGroupNameTag)
			}
		}
		nameTag := props.SubnetGroupNameTag
		if nameTag == "" {
			nameTag = "aws-cdk:subnet-name"
		}
		name, _ := tag(nameTag, s.Tags)
		if name == "" {
			name = typ
		}
		routeTableID := tables.routeTableID(id)
		if routeTableID == "" {
			return nil, providerError("MissingRouteTable", "Subnet %s does not have an associated route table (and there is no \"main\" table)", deref(s.SubnetArn))
		}
		subnets = append(subnets, subnet{az: aws.ToString(s.AvailabilityZone), cidr: aws.ToString(s.CidrBlock), typ: typ, name: name, id: id, routeTableID: routeTableID})
	}

	out := &vpcContext{VpcID: vpcID, VpcCidrBlock: aws.ToString(vpc.CidrBlock), OwnerAccountID: aws.ToString(vpc.OwnerId), AvailabilityZones: []string{}}
	groups := groupSubnets(subnets)
	if props.ReturnAsymmetricSubnets {
		out.SubnetGroups = []subnetGroup{}
		for _, g := range groups {
			sg := subnetGroup{Name: g[0].name, Type: g[0].typ}
			for _, s := range g {
				sg.Subnets = append(sg.Subnets, asymmetricSubnet{SubnetID: s.id, Cidr: s.cidr, AvailabilityZone: s.az, RouteTableID: s.routeTableID})
			}
			out.SubnetGroups = append(out.SubnetGroups, sg)
		}
	} else {
		if len(groups) == 0 {
			return nil, providerError("VpcHasNoSubnets", "VPC %s has no subnets", vpcID)
		}
		out.AvailabilityZones = azsOf(groups[0])
		for _, g := range groups {
			if azs := azsOf(g); !slices.Equal(azs, out.AvailabilityZones) {
				return nil, providerError("InconsistentSubnetAzs", "Not all subnets in VPC have the same AZs: %s vs %s", strings.Join(azs, ","), strings.Join(out.AvailabilityZones, ","))
			}
		}
		for _, g := range groups {
			var ids, names, rts *[]string
			switch g[0].typ {
			case subnetIsolated:
				ids, names, rts = &out.IsolatedSubnetIDs, &out.IsolatedSubnetNames, &out.IsolatedSubnetRouteTableIDs
			case subnetPrivate:
				ids, names, rts = &out.PrivateSubnetIDs, &out.PrivateSubnetNames, &out.PrivateSubnetRouteTableIDs
			case subnetPublic:
				ids, names, rts = &out.PublicSubnetIDs, &out.PublicSubnetNames, &out.PublicSubnetRouteTableIDs
			}
			*names = append(*names, g[0].name)
			for _, s := range g {
				*ids = append(*ids, s.id)
				*rts = append(*rts, s.routeTableID)
			}
		}
	}

	if props.ReturnVpnGateways == nil || *props.ReturnVpnGateways {
		gw, err := client.DescribeVpnGateways(ctx, &ec2.DescribeVpnGatewaysInput{Filters: []types.Filter{
			{Name: aws.String("attachment.vpc-id"), Values: []string{vpcID}},
			{Name: aws.String("attachment.state"), Values: []string{"attached"}},
			{Name: aws.String("state"), Values: []string{"available"}},
		}})
		if err != nil {
			return nil, err
		}
		if len(gw.VpnGateways) == 1 {
			out.VpnGatewayID = aws.ToString(gw.VpnGateways[0].VpnGatewayId)
		}
	}
	return out, nil
}

// groupSubnets groups subnets by type and name, in the order each group first appears, and sorts each group by availability zone.
// Upstream sorts with localeCompare, which orders availability zone names, lower-case letters, digits and hyphens, as a byte comparison does.
func groupSubnets(subnets []subnet) [][]subnet {
	type key struct{ typ, name string }
	var order []key
	byKey := map[key][]subnet{}
	for _, s := range subnets {
		k := key{s.typ, s.name}
		if _, ok := byKey[k]; !ok {
			order = append(order, k)
		}
		byKey[k] = append(byKey[k], s)
	}
	groups := make([][]subnet, len(order))
	for i, k := range order {
		g := byKey[k]
		slices.SortStableFunc(g, func(a, b subnet) int { return strings.Compare(a.az, b.az) })
		groups[i] = g
	}
	return groups
}

func azsOf(g []subnet) []string {
	azs := make([]string, len(g))
	for i, s := range g {
		azs[i] = s.az
	}
	return azs
}

// tag returns the value of the tag named name, and whether there is one.
func tag(name string, tags []types.Tag) (string, bool) {
	for _, t := range tags {
		if aws.ToString(t.Key) == name {
			return aws.ToString(t.Value), true
		}
	}
	return "", false
}

// routeTables are a VPC's route tables: upstream's RouteTables.
type routeTables struct {
	tables []types.RouteTable
	main   *types.RouteTable
}

func (r *routeTables) findMain() {
	for i, t := range r.tables {
		if slices.ContainsFunc(t.Associations, func(a types.RouteTableAssociation) bool { return aws.ToBool(a.Main) }) {
			r.main = &r.tables[i]
			return
		}
	}
}

// forSubnet returns the table associated with the subnet, or nil.
func (r *routeTables) forSubnet(subnetID string) *types.RouteTable {
	for i, t := range r.tables {
		if slices.ContainsFunc(t.Associations, func(a types.RouteTableAssociation) bool { return aws.ToString(a.SubnetId) == subnetID }) {
			return &r.tables[i]
		}
	}
	return nil
}

// routeTableID returns the ID of the subnet's table, or of the main table, or "".
func (r *routeTables) routeTableID(subnetID string) string {
	if t := r.forSubnet(subnetID); t != nil && aws.ToString(t.RouteTableId) != "" {
		return *t.RouteTableId
	}
	if r.main != nil {
		return aws.ToString(r.main.RouteTableId)
	}
	return ""
}

// routesTo reports whether the subnet's table, or else the main table, has a route matching match.
func (r *routeTables) routesTo(subnetID string, match func(types.Route) bool) bool {
	t := r.forSubnet(subnetID)
	if t == nil {
		t = r.main
	}
	return t != nil && slices.ContainsFunc(t.Routes, match)
}

func toInternetGateway(r types.Route) bool {
	return strings.HasPrefix(aws.ToString(r.GatewayId), "igw-")
}

func toNatGateway(r types.Route) bool {
	return aws.ToString(r.NatGatewayId) != "" && aws.ToString(r.DestinationCidrBlock) == "0.0.0.0/0"
}

func toTransitGateway(r types.Route) bool {
	return aws.ToString(r.TransitGatewayId) != "" && aws.ToString(r.DestinationCidrBlock) == "0.0.0.0/0"
}
