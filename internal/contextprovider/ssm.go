// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package contextprovider

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/jsonjs"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"
)

// ssmProvider reads an SSM parameter: upstream's SSMContextProviderPlugin.
type ssmProvider struct{}

func (ssmProvider) Value(ctx context.Context, q Query) (any, error) {
	var props struct {
		ParameterName *string `json:"parameterName"`

		// The schema declares these two only for Cloud Control queries; upstream reads them here too, untyped.
		IgnoreErrorOnMissingContext jsontext.Value `json:"ignoreErrorOnMissingContext"`
		DummyValue                  jsontext.Value `json:"dummyValue"`
	}
	if err := decodeProps(q, &props); err != nil {
		return nil, err
	}
	if props.ParameterName == nil {
		return nil, providerError("MissingParameterName", "parameterName must be provided in props for SSMContextProviderPlugin")
	}
	name := *props.ParameterName
	account, region := q.Environment.Account, q.Environment.Region
	if err := q.Messages.Debug(ctx, fmt.Sprintf("Reading SSM parameter %s:%s:%s", account, region, name)); err != nil {
		return nil, err
	}

	cfg, err := q.Config(ctx)
	if err != nil {
		return nil, err
	}
	out, err := ssm.NewFromConfig(cfg).GetParameter(ctx, &ssm.GetParameterInput{Name: &name})
	if _, ok := errors.AsType[*types.ParameterNotFound](err); ok {
		out, err = &ssm.GetParameterOutput{}, nil
	}
	if err != nil {
		return nil, err
	}
	if out.Parameter == nil || out.Parameter.Value == nil {
		if props.DummyValue != nil && props.IgnoreErrorOnMissingContext != nil && jsonjs.Truthy(props.IgnoreErrorOnMissingContext) {
			return props.DummyValue, nil
		}
		return nil, providerError("SsmParameterNotFound", "SSM parameter not available in account %s, region %s: %s", account, region, name)
	}
	return *out.Parameter.Value, nil
}
