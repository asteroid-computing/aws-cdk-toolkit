// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package diagnose

import (
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// explainKnownError returns context for the CloudFormation errors whose message alone doesn't say what to do, and nil for any other: upstream's explainKnownError.
func explainKnownError(message string) []cdkerr.DiagnosticContext {
	if strings.Contains(message, "Limit on the number of resources in a single stack operation exceeded") {
		return []cdkerr.DiagnosticContext{{
			Source: "CloudFormation quota",
			Messages: []string{
				"This deployment creates, updates or deletes more than 2,500 resources, which is the most a single stack operation allows.",
				"The quota counts the root stack and all of its nested stacks together, not only the nested stack named above.",
				"Split the change into several smaller deployments.",
			},
			Link:      "https://docs.aws.amazon.com/AWSCloudFormation/latest/UserGuide/cloudformation-limits.html",
			LinkLabel: "Quotas",
		}}
	}
	return nil
}
