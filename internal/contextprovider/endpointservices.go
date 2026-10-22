// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package contextprovider

import (
	"context"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
)

// endpointServiceAZProvider lists the availability zones a VPC endpoint service is available in: upstream's EndpointServiceAZContextProviderPlugin.
// A service whose details hold no zones gives an empty list, where upstream gives no value.
type endpointServiceAZProvider struct{}

func (endpointServiceAZProvider) Value(ctx context.Context, q Query) (any, error) {
	var props struct {
		ServiceName string `json:"serviceName"`
	}
	if err := decodeProps(q, &props); err != nil {
		return nil, err
	}
	where := q.Environment.Account + ":" + q.Environment.Region + ":" + props.ServiceName
	if err := q.Messages.Debug(ctx, "Reading AZs for "+where); err != nil {
		return nil, err
	}
	cfg, err := q.Config(ctx)
	if err != nil {
		return nil, err
	}
	out, err := ec2.NewFromConfig(cfg).DescribeVpcEndpointServices(ctx, &ec2.DescribeVpcEndpointServicesInput{ServiceNames: []string{props.ServiceName}})
	if err != nil {
		return nil, err
	}
	if len(out.ServiceDetails) == 0 {
		if err := q.Messages.Debug(ctx, "Could not retrieve service details for "+where); err != nil {
			return nil, err
		}
		return []string{}, nil
	}
	azs := out.ServiceDetails[0].AvailabilityZones
	if azs == nil {
		azs = []string{}
	}
	if err := q.Messages.Debug(ctx, fmt.Sprintf("Endpoint service %s is available in availability zones %s", where, strings.Join(azs, ","))); err != nil {
		return nil, err
	}
	return azs, nil
}
