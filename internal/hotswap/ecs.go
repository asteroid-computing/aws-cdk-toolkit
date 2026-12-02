// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package hotswap

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"golang.org/x/sync/errgroup"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The resource types of ECS's detector.
const (
	ecsTaskDefinition = "AWS::ECS::TaskDefinition"
	ecsService        = "AWS::ECS::Service"
)

// The waits for a service to become stable: upstream's, every 6 s, for at most the stabilization timeout or 600 s.
const (
	serviceStableDelay   = 6 * time.Second
	serviceStableMaxWait = 600 * time.Second
)

// ecsDetector hotswaps a change to a task definition's ContainerDefinitions: upstream's isHotswappableEcsServiceChange.
//
// A new revision of the task definition is registered, from its deployed properties with the new container definitions, and every ECS service that refers to it, and is deployed, is updated to the revision with a forced new deployment, then waited for until it is stable.
// A task definition no deployed service refers to can't be hotswapped, a change hotswap-only mode doesn't list, since the revision is registered all the same; one that another kind of resource refers to can't be hotswapped either.
// A task definition whose family can't be found, in the template or among the deployed resources, can't be hotswapped, where upstream fails the stack with a TypeError.
func ecsDetector(ctx context.Context, logicalID string, c *resourceChange, ev *evaluator) ([]operation, []rejection, error) {
	if c.resourceType() != ecsTaskDefinition {
		return nil, nil, nil
	}
	// Only the container definitions, which hold the images and the environment, are taken to be safe to change.
	cc := classifyChanges(c, []string{"ContainerDefinitions"})
	rejected := cc.reportUnhotswappable()

	refs := ev.findReferencesTo(logicalID)
	type service struct{ logicalID, arn string }
	var services []service
	for _, r := range refs {
		if r.resourceType() != ecsService {
			continue
		}
		arn, err := ev.findPhysicalNameFor(ctx, r.logicalID)
		if err != nil {
			return nil, nil, err
		}
		if arn != "" {
			services = append(services, service{r.logicalID, arn})
		}
	}
	if len(services) == 0 {
		// Hidden in hotswap-only mode, which registers the revision anyway, so that the change isn't listed as skipped while it is hotswapped.
		r := nonHotswappableChange(c, iohost.ReasonDependencyUnsupported, "No ECS services reference the changed task definition", nil)
		r.visible = false
		rejected = append(rejected, r)
	}
	if len(refs) > len(services) {
		for _, r := range refs {
			if r.resourceType() != ecsService {
				rejected = append(rejected, nonHotswappableChange(c, iohost.ReasonDependencyUnsupported, fmt.Sprintf("A resource '%s' with Type '%s' that is not an ECS Service was found referencing the changed TaskDefinition '%s'", r.logicalID, r.resourceType(), logicalID), nil))
			}
		}
	}
	if len(cc.hotswappable) == 0 {
		return nil, rejected, nil
	}

	taskDefinition, family, err := prepareTaskDefinition(ctx, ev, logicalID, c)
	if err != nil {
		return nil, nil, err
	}
	if taskDefinition == nil {
		return nil, append(rejected, nonHotswappableChange(c, iohost.ReasonDependencyUnsupported, "Could not determine the family of the task definition", nil)), nil
	}

	resources := []iohost.AffectedResource{{LogicalID: logicalID, ResourceType: ecsTaskDefinition, PhysicalName: family, Metadata: ev.metadataFor(logicalID)}}
	for _, s := range services {
		resources = append(resources, iohost.AffectedResource{ResourceType: ecsService, PhysicalName: arnPart(s.arn, "/", 2), LogicalID: s.logicalID, Metadata: ev.metadataFor(s.logicalID)})
	}
	props := ev.ecs
	op := operation{
		service: "ecs-service",
		change:  iohost.HotswappableChange{Cause: c.payload(), Resources: resources},
		apply: func(ctx context.Context, cfg aws.Config) error {
			client := ecs.NewFromConfig(cfg)
			in := &ecs.RegisterTaskDefinitionInput{}
			if err := decodeInput(taskDefinition, in); err != nil {
				return err
			}
			registered, err := client.RegisterTaskDefinition(ctx, in)
			if err != nil {
				return err
			}
			var revision *string
			if registered.TaskDefinition != nil {
				revision = registered.TaskDefinition.TaskDefinitionArn
			}
			// Every task is replaced at once, since a hotswap is for development: a forced new deployment, with a minimum healthy percent of 0 unless overridden.
			config := &ecstypes.DeploymentConfiguration{MinimumHealthyPercent: aws.Int32(int32(props.MinimumHealthyPercent))}
			if props.MaximumHealthyPercent != 0 {
				config.MaximumPercent = aws.Int32(int32(props.MaximumHealthyPercent))
			}
			timeout := props.StabilizationTimeout
			if timeout == 0 {
				timeout = serviceStableMaxWait
			}
			var g errgroup.Group
			for _, s := range services {
				g.Go(func() error {
					updated, err := client.UpdateService(ctx, &ecs.UpdateServiceInput{Service: aws.String(s.arn), TaskDefinition: revision, Cluster: aws.String(arnPart(s.arn, "/", 1)), ForceNewDeployment: true, DeploymentConfiguration: config})
					if err != nil {
						return err
					}
					var cluster *string
					if updated.Service != nil {
						cluster = updated.Service.ClusterArn
					}
					return waitForServiceStable(ctx, client, cluster, s.arn, timeout)
				})
			}
			return g.Wait()
		},
	}
	return []operation{op}, rejected, nil
}

// prepareTaskDefinition returns the task definition to register, evaluated: the deployed properties with the new container definitions, and the family found for it, without its revision; or nil when the family can't be found: upstream's prepareTaskDefinitionChange.
// The family is the template's Family evaluated, or else the deployed task definition's ARN, from which the family is taken.
func prepareTaskDefinition(ctx context.Context, ev *evaluator, logicalID string, c *resourceChange) (*cfntemplate.Object, string, error) {
	td := &cfntemplate.Object{}
	if old, ok := member(c.diff.Old, "Properties").(*cfntemplate.Object); ok {
		for _, k := range old.Keys() {
			v, _ := old.Get(k)
			td.Set(k, v)
		}
	}
	td.Delete("ContainerDefinitions")
	if defs := member(c.diff.New, "Properties", "ContainerDefinitions"); defs != nil {
		td.Set("ContainerDefinitions", defs)
	}
	familyExpr, _ := td.Get("Family")
	name, err := ev.establishResourcePhysicalName(ctx, logicalID, familyExpr)
	if err != nil || !truthy(name) {
		return nil, "", err
	}
	family := cfntemplate.ToString(name)
	// The deployed task definition's physical ID is its ARN, arn:aws:ecs:<region>:<account>:task-definition/<family>:<revision>.
	if parts := strings.Split(family, ":"); len(parts) > 1 {
		family = ""
		if len(parts) > 5 {
			family = arnPart(parts[5], "/", 1)
		}
		if family == "" {
			return nil, "", nil
		}
	}
	td.Delete("Family")
	evaluated, err := ev.evaluate(ctx, td)
	if err != nil {
		return nil, "", err
	}
	out := evaluated.(*cfntemplate.Object)
	out.Set("Family", family)
	// CloudFormation's ProxyConfiguration holds ProxyConfigurationProperties, which the API calls properties.
	if proxy, ok := member(out, "ProxyConfiguration").(*cfntemplate.Object); ok {
		if p, ok := proxy.Get("ProxyConfigurationProperties"); ok {
			proxy.Delete("ProxyConfigurationProperties")
			proxy.Set("Properties", p)
		}
	}
	return out, family, nil
}

// waitForServiceStable waits until the service is stable, as ECS's ServicesStable waiter does: until DescribeServices reports it with one deployment and as many tasks running as desired, every 6 s, for at most timeout.
// A service that is missing, draining or inactive fails the wait.
func waitForServiceStable(ctx context.Context, client *ecs.Client, cluster *string, serviceARN string, timeout time.Duration) error {
	return waitFor(ctx, serviceStableDelay, serviceStableDelay, timeout, func(ctx context.Context) (waiterState, error) {
		out, err := client.DescribeServices(ctx, &ecs.DescribeServicesInput{Cluster: cluster, Services: []string{serviceARN}})
		if err != nil {
			return "", err
		}
		if slices.ContainsFunc(out.Failures, func(f ecstypes.Failure) bool { return aws.ToString(f.Reason) == "MISSING" }) {
			return waiterFailure, nil
		}
		for _, status := range []string{"DRAINING", "INACTIVE"} {
			if slices.ContainsFunc(out.Services, func(s ecstypes.Service) bool { return aws.ToString(s.Status) == status }) {
				return waiterFailure, nil
			}
		}
		// An answer without services isn't stable, as the waiter's all-of match fails on an empty list.
		if len(out.Services) > 0 && !slices.ContainsFunc(out.Services, func(s ecstypes.Service) bool { return len(s.Deployments) != 1 || s.RunningCount != s.DesiredCount }) {
			return waiterSuccess, nil
		}
		return waiterRetry, nil
	})
}

// arnPart returns the part at index i of s split at sep, or "" when there is none.
func arnPart(s, sep string, i int) string {
	parts := strings.Split(s, sep)
	if i < len(parts) {
		return parts[i]
	}
	return ""
}
