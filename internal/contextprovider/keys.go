// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package contextprovider

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/jsonjs"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
)

// keyProvider finds the KMS key an alias names: upstream's KeyContextProviderPlugin.
type keyProvider struct{}

func (keyProvider) Value(ctx context.Context, q Query) (any, error) {
	var props struct {
		AliasName                   string         `json:"aliasName"`
		IgnoreErrorOnMissingContext jsontext.Value `json:"ignoreErrorOnMissingContext"`
		DummyValue                  jsontext.Value `json:"dummyValue"`
	}
	if err := decodeProps(q, &props); err != nil {
		return nil, err
	}
	cfg, err := q.Config(ctx)
	if err != nil {
		return nil, err
	}
	if err := q.Messages.Debug(ctx, "Listing keys in "+q.Environment.Account+":"+q.Environment.Region); err != nil {
		return nil, err
	}
	// Pages are followed while there is a NextMarker, as upstream does, whatever Truncated says.
	client := kms.NewFromConfig(cfg)
	for in := (&kms.ListAliasesInput{}); ; {
		page, err := client.ListAliases(ctx, in)
		if err != nil {
			return nil, err
		}
		for _, a := range page.Aliases {
			if aws.ToString(a.AliasName) != props.AliasName {
				continue
			}
			if a.TargetKeyId == nil {
				return nil, providerError("KeyMissingTargetId", "Could not find any key with alias named %s", props.AliasName)
			}
			if err := q.Messages.Debug(ctx, "Key found "+*a.TargetKeyId); err != nil {
				return nil, err
			}
			return struct {
				KeyID string `json:"keyId"`
			}{*a.TargetKeyId}, nil
		}
		if aws.ToString(page.NextMarker) == "" {
			break
		}
		in = &kms.ListAliasesInput{Marker: page.NextMarker}
	}

	// A missing key gives the dummy value's keyId, whatever it holds, when the query ignores missing context, as upstream has it.
	var dummy map[string]jsontext.Value
	if props.IgnoreErrorOnMissingContext != nil && jsonjs.Truthy(props.IgnoreErrorOnMissingContext) && json.Unmarshal(props.DummyValue, &dummy) == nil && dummy["keyId"] != nil {
		return struct {
			KeyID jsontext.Value `json:"keyId"`
		}{dummy["keyId"]}, nil
	}
	return nil, providerError("KeyNotFound", "Could not find any key with alias named %s", props.AliasName)
}
