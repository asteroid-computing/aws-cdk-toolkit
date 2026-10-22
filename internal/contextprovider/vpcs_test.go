// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package contextprovider

import (
	"encoding/xml"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
)

type vpcsXML struct {
	XMLName   xml.Name `xml:"DescribeVpcsResponse"`
	Vpcs      []vpcXML `xml:"vpcSet>item"`
	NextToken string   `xml:"nextToken,omitempty"`
}

type vpcXML struct {
	ID      string `xml:"vpcId"`
	Cidr    string `xml:"cidrBlock,omitempty"`
	OwnerID string `xml:"ownerId,omitempty"`
}

type subnetsXML struct {
	XMLName   xml.Name    `xml:"DescribeSubnetsResponse"`
	Subnets   []subnetXML `xml:"subnetSet>item"`
	NextToken string      `xml:"nextToken,omitempty"`
}

type subnetXML struct {
	ID       string   `xml:"subnetId"`
	AZ       string   `xml:"availabilityZone"`
	PublicIP bool     `xml:"mapPublicIpOnLaunch"`
	Cidr     string   `xml:"cidrBlock,omitempty"`
	Tags     []tagXML `xml:"tagSet>item,omitempty"`
}

type tagXML struct {
	Key   string `xml:"key"`
	Value string `xml:"value"`
}

type routeTablesXML struct {
	XMLName   xml.Name        `xml:"DescribeRouteTablesResponse"`
	Tables    []routeTableXML `xml:"routeTableSet>item"`
	NextToken string          `xml:"nextToken,omitempty"`
}

type routeTableXML struct {
	ID           string     `xml:"routeTableId"`
	Associations []assocXML `xml:"associationSet>item"`
	Routes       []routeXML `xml:"routeSet>item"`
}

type assocXML struct {
	SubnetID string `xml:"subnetId,omitempty"`
	Main     bool   `xml:"main"`
}

type routeXML struct {
	Destination    string `xml:"destinationCidrBlock,omitempty"`
	Gateway        string `xml:"gatewayId,omitempty"`
	NatGateway     string `xml:"natGatewayId,omitempty"`
	TransitGateway string `xml:"transitGatewayId,omitempty"`
	Peering        string `xml:"vpcPeeringConnectionId,omitempty"`
}

type vpnGatewaysXML struct {
	XMLName  xml.Name `xml:"DescribeVpnGatewaysResponse"`
	Gateways []string `xml:"vpnGatewaySet>item>vpnGatewayId"`
}

var (
	igwRoute = routeXML{Destination: "0.0.0.0/0", Gateway: "igw-xxxxxx"}
	natRoute = routeXML{Destination: "0.0.0.0/0", NatGateway: "nat-xxxxxx"}
)

func localRoute(cidr string) routeXML { return routeXML{Destination: cidr, Gateway: "local"} }

// vpcFake returns an AWS fake answering as upstream's vpcs tests set it up before each test: one VPC with a public and a private subnet, and a VPN gateway.
func vpcFake(t *testing.T) *awsFake {
	f := newAWSFake(t)
	f.On("DescribeVpcs", awsfake.XMLBody(vpcsXML{Vpcs: []vpcXML{{"vpc-1234567", "1.1.1.1/16", "123456789012"}}}))
	f.On("DescribeSubnets", awsfake.XMLBody(subnetsXML{Subnets: []subnetXML{
		{ID: "sub-123456", AZ: "bermuda-triangle-1337", PublicIP: true},
		{ID: "sub-789012", AZ: "bermuda-triangle-1337"},
	}}))
	f.On("DescribeRouteTables", awsfake.XMLBody(routeTablesXML{Tables: []routeTableXML{
		{ID: "rtb-123456", Associations: []assocXML{{SubnetID: "sub-123456"}}, Routes: []routeXML{localRoute("1.1.1.1/24"), igwRoute}},
		{ID: "rtb-789012", Associations: []assocXML{{SubnetID: "sub-789012"}}, Routes: []routeXML{localRoute("1.1.2.1/24"), natRoute}},
	}}))
	f.On("DescribeVpnGateways", awsfake.XMLBody(vpnGatewaysXML{Gateways: []string{"gw-abcdef"}}))
	return f
}

const vpcQueryProps = `{"account": "123456789012", "region": "us-east-1", "filter": {"foo": "bar"}}`

// wantVpcCalls checks the filters of the calls a lookup of vpc-1234567 makes.
func wantVpcCalls(t *testing.T, f *awsFake, vpnGateways bool) {
	t.Helper()
	awsfake.WantParams(t, f.CallsTo("DescribeVpcs")[0], map[string]string{"Filter.1.Name": "foo", "Filter.1.Value.1": "bar"})
	byVpc := map[string]string{"Filter.1.Name": "vpc-id", "Filter.1.Value.1": "vpc-1234567"}
	awsfake.WantParams(t, f.CallsTo("DescribeSubnets")[0], byVpc)
	awsfake.WantParams(t, f.CallsTo("DescribeRouteTables")[0], byVpc)
	if !vpnGateways {
		return
	}
	awsfake.WantParams(t, f.CallsTo("DescribeVpnGateways")[0], map[string]string{
		"Filter.1.Name": "attachment.vpc-id", "Filter.1.Value.1": "vpc-1234567",
		"Filter.2.Name": "attachment.state", "Filter.2.Value.1": "attached",
		"Filter.3.Name": "state", "Filter.3.Value.1": "available",
	})
}

const defaultVpc = `{"vpcId": "vpc-1234567", "vpcCidrBlock": "1.1.1.1/16", "ownerAccountId": "123456789012", "availabilityZones": ["bermuda-triangle-1337"],
	"privateSubnetIds": ["sub-789012"], "privateSubnetNames": ["Private"], "privateSubnetRouteTableIds": ["rtb-789012"],
	"publicSubnetIds": ["sub-123456"], "publicSubnetNames": ["Public"], "publicSubnetRouteTableIds": ["rtb-123456"], "vpnGatewayId": "gw-abcdef"}`

func TestVpc(t *testing.T) {
	f := vpcFake(t)
	f.wantValue(vpcProvider{}, vpcQueryProps, defaultVpc)
	wantVpcCalls(t, f, true)
}

func TestVpcNotFound(t *testing.T) {
	f := vpcFake(t)
	f.On("DescribeVpcs", awsfake.XMLBody(vpcsXML{}))
	_, err := f.value(vpcProvider{}, vpcQueryProps)
	wantError(t, err, "VpcNotFound", "^Could not find any VPCs matching ")

	f.On("DescribeVpcs", awsfake.XMLBody(vpcsXML{Vpcs: []vpcXML{{ID: "vpc-1"}, {ID: "vpc-2"}}}))
	_, err = f.value(vpcProvider{}, vpcQueryProps)
	wantError(t, err, "MultipleVpcsFound", "^Found 2 VPCs matching .*; please narrow the search criteria$")
}

func TestVpcSubnetGroupNameTag(t *testing.T) {
	f := vpcFake(t)
	_, err := f.value(vpcProvider{}, `{"account": "123456789012", "region": "us-east-1", "subnetGroupNameTag": "DOES_NOT_EXIST", "filter": {"foo": "bar"}}`)
	wantError(t, err, "MissingSubnetGroupTag", `^Invalid subnetGroupNameTag: Subnet .* does not have an associated tag with Key='DOES_NOT_EXIST'$`)
	wantVpcCalls(t, f, false)

	f = vpcFake(t)
	f.On("DescribeSubnets", awsfake.XMLBody(subnetsXML{Subnets: []subnetXML{
		{ID: "sub-123456", AZ: "bermuda-triangle-1337", PublicIP: true, Tags: []tagXML{{"DOES_EXIST", "SubnetName1"}}},
		{ID: "sub-789012", AZ: "bermuda-triangle-1337", Tags: []tagXML{{"DOES_EXIST", "SubnetName2"}}},
	}}))
	f.wantValue(vpcProvider{}, `{"account": "123456789012", "region": "us-east-1", "subnetGroupNameTag": "DOES_EXIST", "filter": {"foo": "bar"}}`, `{"vpcId": "vpc-1234567", "vpcCidrBlock": "1.1.1.1/16", "ownerAccountId": "123456789012", "availabilityZones": ["bermuda-triangle-1337"],
		"privateSubnetIds": ["sub-789012"], "privateSubnetNames": ["SubnetName2"], "privateSubnetRouteTableIds": ["rtb-789012"],
		"publicSubnetIds": ["sub-123456"], "publicSubnetNames": ["SubnetName1"], "publicSubnetRouteTableIds": ["rtb-123456"], "vpnGatewayId": "gw-abcdef"}`)
	wantVpcCalls(t, f, true)
}

func TestVpcMainRouteTable(t *testing.T) {
	f := vpcFake(t)
	f.On("DescribeRouteTables", awsfake.XMLBody(routeTablesXML{Tables: []routeTableXML{
		{ID: "rtb-123456", Associations: []assocXML{{SubnetID: "sub-123456"}}, Routes: []routeXML{localRoute("1.1.1.1/24"), igwRoute}},
		{ID: "rtb-789012", Associations: []assocXML{{Main: true}}, Routes: []routeXML{localRoute("1.1.2.1/24"), natRoute}},
	}}))
	f.wantValue(vpcProvider{}, vpcQueryProps, defaultVpc)
	wantVpcCalls(t, f, true)
}

// A subnet that does not map public IPs gets its type from the routes of its table.
func TestVpcSubnetTypeByRouteTable(t *testing.T) {
	peering := routeXML{Destination: "10.0.2.0/26", Peering: "pcx-xxxxxx"}
	tests := []struct {
		name   string
		routes []routeXML
		want   string
	}{
		{"public", []routeXML{peering, localRoute("10.0.1.0/24"), igwRoute}, `"publicSubnetIds": ["sub-123456"], "publicSubnetNames": ["Public"], "publicSubnetRouteTableIds": ["rtb-123456"]`},
		{"private by NAT gateway", []routeXML{peering, localRoute("10.0.1.0/24"), natRoute}, `"privateSubnetIds": ["sub-123456"], "privateSubnetNames": ["Private"], "privateSubnetRouteTableIds": ["rtb-123456"]`},
		{"private by transit gateway", []routeXML{peering, localRoute("10.0.1.0/24"), {Destination: "0.0.0.0/0", TransitGateway: "tgw-xxxxxx"}}, `"privateSubnetIds": ["sub-123456"], "privateSubnetNames": ["Private"], "privateSubnetRouteTableIds": ["rtb-123456"]`},
		{"isolated", []routeXML{localRoute("10.0.1.0/24")}, `"isolatedSubnetIds": ["sub-123456"], "isolatedSubnetNames": ["Isolated"], "isolatedSubnetRouteTableIds": ["rtb-123456"]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := vpcFake(t)
			f.On("DescribeSubnets", awsfake.XMLBody(subnetsXML{Subnets: []subnetXML{{ID: "sub-123456", AZ: "bermuda-triangle-1337"}}}))
			f.On("DescribeRouteTables", awsfake.XMLBody(routeTablesXML{Tables: []routeTableXML{{ID: "rtb-123456", Associations: []assocXML{{SubnetID: "sub-123456"}}, Routes: tt.routes}}}))
			f.On("DescribeVpnGateways", awsfake.XMLBody(vpnGatewaysXML{}))
			f.wantValue(vpcProvider{}, vpcQueryProps, `{"vpcId": "vpc-1234567", "vpcCidrBlock": "1.1.1.1/16", "ownerAccountId": "123456789012", "availabilityZones": ["bermuda-triangle-1337"], `+tt.want+`}`)
			wantVpcCalls(t, f, true)
		})
	}
}

// asymmetricFake returns an AWS fake answering as upstream's asymmetric-vpcs tests set it up: a VPC without an owner, and no VPN gateway.
func asymmetricFake(t *testing.T, subnets []subnetXML, tables []routeTableXML) *awsFake {
	f := newAWSFake(t)
	f.On("DescribeVpcs", awsfake.XMLBody(vpcsXML{Vpcs: []vpcXML{{ID: "vpc-1234567", Cidr: "1.1.1.1/16"}}}))
	f.On("DescribeSubnets", awsfake.XMLBody(subnetsXML{Subnets: subnets}))
	f.On("DescribeRouteTables", awsfake.XMLBody(routeTablesXML{Tables: tables}))
	f.On("DescribeVpnGateways", awsfake.XMLBody(vpnGatewaysXML{}))
	return f
}

const asymmetricProps = `{"account": "123456789012", "region": "us-east-1", "filter": {"foo": "bar"}, "returnAsymmetricSubnets": true}`

func TestVpcAsymmetric(t *testing.T) {
	f := asymmetricFake(t,
		[]subnetXML{{ID: "sub-123456", AZ: "bermuda-triangle-1337", PublicIP: true, Cidr: "1.1.1.1/24"}, {ID: "sub-789012", AZ: "bermuda-triangle-1337", Cidr: "1.1.2.1/24"}},
		[]routeTableXML{
			{ID: "rtb-123456", Associations: []assocXML{{SubnetID: "sub-123456"}}, Routes: []routeXML{localRoute("1.1.1.1/24"), igwRoute}},
			{ID: "rtb-789012", Associations: []assocXML{{SubnetID: "sub-789012"}}, Routes: []routeXML{localRoute("1.1.2.1/24"), natRoute}},
		})
	f.On("DescribeVpnGateways", awsfake.XMLBody(vpnGatewaysXML{Gateways: []string{"gw-abcdef"}}))
	f.wantValue(vpcProvider{}, asymmetricProps, `{"vpcId": "vpc-1234567", "vpcCidrBlock": "1.1.1.1/16", "availabilityZones": [], "vpnGatewayId": "gw-abcdef", "subnetGroups": [
		{"name": "Public", "type": "Public", "subnets": [{"subnetId": "sub-123456", "cidr": "1.1.1.1/24", "availabilityZone": "bermuda-triangle-1337", "routeTableId": "rtb-123456"}]},
		{"name": "Private", "type": "Private", "subnets": [{"subnetId": "sub-789012", "cidr": "1.1.2.1/24", "availabilityZone": "bermuda-triangle-1337", "routeTableId": "rtb-789012"}]}]}`)
	wantVpcCalls(t, f, true)
}

var asymmetricTables = []routeTableXML{
	{ID: "rtb-123456", Associations: []assocXML{{SubnetID: "pri-sub-in-1b"}}, Routes: []routeXML{natRoute}},
	{ID: "rtb-789012", Associations: []assocXML{{Main: true}}, Routes: []routeXML{igwRoute}},
}

func TestVpcAsymmetricAZs(t *testing.T) {
	f := asymmetricFake(t, []subnetXML{
		{ID: "pri-sub-in-1b", AZ: "us-west-1b", Cidr: "1.1.1.1/24"},
		{ID: "pub-sub-in-1c", AZ: "us-west-1c", PublicIP: true, Cidr: "1.1.2.1/24"},
		{ID: "pub-sub-in-1b", AZ: "us-west-1b", PublicIP: true, Cidr: "1.1.3.1/24"},
		{ID: "pub-sub-in-1a", AZ: "us-west-1a", PublicIP: true, Cidr: "1.1.4.1/24"},
	}, asymmetricTables)
	f.wantValue(vpcProvider{}, asymmetricProps, `{"vpcId": "vpc-1234567", "vpcCidrBlock": "1.1.1.1/16", "availabilityZones": [], "subnetGroups": [
		{"name": "Private", "type": "Private", "subnets": [{"subnetId": "pri-sub-in-1b", "cidr": "1.1.1.1/24", "availabilityZone": "us-west-1b", "routeTableId": "rtb-123456"}]},
		{"name": "Public", "type": "Public", "subnets": [
			{"subnetId": "pub-sub-in-1a", "cidr": "1.1.4.1/24", "availabilityZone": "us-west-1a", "routeTableId": "rtb-789012"},
			{"subnetId": "pub-sub-in-1b", "cidr": "1.1.3.1/24", "availabilityZone": "us-west-1b", "routeTableId": "rtb-789012"},
			{"subnetId": "pub-sub-in-1c", "cidr": "1.1.2.1/24", "availabilityZone": "us-west-1c", "routeTableId": "rtb-789012"}]}]}`)

	// Asked for symmetric subnets, the same VPC fails.
	_, err := f.value(vpcProvider{}, vpcQueryProps)
	wantError(t, err, "InconsistentSubnetAzs", "^Not all subnets in VPC have the same AZs: us-west-1a,us-west-1b,us-west-1c vs us-west-1b$")
}

func TestVpcAsymmetricNameTag(t *testing.T) {
	tier := func(v string) []tagXML { return []tagXML{{"Tier", v}} }
	f := asymmetricFake(t, []subnetXML{
		{ID: "pri-sub-in-1b", AZ: "us-west-1b", Tags: tier("restricted")},
		{ID: "pub-sub-in-1c", AZ: "us-west-1c", PublicIP: true, Tags: tier("connectivity")},
		{ID: "pub-sub-in-1b", AZ: "us-west-1b", PublicIP: true, Tags: tier("connectivity")},
		{ID: "pub-sub-in-1a", AZ: "us-west-1a", PublicIP: true, Tags: tier("connectivity")},
	}, asymmetricTables)
	f.wantValue(vpcProvider{}, `{"account": "123456789012", "region": "us-east-1", "filter": {"foo": "bar"}, "returnAsymmetricSubnets": true, "subnetGroupNameTag": "Tier"}`, `{"vpcId": "vpc-1234567", "vpcCidrBlock": "1.1.1.1/16", "availabilityZones": [], "subnetGroups": [
		{"name": "restricted", "type": "Private", "subnets": [{"subnetId": "pri-sub-in-1b", "availabilityZone": "us-west-1b", "routeTableId": "rtb-123456"}]},
		{"name": "connectivity", "type": "Public", "subnets": [
			{"subnetId": "pub-sub-in-1a", "availabilityZone": "us-west-1a", "routeTableId": "rtb-789012"},
			{"subnetId": "pub-sub-in-1b", "availabilityZone": "us-west-1b", "routeTableId": "rtb-789012"},
			{"subnetId": "pub-sub-in-1c", "availabilityZone": "us-west-1c", "routeTableId": "rtb-789012"}]}]}`)
}

// Unlike upstream, the provider reads every page.
func TestVpcPaging(t *testing.T) {
	f := vpcFake(t)
	f.On("DescribeSubnets",
		awsfake.XMLBody(subnetsXML{Subnets: []subnetXML{{ID: "sub-123456", AZ: "bermuda-triangle-1337", PublicIP: true}}, NextToken: "page2"}),
		awsfake.XMLBody(subnetsXML{Subnets: []subnetXML{{ID: "sub-789012", AZ: "bermuda-triangle-1337"}}}),
	)
	f.wantValue(vpcProvider{}, vpcQueryProps, defaultVpc)
	if calls := f.CallsTo("DescribeSubnets"); len(calls) != 2 || calls[1].Params.Get("NextToken") != "page2" {
		t.Errorf("DescribeSubnets calls = %+v", calls)
	}
}

// Unlike upstream, which fails with a TypeError, a VPC without subnets is a provider error, unless asymmetric subnets are asked for.
func TestVpcWithoutSubnets(t *testing.T) {
	f := vpcFake(t)
	f.On("DescribeSubnets", awsfake.XMLBody(subnetsXML{}))
	_, err := f.value(vpcProvider{}, vpcQueryProps)
	wantError(t, err, "VpcHasNoSubnets", "^VPC vpc-1234567 has no subnets$")

	f.wantValue(vpcProvider{}, `{"account": "123456789012", "region": "us-east-1", "filter": {"foo": "bar"}, "returnAsymmetricSubnets": true}`, `{"vpcId": "vpc-1234567", "vpcCidrBlock": "1.1.1.1/16", "ownerAccountId": "123456789012", "availabilityZones": [], "vpnGatewayId": "gw-abcdef", "subnetGroups": []}`)
}

func TestVpcOptions(t *testing.T) {
	f := vpcFake(t)
	f.wantValue(vpcProvider{}, `{"account": "123456789012", "region": "us-east-1", "filter": {"foo": "bar"}, "returnVpnGateways": false}`, `{"vpcId": "vpc-1234567", "vpcCidrBlock": "1.1.1.1/16", "ownerAccountId": "123456789012", "availabilityZones": ["bermuda-triangle-1337"],
		"privateSubnetIds": ["sub-789012"], "privateSubnetNames": ["Private"], "privateSubnetRouteTableIds": ["rtb-789012"],
		"publicSubnetIds": ["sub-123456"], "publicSubnetNames": ["Public"], "publicSubnetRouteTableIds": ["rtb-123456"]}`)
	if calls := f.CallsTo("DescribeVpnGateways"); len(calls) != 0 {
		t.Errorf("looked up VPN gateways when asked not to: %+v", calls)
	}

	// A subnet-type tag decides the type, and one that is not a type is an error.
	f.On("DescribeSubnets", awsfake.XMLBody(subnetsXML{Subnets: []subnetXML{{ID: "sub-123456", AZ: "bermuda-triangle-1337", PublicIP: true, Tags: []tagXML{{"aws-cdk:subnet-type", "Isolated"}, {"aws-cdk:subnet-name", "Data"}}}}}))
	f.wantValue(vpcProvider{}, vpcQueryProps, `{"vpcId": "vpc-1234567", "vpcCidrBlock": "1.1.1.1/16", "ownerAccountId": "123456789012", "availabilityZones": ["bermuda-triangle-1337"],
		"isolatedSubnetIds": ["sub-123456"], "isolatedSubnetNames": ["Data"], "isolatedSubnetRouteTableIds": ["rtb-123456"], "vpnGatewayId": "gw-abcdef"}`)
	f.On("DescribeSubnets", awsfake.XMLBody(subnetsXML{Subnets: []subnetXML{{ID: "sub-123456", AZ: "bermuda-triangle-1337", Tags: []tagXML{{"aws-cdk:subnet-type", "Bogus"}}}}}))
	_, err := f.value(vpcProvider{}, vpcQueryProps)
	wantError(t, err, "InvalidSubnetType", "^Subnet undefined has invalid subnet type Bogus \\(must be Public, Private or Isolated\\)$")

	// A subnet without a table of its own or a main table is an error.
	f.On("DescribeSubnets", awsfake.XMLBody(subnetsXML{Subnets: []subnetXML{{ID: "sub-none", AZ: "bermuda-triangle-1337"}}}))
	_, err = f.value(vpcProvider{}, vpcQueryProps)
	wantError(t, err, "MissingRouteTable", `^Subnet undefined does not have an associated route table \(and there is no "main" table\)$`)
}
