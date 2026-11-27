// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package diagnose

import (
	"context"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/lambda"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
)

// explorer makes the investigations' clients from [Options.Exploration], once, when they are first needed: upstream's additionalExplorationSdk.
// A diagnoser and the diagnosers of its nested change sets share one.
type explorer struct {
	exploration func(context.Context) (aws.Config, error)
	io          *iohelper.Helper

	mu      sync.Mutex
	done    bool
	clients *clients // nil when there is no exploration access
}

// clients are the investigations' clients, made from the exploration configuration.
type clients struct {
	region     string
	cfn        *cloudformation.Client
	ecs        *ecs.Client
	logs       *cloudwatchlogs.Client
	lambda     *lambda.Client
	cloudtrail *cloudtrail.Client
}

// get returns the investigations' clients, or nil when there is no exploration access.
// A failure of the exploration function is a debug message, and gives nil from then on; get returns an error only when ctx is done or the host fails.
func (x *explorer) get(ctx context.Context) (*clients, error) {
	if x == nil || x.exploration == nil {
		return nil, nil
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.done {
		return x.clients, nil
	}
	cfg, err := x.exploration(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		x.done = true
		return nil, x.io.Debugf(ctx, "Additional exploration SDK provider failed: %s", errorMessage(err))
	}
	x.done = true
	x.clients = &clients{
		region:     cfg.Region,
		cfn:        cloudformation.NewFromConfig(cfg, awsauth.CloudFormationOptions),
		ecs:        ecs.NewFromConfig(cfg),
		logs:       cloudwatchlogs.NewFromConfig(cfg),
		lambda:     lambda.NewFromConfig(cfg),
		cloudtrail: cloudtrail.NewFromConfig(cfg),
	}
	return x.clients, nil
}

// investigator runs the investigations of failed resources: upstream's investigateResource and the investigations it dispatches to.
type investigator struct {
	c  *clients
	io *iohelper.Helper
}

// investigateAll investigates errs at once, and returns each one's contexts at its index.
// It returns an error only when ctx is done or the host fails.
func (d *Diagnoser) investigateAll(ctx context.Context, errs []resourceError, rollbackEnabled bool) ([][]cdkerr.DiagnosticContext, error) {
	out := make([][]cdkerr.DiagnosticContext, len(errs))
	if len(errs) == 0 {
		return out, nil
	}
	c, err := d.explorer.get(ctx)
	if err != nil || c == nil {
		return out, err
	}
	x := investigator{c: c, io: d.opts.IO}
	failures := make([]error, len(errs))
	var wg sync.WaitGroup
	for i, e := range errs {
		wg.Go(func() { out[i], failures[i] = x.resource(ctx, e, rollbackEnabled) })
	}
	wg.Wait()
	for _, err := range failures {
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// resource investigates a failed resource by its type: an ECS service, or a custom resource; other types have nothing to investigate.
func (x investigator) resource(ctx context.Context, e resourceError, rollbackEnabled bool) ([]cdkerr.DiagnosticContext, error) {
	switch t := e.ResourceType; {
	case t == "AWS::ECS::Service":
		return x.ecsService(ctx, e, rollbackEnabled)
	case t == "AWS::CloudFormation::CustomResource" || strings.HasPrefix(t, "Custom::"):
		return x.customResource(ctx, e)
	}
	return nil, nil
}

// debugf sends a debug message about a step of an investigation that found nothing, or failed; it returns ctx's error instead once ctx is done, since a call that failed then says nothing about the resource.
func (x investigator) debugf(ctx context.Context, format string, args ...any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return x.io.Debugf(ctx, format, args...)
}
