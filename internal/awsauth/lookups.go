// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package awsauth

import (
	"context"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/contextprovider"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/aws/aws-sdk-go-v2/aws"
)

// Lookups returns the AWS access p gives context providers.
func (p *Provider) Lookups() contextprovider.AWS {
	return lookups{p}
}

type lookups struct {
	p *Provider
}

func (l lookups) ResolveEnvironment(ctx context.Context, env cloudassembly.Environment) (cloudassembly.Environment, error) {
	return l.p.ResolveEnvironment(ctx, env)
}

func (l lookups) Partition(ctx context.Context, env cloudassembly.Environment) (string, error) {
	return l.p.partition(ctx, env)
}

// Config is upstream's initContextProviderSdk: the configuration for reading env through the query's lookup role.
func (l lookups) Config(ctx context.Context, env cloudassembly.Environment, role contextprovider.LookupRole) (aws.Config, error) {
	cfg, _, err := l.p.ForEnvironment(ctx, env, ForReading, &Role{ARN: role.Arn, ExternalID: role.ExternalID, AdditionalOptions: role.AdditionalOptions})
	return cfg, err
}

// The environment variables that give a CDK app the default environment, as aws-cdk-lib's cx-api names them.
const (
	envDefaultRegion  = "CDK_DEFAULT_REGION"
	envDefaultAccount = "CDK_DEFAULT_ACCOUNT"
)

// AppEnv returns the environment variables that give a CDK app the default region and, when there is one, the default account: upstream's prepareDefaultEnvironment.
// An app with no default account still synthesizes; stacks that need one fail later.
func (p *Provider) AppEnv(ctx context.Context) (map[string]string, error) {
	env := map[string]string{envDefaultRegion: p.DefaultRegion()}
	if err := p.io.Notify(ctx, iohost.AssemblyI0010.Msg(`Setting "`+envDefaultRegion+`" environment variable to `+env[envDefaultRegion], nil)); err != nil {
		return nil, err
	}
	a, ok, err := p.DefaultAccount(ctx)
	if err != nil || !ok {
		return env, err
	}
	env[envDefaultAccount] = a.ID
	if err := p.io.Notify(ctx, iohost.AssemblyI0010.Msg(`Setting "`+envDefaultAccount+`" environment variable to `+a.ID, nil)); err != nil {
		return nil, err
	}
	return env, nil
}
