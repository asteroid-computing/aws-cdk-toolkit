// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package hotswap

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/codebuild"
	codebuildtypes "github.com/aws/aws-sdk-go-v2/service/codebuild/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// codeBuildProject is the resource type of CodeBuild's detector.
const codeBuildProject = "AWS::CodeBuild::Project"

// codeBuildDetector hotswaps a change to a CodeBuild project's Source, Environment or SourceVersion with one UpdateProject: upstream's isHotswappableCodeBuildProjectChange.
// The new values are evaluated when the update is applied, so an expression that can't be evaluated fails the operation.
// A project whose name can't be found isn't hotswapped, and nor is its change rejected.
func codeBuildDetector(ctx context.Context, logicalID string, c *resourceChange, ev *evaluator) ([]operation, []rejection, error) {
	if c.resourceType() != codeBuildProject {
		return nil, nil, nil
	}
	cc := classifyChanges(c, []string{"Source", "Environment", "SourceVersion"})
	rejected := cc.reportUnhotswappable()
	if len(cc.hotswappable) == 0 {
		return nil, rejected, nil
	}
	name, err := ev.establishResourcePhysicalName(ctx, logicalID, member(c.diff.New, "Properties", "Name"))
	if err != nil {
		return nil, nil, err
	}
	if !truthy(name) {
		return nil, rejected, nil
	}
	projectName := cfntemplate.ToString(name)
	op := operation{
		service: "codebuild",
		change:  iohost.HotswappableChange{Cause: c.payload(), Resources: []iohost.AffectedResource{{LogicalID: logicalID, ResourceType: codeBuildProject, PhysicalName: projectName, Metadata: ev.metadataFor(logicalID)}}},
		apply: func(ctx context.Context, cfg aws.Config) error {
			in := &codebuild.UpdateProjectInput{Name: aws.String(projectName)}
			for name, d := range c.updates.All() {
				var target any
				switch name {
				case "Source":
					in.Source = &codebuildtypes.ProjectSource{}
					target = in.Source
				case "Environment":
					in.Environment = &codebuildtypes.ProjectEnvironment{}
					target = in.Environment
				case "SourceVersion":
					target = &in.SourceVersion
				default:
					continue
				}
				v, err := ev.evaluate(ctx, d.New)
				if err != nil {
					return err
				}
				// The source's BuildSpec is the API's buildspec, which a match that ignores case finds.
				if err := decodeInput(v, target); err != nil {
					return err
				}
			}
			_, err := codebuild.NewFromConfig(cfg).UpdateProject(ctx, in)
			return err
		},
	}
	return []operation{op}, rejected, nil
}
