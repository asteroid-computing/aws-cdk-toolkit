// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package cfnstack is the toolkit's view of stacks deployed in CloudFormation, as upstream's api/cloudformation is: a deployed stack and its template, outputs and parameters, and the deployed templates of its nested stacks.
//
// Deploy, diff, drift, destroy and rollback all look stacks up through it, which is why it isn't part of a deploy package.
// It reads templates with internal/cfntemplate, so a deployed template, YAML or JSON, has the values upstream's parser gives.
//
// [Stabilize], [WaitForDeploy] and [WaitForDelete] wait for an operation on a stack to finish, as upstream's stabilizeStack and its callers do.
// Upstream waits as long as CloudFormation takes; here the caller's context bounds the wait, and a cancelled wait's error wraps the context's, not [cdkerr.KindAborted], which means a declined confirmation (G.3-D1).
//
// [BodyParameter] decides how a deployment passes a stack's template to CloudFormation, as upstream's makeBodyParameter does: by URL when the assembly published it, inline as YAML when it is small enough, and otherwise uploaded to the bootstrap bucket through the deployment's asset manifest.
// The bootstrap stack and the asset manifest come in through small interfaces, which deploy provides (F.3-D3).
// [ResourceIdentifierSummaries] reads the import identifiers of a template body's resource types, for orphaning's import mapping and G.13's import (M.5-D8).
//
// The CloudFormation client is an interface of the few operations used, which *cloudformation.Client satisfies, so tests run real SDK clients against internal/awsfake.
package cfnstack

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// CloudFormation is the part of the CloudFormation API the package uses.
type CloudFormation interface {
	DescribeStacks(ctx context.Context, in *cloudformation.DescribeStacksInput, opts ...func(*cloudformation.Options)) (*cloudformation.DescribeStacksOutput, error)
	GetTemplate(ctx context.Context, in *cloudformation.GetTemplateInput, opts ...func(*cloudformation.Options)) (*cloudformation.GetTemplateOutput, error)
	cloudformation.ListStackResourcesAPIClient
}

// Stack is a stack as CloudFormation describes it, or one that doesn't exist: upstream's CloudFormationStack.
// It reads its template once, when first asked for it.
type Stack struct {
	cfn       CloudFormation
	name      string
	stack     *types.Stack // nil when the stack doesn't exist
	processed bool
	template  *cfntemplate.Object
}

// Lookup describes the named stack.
// A stack that doesn't exist isn't an error: the result's Exists is false.
// When processed is set, Template returns the template after CloudFormation has processed its transforms, rather than the original.
func Lookup(ctx context.Context, cfn CloudFormation, name string, processed bool) (*Stack, error) {
	out, err := cfn.DescribeStacks(ctx, &cloudformation.DescribeStacksInput{StackName: aws.String(name)})
	if err != nil {
		if e, ok := errors.AsType[smithy.APIError](err); ok && e.ErrorCode() == "ValidationError" && e.ErrorMessage() == "Stack with id "+name+" does not exist" {
			return &Stack{cfn: cfn, name: name}, nil
		}
		return nil, err
	}
	s := &Stack{cfn: cfn, name: name, processed: processed}
	if len(out.Stacks) > 0 {
		s.stack = &out.Stacks[0]
	}
	return s, nil
}

// DoesNotExist returns the named stack as one that doesn't exist, without asking CloudFormation, as after it was deleted: upstream's CloudFormationStack.doesNotExist.
func DoesNotExist(cfn CloudFormation, name string) *Stack {
	return &Stack{cfn: cfn, name: name}
}

// Name returns the name the stack was looked up by.
func (s *Stack) Name() string {
	return s.name
}

// Exists reports whether the stack exists.
func (s *Stack) Exists() bool {
	return s.stack != nil
}

// Template returns the stack's deployed template, or an empty one when the stack doesn't exist, has no template, or is REVIEW_IN_PROGRESS: a shell a change set created, which has never been deployed.
// It calls GetTemplate the first time, except for a stack that doesn't exist or is REVIEW_IN_PROGRESS, and returns the same template after that.
// Upstream calls GetTemplate on a REVIEW_IN_PROGRESS stack too, though its own comment says such a stack has no template.
func (s *Stack) Template(ctx context.Context) (*cfntemplate.Object, error) {
	if !s.Exists() || s.Status().IsReviewInProgress() {
		return &cfntemplate.Object{}, nil
	}
	if s.template != nil {
		return s.template, nil
	}
	stage := types.TemplateStageOriginal
	if s.processed {
		stage = types.TemplateStageProcessed
	}
	out, err := s.cfn.GetTemplate(ctx, &cloudformation.GetTemplateInput{StackName: aws.String(s.name), TemplateStage: stage})
	if err != nil {
		return nil, err
	}
	s.template = &cfntemplate.Object{}
	if body := aws.ToString(out.TemplateBody); body != "" {
		v, err := cfntemplate.ParseYAML([]byte(body))
		if err != nil {
			return nil, fmt.Errorf("reading the deployed template of stack %s: %w", s.name, err)
		}
		switch v := v.(type) {
		case *cfntemplate.Object:
			s.template = v
		case nil:
		default:
			return nil, fmt.Errorf("reading the deployed template of stack %s: not a mapping", s.name)
		}
	}
	return s.template, nil
}

// StackID returns the stack's ID, which is its ARN.
// It fails with a [cdkerr.Error] of Code "StackNotFound" when the stack doesn't exist.
func (s *Stack) StackID() (string, error) {
	if !s.Exists() {
		return "", &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "StackNotFound", Msg: fmt.Sprintf("No stack named '%s'", s.name)}
	}
	return aws.ToString(s.stack.StackId), nil
}

// Outputs returns the stack's outputs by key, or none when the stack doesn't exist.
func (s *Stack) Outputs() map[string]string {
	out := map[string]string{}
	if s.Exists() {
		for _, o := range s.stack.Outputs {
			out[aws.ToString(o.OutputKey)] = aws.ToString(o.OutputValue)
		}
	}
	return out
}

// Parameters returns the stack's parameter values by name, taking a parameter's resolved value when it has one, as for an SSM parameter; or none when the stack doesn't exist.
func (s *Stack) Parameters() map[string]string {
	out := map[string]string{}
	if s.Exists() {
		for _, p := range s.stack.Parameters {
			v := p.ParameterValue
			if p.ResolvedValue != nil {
				v = p.ResolvedValue
			}
			out[aws.ToString(p.ParameterKey)] = aws.ToString(v)
		}
	}
	return out
}

// ParameterNames returns the names of the stack's parameters, in the order CloudFormation lists them, or none when the stack doesn't exist.
func (s *Stack) ParameterNames() []string {
	var names []string
	if s.Exists() {
		for _, p := range s.stack.Parameters {
			names = append(names, aws.ToString(p.ParameterKey))
		}
	}
	return names
}

// Tags returns the stack's tags, or none when the stack doesn't exist.
func (s *Stack) Tags() []types.Tag {
	if !s.Exists() {
		return nil
	}
	return s.stack.Tags
}

// NotificationARNs returns the ARNs of the SNS topics that receive the stack's events, or none when the stack doesn't exist.
func (s *Stack) NotificationARNs() []string {
	if !s.Exists() {
		return nil
	}
	return s.stack.NotificationARNs
}

// RollbackConfiguration returns the stack's rollback triggers and monitoring time, or nil when the stack doesn't exist or CloudFormation doesn't say.
func (s *Stack) RollbackConfiguration() *types.RollbackConfiguration {
	if !s.Exists() {
		return nil
	}
	return s.stack.RollbackConfiguration
}

// DeploymentMode returns how CloudFormation ran the stack's most recent operation, EXPRESS or STANDARD, or "" when the stack doesn't exist or CloudFormation doesn't say: upstream's deploymentMode.
// It doesn't say whether a restriction from that operation is still in force.
func (s *Stack) DeploymentMode() types.DeploymentConfigMode {
	if !s.Exists() || s.stack.DeploymentConfig == nil {
		return ""
	}
	return s.stack.DeploymentConfig.Mode
}

// TerminationProtection returns whether the stack has termination protection, or nil when the stack doesn't exist or CloudFormation doesn't say.
func (s *Stack) TerminationProtection() *bool {
	if !s.Exists() {
		return nil
	}
	return s.stack.EnableTerminationProtection
}
