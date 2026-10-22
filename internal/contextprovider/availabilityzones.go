// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package contextprovider

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

// azProvider lists the available availability zones of a region: upstream's AZContextProviderPlugin.
// Upstream returns null for a zone without a name; this leaves it out.
type azProvider struct{}

func (azProvider) Value(ctx context.Context, q Query) (any, error) {
	if err := q.Messages.Debug(ctx, fmt.Sprintf("Reading AZs for %s:%s", q.Environment.Account, q.Environment.Region)); err != nil {
		return nil, err
	}
	cfg, err := q.Config(ctx)
	if err != nil {
		return nil, err
	}
	out, err := ec2.NewFromConfig(cfg).DescribeAvailabilityZones(ctx, &ec2.DescribeAvailabilityZonesInput{})
	if err != nil {
		return nil, err
	}
	azs := []string{}
	for _, z := range out.AvailabilityZones {
		if z.State == types.AvailabilityZoneStateAvailable && z.ZoneName != nil {
			azs = append(azs, *z.ZoneName)
		}
	}
	return azs, nil
}
