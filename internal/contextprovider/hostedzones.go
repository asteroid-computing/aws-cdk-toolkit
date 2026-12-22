// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package contextprovider

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	"github.com/aws/aws-sdk-go-v2/service/route53/types"
)

// hostedZoneProvider finds the one hosted zone with a domain name, whatever its case: upstream's HostedZoneContextProviderPlugin.
//
// It differs from upstream in two ways.
// It reads on while ListHostedZonesByName's next page still starts with the name, where upstream reads one page and misses a zone when more than 100 share the name, such as private zones in many VPCs.
// A query without a domain name is named in the error, where upstream prints [object Object].
type hostedZoneProvider struct{}

func (hostedZoneProvider) Value(ctx context.Context, q Query) (any, error) {
	var props struct {
		DomainName  *string `json:"domainName"`
		PrivateZone *bool   `json:"privateZone"`
		VpcID       *string `json:"vpcId"`
	}
	if err := decodeProps(q, &props); err != nil {
		return nil, err
	}
	account, region := q.Environment.Account, q.Environment.Region
	if props.DomainName == nil {
		return nil, providerError("MissingDomainName", "HostedZoneProvider requires domainName property to be set in %s", q.Props)
	}
	domainName := *props.DomainName
	if err := q.Messages.Debug(ctx, fmt.Sprintf("Reading hosted zone %s:%s:%s", account, region, domainName)); err != nil {
		return nil, err
	}

	cfg, err := q.Config(ctx)
	if err != nil {
		return nil, err
	}
	r53 := route53.NewFromConfig(cfg)
	// DNS names are case-insensitive, and Route 53 returns them in lower case.
	queryName := strings.ToLower(domainName)
	fqdn := queryName
	if !strings.HasSuffix(fqdn, ".") {
		fqdn += "."
	}
	zones, err := zonesByName(ctx, r53, queryName, fqdn)
	if err != nil {
		return nil, err
	}

	candidates, err := filterZones(ctx, q, r53, zones, fqdn, props.PrivateZone != nil && *props.PrivateZone, aws.ToString(props.VpcID))
	if err != nil {
		return nil, err
	}
	if len(candidates) != 1 {
		found, _ := json.Marshal(candidates, json.OmitZeroStructFields(true))
		return nil, providerError("HostedZoneCountMismatch", "Found zones: %s for dns:%s, privateZone:%s, vpcId:%s, but wanted exactly 1 zone", found, domainName, formatBool(props.PrivateZone), deref(props.VpcID))
	}
	return struct {
		ID   *string `json:"Id"`
		Name *string `json:"Name"`
	}{candidates[0].Id, candidates[0].Name}, nil
}

// zonesByName lists the hosted zones from domainName on, reading further pages while they still start with fqdn.
func zonesByName(ctx context.Context, r53 *route53.Client, domainName, fqdn string) ([]types.HostedZone, error) {
	in := &route53.ListHostedZonesByNameInput{DNSName: &domainName}
	var zones []types.HostedZone
	for {
		out, err := r53.ListHostedZonesByName(ctx, in)
		if err != nil {
			return nil, err
		}
		zones = append(zones, out.HostedZones...)
		if !out.IsTruncated || strings.ToLower(deref(out.NextDNSName)) != fqdn {
			return zones, nil
		}
		in = &route53.ListHostedZonesByNameInput{DNSName: out.NextDNSName, HostedZoneId: out.NextHostedZoneId}
	}
}

// filterZones returns the zones named fqdn, which is in lower case, that are private or public as wanted, and associated with vpcID unless it is empty.
func filterZones(ctx context.Context, q Query, r53 *route53.Client, zones []types.HostedZone, fqdn string, private bool, vpcID string) ([]types.HostedZone, error) {
	if err := debugJSON(ctx, q, "Found the following zones ", zones); err != nil {
		return nil, err
	}
	candidates := slices.DeleteFunc(slices.Clone(zones), func(z types.HostedZone) bool { return strings.ToLower(deref(z.Name)) != fqdn })
	if err := debugJSON(ctx, q, "Found the following matched name zones ", candidates); err != nil {
		return nil, err
	}
	candidates = slices.DeleteFunc(candidates, func(z types.HostedZone) bool {
		return (z.Config != nil && z.Config.PrivateZone) != private
	})
	if vpcID == "" {
		return candidates, nil
	}
	var inVpc []types.HostedZone
	for _, z := range candidates {
		out, err := r53.GetHostedZone(ctx, &route53.GetHostedZoneInput{Id: z.Id})
		if err != nil {
			return nil, err
		}
		if len(out.VPCs) == 0 {
			if err := q.Messages.Debug(ctx, "Expected VPC for private zone but no VPC found "+deref(z.Id)); err != nil {
				return nil, err
			}
			continue
		}
		if slices.ContainsFunc(out.VPCs, func(v types.VPC) bool { return deref(v.VPCId) == vpcID }) {
			inVpc = append(inVpc, z)
		}
	}
	return inVpc, nil
}

func debugJSON(ctx context.Context, q Query, prefix string, v any) error {
	b, _ := json.Marshal(v, json.OmitZeroStructFields(true))
	return q.Messages.Debug(ctx, prefix+string(b))
}

// formatBool formats *b as JavaScript formats a boolean that may be missing.
func formatBool(b *bool) string {
	if b == nil {
		return "undefined"
	}
	return fmt.Sprint(*b)
}
