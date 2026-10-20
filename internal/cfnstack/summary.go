// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfnstack

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
)

// TemplateSummarizer is the CloudFormation operation [ResourceIdentifierSummaries] calls, which *cloudformation.Client satisfies.
type TemplateSummarizer interface {
	GetTemplateSummary(ctx context.Context, in *cloudformation.GetTemplateSummaryInput, opts ...func(*cloudformation.Options)) (*cloudformation.GetTemplateSummaryOutput, error)
}

// ResourceIdentifierSummaries returns the import identifiers of the resource types of the template body passes, from GetTemplateSummary: the call that ends upstream's resourceIdentifierSummaries, which orphaning's import mapping and G.13's import share (M.5-D8).
// A response without them sends a debug message, as upstream's does, and returns none.
func ResourceIdentifierSummaries(ctx context.Context, cfn TemplateSummarizer, io *iohelper.Helper, body TemplateBody) ([]types.ResourceIdentifierSummary, error) {
	in := &cloudformation.GetTemplateSummaryInput{}
	if body.Body != "" {
		in.TemplateBody = aws.String(body.Body)
	}
	if body.URL != "" {
		in.TemplateURL = aws.String(body.URL)
	}
	out, err := cfn.GetTemplateSummary(ctx, in)
	if err != nil {
		return nil, err
	}
	if out.ResourceIdentifierSummaries == nil {
		if err := io.Debugf(ctx, `GetTemplateSummary API call did not return "ResourceIdentifierSummaries"`); err != nil {
			return nil, err
		}
	}
	return out.ResourceIdentifierSummaries, nil
}
