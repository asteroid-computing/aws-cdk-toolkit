// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package contextprovider

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

// amiProvider finds the newest AMI matching a search: upstream's AmiContextProviderPlugin.
type amiProvider struct{}

func (amiProvider) Value(ctx context.Context, q Query) (any, error) {
	var props struct {
		Owners  []string            `json:"owners"`
		Filters map[string][]string `json:"filters"`
	}
	if err := decodeProps(q, &props); err != nil {
		return nil, err
	}
	// Searching AMIs typically takes dozens of seconds, so this is info rather than debug, as upstream has it.
	if err := q.Messages.Info(ctx, fmt.Sprintf("Searching for AMI in %s:%s", q.Environment.Account, q.Environment.Region)); err != nil {
		return nil, err
	}
	if err := q.Messages.Debug(ctx, "AMI search parameters: "+string(q.Props)); err != nil {
		return nil, err
	}

	cfg, err := q.Config(ctx)
	if err != nil {
		return nil, err
	}
	in := &ec2.DescribeImagesInput{Owners: props.Owners}
	for _, k := range slices.Sorted(maps.Keys(props.Filters)) {
		in.Filters = append(in.Filters, types.Filter{Name: &k, Values: props.Filters[k]})
	}
	var images []types.Image
	for p := ec2.NewDescribeImagesPaginator(ec2.NewFromConfig(cfg), in); p.HasMorePages(); {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, i := range page.Images {
			if i.ImageId != nil {
				images = append(images, i)
			}
		}
	}
	if len(images) == 0 {
		return nil, providerError("AmiNotFound", "No AMI found that matched the search criteria")
	}

	// The newest first; an image without a creation date counts as created in 1970, as upstream has it.
	slices.SortStableFunc(images, func(a, b types.Image) int {
		return creationTime(b).Compare(creationTime(a))
	})
	newest := images[0]
	if err := q.Messages.Debug(ctx, fmt.Sprintf("Selected image '%s' created at '%s'", *newest.ImageId, deref(newest.CreationDate))); err != nil {
		return nil, err
	}
	return *newest.ImageId, nil
}

// creationTime returns when i was created, or the Unix epoch if that is unknown.
func creationTime(i types.Image) time.Time {
	if i.CreationDate != nil {
		if t, err := time.Parse(time.RFC3339, *i.CreationDate); err == nil {
			return t
		}
	}
	return time.Unix(0, 0)
}

// deref returns *s, or "undefined" for nil, as JavaScript formats a missing value.
func deref(s *string) string {
	if s == nil {
		return "undefined"
	}
	return *s
}
