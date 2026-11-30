// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package bootstrap is the toolkit's side of the bootstrap contract it shares with the CDK CLI: reading an environment's toolkit stack and bootstrap version, as upstream's api/environment and toolkit-info.ts do (Epic E's EE-2).
//
// A [Registry] lives for one action, as upstream's EnvironmentResourcesRegistry does, and caches each environment's toolkit stack and the SSM version parameters read in it, by account and region, so that deploying many stacks reads them once.
// Its [Environment] values check a stack's required bootstrap version, give the toolkit stack's outputs, and decide whether assets may be published across accounts.
//
// The contract's names must match the CLI's exactly: the toolkit stack (CDKToolkit by default), its outputs BucketName, BucketDomainName, ImageRepositoryName and BootstrapVersion, its BootstrapVariant parameter, and the version gates.
// Upstream's behaviour is mirrored, including where it is lenient:
//
//   - a toolkit stack that can't be looked up, for any reason but a cancelled context, is "not found", and the lookup's error is reported only when something needs the stack (E.1-D3);
//   - when reading the SSM version parameter is denied, the toolkit stack's BootstrapVersion output is used instead, but only below version 5, the version that granted ssm:GetParameter (E.1-D1);
//   - version numbers are read as JavaScript's parseInt reads them, so " 21" and "21abc" are 21 (E.1-D2);
//   - the cross-account check fails open (E.1-D4).
//
// [Deploy] deploys the bootstrap stack, as upstream's Bootstrapper and BootstrapStack do (Epic E's E.2).
// The template is upstream's, copied at the pinned commit by `./walle upstream bootstrap` and embedded (E.2-D1).
// The parameters are merged with the deployed stack's, validated and refused as upstream does, with its messages, so that a stack bootstrapped by either the toolkit or the CDK CLI bootstraps again with the other without losing trust, policies, the KMS key or the boundary (E.2-D2); a refusal is a warning and a no-op, not an error.
// The stack is deployed through a change set, from an assembly of the template written to a temporary directory, as upstream's is; an unchanged stack is skipped unless forced, by G.6's check, with no change set.
// The example permissions boundary is created as upstream creates it, denying the creation of roles and users without it, as the bootstrap template's copy does; upstream's policy denied nothing until aws-cdk-cli#2126 (E.2-D3).
// It departs from upstream in four places:
//
//   - when no boundary is given, a deployed boundary is warned of as removed only when it is, with the other parameters taking the template's defaults; upstream warns of it whenever no boundary is given, though the parameter otherwise keeps its previous value (E.2-D2, as amended);
//   - in the same way, ApplyPermissionsBoundaryToAllRoles turned on is warned of as having no effect only when no boundary is in effect, neither given nor deployed; upstream warns whenever no boundary is given (#39);
//   - a template that doesn't declare ApplyPermissionsBoundaryToAllRoles, when the option is set, is refused before any IAM call, and so before the boundary's name is validated or its change warned of; upstream's does all three first, creating the example boundary (#39);
//   - a deployment that ends paused, needing a rollback, is an error with Code "UnexpectedDeployResult", as upstream's is, but its change set is deleted first.
//
// Upstream's leniency is kept in naming the example boundary with the qualifier given, or the default one, not the deployed stack's.
package bootstrap

import (
	"context"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/ssm"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
)

// DefaultToolkitStackName is the toolkit stack's name when none is given.
const DefaultToolkitStackName = "CDKToolkit"

// The names in the bootstrap template that the toolkit reads.
const (
	outputBucketName       = "BucketName"
	outputBucketDomainName = "BucketDomainName"
	outputRepositoryName   = "ImageRepositoryName"
	outputVersion          = "BootstrapVersion"
	parameterVariant       = "BootstrapVariant"

	// DefaultVariant is the bootstrap variant of a toolkit stack that doesn't say.
	DefaultVariant = "AWS CDK: Default Resources"
)

// SSM is the part of the SSM API the package uses.
type SSM interface {
	GetParameter(ctx context.Context, in *ssm.GetParameterInput, opts ...func(*ssm.Options)) (*ssm.GetParameterOutput, error)
}

// Registry caches what the toolkit reads about each environment's bootstrapping, for one action: upstream's EnvironmentResourcesRegistry.
// It is safe for concurrent use.
type Registry struct {
	stackName string
	io        *iohelper.Helper

	record func(env cloudassembly.Environment, version int, ok bool)

	mu    sync.Mutex
	cache map[string]*environmentCache
}

// environmentCache is what a Registry keeps for one environment.
type environmentCache struct {
	toolkitMu sync.Mutex
	toolkit   *ToolkitInfo

	ssmMu sync.Mutex
	ssm   map[string]int
}

// RegistryOption is an option of [NewRegistry].
type RegistryOption func(*Registry)

// WithVersionRecorder makes the registry call record with each bootstrap version that its environments' version checks read, and whether it is a number, before the check can fail: upstream's validateVersion adds each version it reads to the notices, if there are any.
// The environment is the one the check read; record may be called from several goroutines at once.
func WithVersionRecorder(record func(env cloudassembly.Environment, version int, ok bool)) RegistryOption {
	return func(r *Registry) { r.record = record }
}

// NewRegistry returns a registry for environments whose toolkit stack is named toolkitStackName, or [DefaultToolkitStackName] when it is empty.
func NewRegistry(toolkitStackName string, io *iohelper.Helper, opts ...RegistryOption) *Registry {
	if toolkitStackName == "" {
		toolkitStackName = DefaultToolkitStackName
	}
	r := &Registry{stackName: toolkitStackName, io: io, cache: map[string]*environmentCache{}}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// For returns env, a resolved environment, read with cfg's credentials.
func (r *Registry) For(env cloudassembly.Environment, cfg aws.Config) *Environment {
	return r.environment(env, cloudformation.NewFromConfig(cfg, awsauth.CloudFormationOptions), ssm.NewFromConfig(cfg))
}

func (r *Registry) environment(env cloudassembly.Environment, cfn cfnstack.CloudFormation, ssm SSM) *Environment {
	key := env.Account + ":" + env.Region
	r.mu.Lock()
	c, ok := r.cache[key]
	if !ok {
		c = &environmentCache{ssm: map[string]int{}}
		r.cache[key] = c
	}
	r.mu.Unlock()
	return &Environment{env: env, stackName: r.stackName, io: r.io, cfn: cfn, ssm: ssm, cache: c, record: r.record}
}

// VersionFromSSMParameter reads the bootstrap version in the named SSM parameter of t's environment, with t's credentials, as [awsauth.Access.ForLookup] needs it.
func (r *Registry) VersionFromSSMParameter(ctx context.Context, t awsauth.Target, parameter string) (int, error) {
	return r.For(t.Environment, t.Config).VersionFromSSMParameter(ctx, parameter)
}

// Environment is an environment's bootstrapping, read with one set of credentials and cached in its [Registry]: upstream's EnvironmentResources.
type Environment struct {
	env       cloudassembly.Environment
	stackName string
	io        *iohelper.Helper
	cfn       cfnstack.CloudFormation
	ssm       SSM
	cache     *environmentCache
	record    func(env cloudassembly.Environment, version int, ok bool)
}
