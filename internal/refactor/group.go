// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package refactor

import (
	"context"
	"fmt"
	"slices"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"golang.org/x/sync/errgroup"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// EnvGroup is the local stacks of one environment and the deployed stacks they are compared with: upstream's StackGroup.
type EnvGroup struct {
	// Env is the resolved environment.
	Env cloudassembly.Environment

	Local, Deployed []*Stack
}

// deployedStatuses are the statuses of the deployed stacks detection compares, as upstream lists them.
var deployedStatuses = []types.StackStatus{
	types.StackStatusCreateComplete,
	types.StackStatusUpdateComplete,
	types.StackStatusUpdateRollbackComplete,
	types.StackStatusImportComplete,
	types.StackStatusRollbackComplete,
}

// templateReads is how many deployed templates are read at once, as upstream reads them.
const templateReads = 20

// Group groups the local stacks by the environment each resolves to, in the order the environments first appear, and reads each environment's deployed stacks that have a local stack's name, or one of additional: upstream's groupStacks.
//
// The deployed stacks are those ListStacks gives in CREATE_COMPLETE, UPDATE_COMPLETE, UPDATE_ROLLBACK_COMPLETE, IMPORT_COMPLETE or ROLLBACK_COMPLETE, in its order, with their original templates, read 20 at a time.
// They are read with the environment's base credentials, through p.ForEnvironment with no role (J.8-D5), so Group fails with ForEnvironment's error, such as IncorrectDefaultCredentials, for an environment the base credentials aren't for.
func Group(ctx context.Context, p *awsauth.Provider, local []*Stack, additional []string) ([]EnvGroup, error) {
	var groups []EnvGroup
	for _, s := range local {
		env, err := p.ResolveEnvironment(ctx, s.Env)
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(groups, func(g EnvGroup) bool { return g.Env == env })
		if i < 0 {
			groups = append(groups, EnvGroup{Env: env})
			i = len(groups) - 1
		}
		groups[i].Local = append(groups[i].Local, s)
	}
	for i, g := range groups {
		deployed, err := readDeployed(ctx, p, g.Env, func(name string) bool {
			return slices.Contains(additional, name) || slices.ContainsFunc(g.Local, func(s *Stack) bool { return s.Name == name })
		})
		if err != nil {
			return nil, err
		}
		groups[i].Deployed = deployed
	}
	return groups, nil
}

// readDeployed reads the deployed stacks in env whose names are wanted: upstream's listStacks and getDeployedStacks.
func readDeployed(ctx context.Context, p *awsauth.Provider, env cloudassembly.Environment, wanted func(name string) bool) ([]*Stack, error) {
	cfg, _, err := p.ForEnvironment(ctx, env, awsauth.ForReading, nil)
	if err != nil {
		return nil, err
	}
	cfn := cloudformation.NewFromConfig(cfg, awsauth.CloudFormationOptions)
	var stacks []*Stack
	pages := cloudformation.NewListStacksPaginator(cfn, &cloudformation.ListStacksInput{StackStatusFilter: deployedStatuses})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, s := range page.StackSummaries {
			if name := aws.ToString(s.StackName); wanted(name) {
				stacks = append(stacks, &Stack{Env: env, Name: name, ID: aws.ToString(s.StackId)})
			}
		}
	}
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(templateReads)
	for _, s := range stacks {
		g.Go(func() error {
			out, err := cfn.GetTemplate(ctx, &cloudformation.GetTemplateInput{StackName: aws.String(s.Name)})
			if err != nil {
				return err
			}
			s.Template, err = parseTemplate(aws.ToString(out.TemplateBody))
			if err != nil {
				return fmt.Errorf("reading the deployed template of stack %s: %w", s.Name, err)
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return stacks, nil
}

// parseTemplate reads a deployed template body as YAML or JSON, as upstream's deserializeStructure does; a missing body is an empty template, as is one that isn't an object, which upstream reads as having no sections.
func parseTemplate(body string) (*cfntemplate.Object, error) {
	if body == "" {
		return &cfntemplate.Object{}, nil
	}
	v, err := cfntemplate.ParseYAML([]byte(body))
	if err != nil {
		return nil, err
	}
	if o, ok := v.(*cfntemplate.Object); ok {
		return o, nil
	}
	return &cfntemplate.Object{}, nil
}

// EnvMappings is the moves detected in one environment, by location: upstream's EnvironmentSpecificMappings.
type EnvMappings struct {
	// Env is the resolved environment.
	Env cloudassembly.Environment

	// Mappings maps each moved resource's deployed location to its local one, both as "<stack name>.<logical ID>".
	Mappings map[string]string
}

// MappingsByEnvironment detects the moves of the local stacks, by the environment they resolve to: upstream's mappingsByEnvironment, which diff calls with ignoreModifications set.
// It fails as [Group] and [NewContext] do.
func MappingsByEnvironment(ctx context.Context, p *awsauth.Provider, local []*Stack, ignoreModifications bool) ([]EnvMappings, error) {
	groups, err := Group(ctx, p, local, nil)
	if err != nil {
		return nil, err
	}
	var out []EnvMappings
	for _, g := range groups {
		c, err := NewContext(g.Env, g.Deployed, g.Local, nil, ignoreModifications)
		if err != nil {
			return nil, err
		}
		m := map[string]string{}
		for _, mapping := range c.Mappings() {
			m[mapping.Source.String()] = mapping.Destination.String()
		}
		out = append(out, EnvMappings{Env: c.Env(), Mappings: m})
	}
	return out, nil
}
