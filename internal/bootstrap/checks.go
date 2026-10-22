// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package bootstrap

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
)

// crossAccountSafeVersion is the bootstrap version that stops publishing assets across accounts at the IAM level (aws/aws-cdk#30823).
const crossAccountSafeVersion = 21

// AllowCrossAccountAssetPublishing reports whether assets may be published to this environment with credentials from another account: upstream's determineAllowCrossAccountAssetPublishing.
//
// It reads the toolkit stack with DescribeStacks, because a deploy role can't list a stack's resources.
// Publishing is allowed when the BucketName output doesn't look like a bucket name, which means the bucket was left out on purpose, as a customised template may leave it empty, or put '-' or '***' there; or when the bootstrap version is at least 21, which prevents it at the IAM level.
// It is also allowed when the check fails, such as when the stack can't be read, with debug messages saying so, because many organisations create bootstrap resources their own way (E.1-D4).
func (e *Environment) AllowCrossAccountAssetPublishing(ctx context.Context) (bool, error) {
	staging, version, problem := e.toolkitStackInfo(ctx)
	if problem != "" {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if err := e.io.Debugf(ctx, "Error determining cross account asset publishing: Error retrieving toolkit stack info: %s", problem); err != nil {
			return false, err
		}
		return true, e.io.Debugf(ctx, "Defaulting to allowing cross account asset publishing")
	}
	return !staging || version >= crossAccountSafeVersion, nil
}

// toolkitStackInfo returns whether the toolkit stack has a staging bucket, and its bootstrap version, or what stopped it finding out: upstream's getBootstrapStackInfo.
func (e *Environment) toolkitStackInfo(ctx context.Context) (staging bool, version int, problem string) {
	out, err := e.cfn.DescribeStacks(ctx, &cloudformation.DescribeStacksInput{StackName: aws.String(e.stackName)})
	if err != nil {
		return false, 0, errorString(err)
	}
	if len(out.Stacks) == 0 {
		return false, 0, fmt.Sprintf("Toolkit stack %s not found", e.stackName)
	}
	var versionOutput, bucket string
	for _, o := range out.Stacks[0].Outputs {
		switch aws.ToString(o.OutputKey) {
		case outputVersion:
			versionOutput = aws.ToString(o.OutputValue)
		case outputBucketName:
			bucket = aws.ToString(o.OutputValue)
		}
	}
	if versionOutput == "" {
		return false, 0, fmt.Sprintf("Unable to find BootstrapVersion output in the toolkit stack %s", e.stackName)
	}
	v, ok := parseInt(versionOutput)
	if !ok {
		return false, 0, fmt.Sprintf("Invalid BootstrapVersion value: %s", versionOutput)
	}
	// A bucket name begins and ends with a lower-case letter or a digit.
	staging = bucket != "" && isLowerAlnum(bucket[0]) && isLowerAlnum(bucket[len(bucket)-1])
	return staging, v, ""
}

func isLowerAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
}
