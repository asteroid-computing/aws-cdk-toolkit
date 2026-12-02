// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package hotswap

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/lambda"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// bucketDeployment is the type of the custom resource of aws-cdk-lib's BucketDeployment.
const bucketDeployment = "Custom::CDKBucketDeployment"

// requiredByCFN is the value of the custom resource event's members that CloudFormation's custom resource API, and the BucketDeployment handler, require to be present but don't read.
const requiredByCFN = "required-to-be-present-by-cfn"

// bucketDeploymentDetector hotswaps a change to a BucketDeployment by invoking its handler, the function its ServiceToken names, with the Update event CloudFormation would send: upstream's isHotswappableS3BucketDeploymentChange.
// Every property of the custom resource is hotswappable; one whose service token evaluates to nothing isn't hotswapped, and nor is its change rejected.
// The handler's own error, which Lambda reports in the response's FunctionError, isn't read, as upstream doesn't read it.
func bucketDeploymentDetector(ctx context.Context, logicalID string, c *resourceChange, ev *evaluator) ([]operation, []rejection, error) {
	if c.resourceType() != bucketDeployment {
		return nil, nil, nil
	}
	props := &cfntemplate.Object{}
	if p, ok := member(c.diff.New, "Properties").(*cfntemplate.Object); ok {
		for _, k := range p.Keys() {
			if k != "ServiceToken" {
				v, _ := p.Get(k)
				props.Set(k, v)
			}
		}
	}
	evaluated, err := ev.evaluate(ctx, props)
	if err != nil {
		return nil, nil, err
	}
	// The handler's ARN, which Invoke takes as well as its name.
	token, err := ev.evaluate(ctx, member(c.diff.New, "Properties", "ServiceToken"))
	if err != nil {
		return nil, nil, err
	}
	if !truthy(token) {
		return nil, nil, nil
	}
	functionName := cfntemplate.ToString(token)
	bucket := textOf(member(evaluated, "DestinationBucketName"))

	op := operation{
		service: "custom-s3-deployment",
		change: iohost.HotswappableChange{
			Cause:     c.payload(),
			Resources: []iohost.AffectedResource{{LogicalID: logicalID, PhysicalName: bucket, ResourceType: bucketDeployment, Description: fmt.Sprintf("Contents of AWS::S3::Bucket '%s'", bucket), Metadata: ev.metadataFor(logicalID)}},
		},
		apply: func(ctx context.Context, cfg aws.Config) error {
			event := &cfntemplate.Object{}
			event.Set("RequestType", "Update")
			for _, k := range []string{"ResponseURL", "PhysicalResourceId", "StackId", "RequestId", "LogicalResourceId"} {
				event.Set(k, requiredByCFN)
			}
			// The handler expects every property as text, as CloudFormation sends them.
			event.Set("ResourceProperties", stringifyValues(evaluated))
			payload, err := cfntemplate.FormatJSON(event, "")
			if err != nil {
				return err
			}
			_, err = lambda.NewFromConfig(cfg).Invoke(ctx, &lambda.InvokeInput{FunctionName: aws.String(functionName), Payload: payload})
			return err
		},
	}
	return []operation{op}, nil, nil
}

// stringifyValues returns v with every value in it that isn't an object, a list or null written as text, as JavaScript's toString writes it: upstream's stringifyObject.
func stringifyValues(v any) any {
	switch v := v.(type) {
	case nil:
		return nil
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = stringifyValues(x)
		}
		return out
	case *cfntemplate.Object:
		out := &cfntemplate.Object{}
		for _, k := range v.Keys() {
			x, _ := v.Get(k)
			out.Set(k, stringifyValues(x))
		}
		return out
	}
	return cfntemplate.ToString(v)
}

// iamPolicyDetector ignores a change to an IAM policy whose roles are used only by BucketDeployments' handlers, whose policies change with the assets they copy in the old style of synthesis, and rejects any other as a type that can't be hotswapped: upstream's detector of AWS::IAM::Policy.
func iamPolicyDetector(ctx context.Context, logicalID string, c *resourceChange, ev *evaluator) ([]operation, []rejection, error) {
	skip, err := onlyForBucketDeployments(ctx, logicalID, c, ev)
	if err != nil || skip {
		return nil, nil, err
	}
	return nil, []rejection{nonHotswappableResource(c)}, nil
}

// onlyForBucketDeployments reports whether the change is to an IAM policy that names roles, each of which is a deployed resource referred to, besides by the policy, only by Lambda functions, each referred to only by BucketDeployments: upstream's skipChangeForS3DeployCustomResourcePolicy.
func onlyForBucketDeployments(ctx context.Context, policyLogicalID string, c *resourceChange, ev *evaluator) (bool, error) {
	if c.resourceType() != "AWS::IAM::Policy" {
		return false, nil
	}
	roles, _ := member(c.diff.New, "Properties", "Roles").([]any)
	if len(roles) == 0 {
		return false, nil
	}
	for _, role := range roles {
		arn, err := ev.evaluate(ctx, role)
		if err != nil {
			return false, err
		}
		roleLogicalID, err := ev.findLogicalIDForPhysicalName(ctx, arn)
		if err != nil {
			return false, err
		}
		// A role that isn't deployed can't be checked, so it is taken to be used for something else.
		if roleLogicalID == "" {
			return false, nil
		}
		var users []reference
		for _, r := range ev.findReferencesTo(roleLogicalID) {
			if r.resourceType() != "AWS::IAM::Policy" || r.logicalID != policyLogicalID {
				users = append(users, r)
			}
		}
		if len(users) == 0 {
			return false, nil
		}
		for _, u := range users {
			if u.resourceType() != lambdaFunction {
				return false, nil
			}
			callers := ev.findReferencesTo(u.logicalID)
			if len(callers) == 0 {
				return false, nil
			}
			for _, caller := range callers {
				if caller.resourceType() != bucketDeployment {
					return false, nil
				}
			}
		}
	}
	return true, nil
}
