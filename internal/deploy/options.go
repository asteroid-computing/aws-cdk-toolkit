// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package deploy

import (
	"fmt"
	"maps"
	"regexp"
	"slices"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// Capabilities returns the capabilities every deployment acknowledges, as upstream's and the CDK CLI's do: CAPABILITY_IAM, CAPABILITY_NAMED_IAM and CAPABILITY_AUTO_EXPAND.
func Capabilities() []types.Capability {
	return []types.Capability{types.CapabilityCapabilityIam, types.CapabilityCapabilityNamedIam, types.CapabilityCapabilityAutoExpand}
}

// StackTags returns the tags to deploy a stack with: tags when there are any, else the stack's own, sorted by key, as upstream's tagsForStack gives them in its manifest's order.
// The result is never nil, so that CloudFormation is sent an empty list, which removes the stack's tags, as the CDK CLI sends.
func StackTags(tags []types.Tag, stackTags map[string]string) []types.Tag {
	if len(tags) > 0 {
		return tags
	}
	out := []types.Tag{}
	for _, k := range slices.Sorted(maps.Keys(stackTags)) {
		out = append(out, types.Tag{Key: aws.String(k), Value: aws.String(stackTags[k])})
	}
	return out
}

// NotificationARNs returns the SNS topics to notify of a stack's events, or nil to leave the stack's topics as they are: upstream's three states (G.5-D4).
//
// The toolkit manages the stack's topics when manage is set, when arns has a topic, or when the stack's assembly lists its own, even as an empty list; it then sets them to arns followed by the stack's, an empty, non-nil list removing every topic.
// Otherwise they are left to whoever manages them.
//
// It fails with a [cdkerr.Error] of Code "InvalidSnsTopicArn" when a topic's ARN isn't an SNS topic's.
func NotificationARNs(arns []string, manage bool, stackARNs []string) ([]string, error) {
	if !manage && len(arns) == 0 && stackARNs == nil {
		return nil, nil
	}
	out := append(append([]string{}, arns...), stackARNs...)
	for _, arn := range out {
		if !ValidateSNSTopicARN(arn) {
			return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "InvalidSnsTopicArn", Msg: fmt.Sprintf("Notification arn %s is not a valid arn for an SNS topic", arn)}
		}
	}
	return out, nil
}

var snsTopicARN = regexp.MustCompile(`(?i)^arn:aws[a-z-]*:sns:[a-z0-9-]+:[0-9]+:[a-z0-9_-]+$`)

// ValidateSNSTopicARN reports whether arn is an SNS topic's: upstream's validateSnsTopicArn, but in any partition, such as aws-cn or aws-us-gov, where upstream accepts only aws (G.5-D6).
// FIFO topics, whose names end in ".fifo", are rejected, as upstream rejects them.
func ValidateSNSTopicARN(arn string) bool {
	return snsTopicARN.MatchString(arn)
}

// TerminationProtectionChanged reports whether a stack's termination protection must be updated to want, given its deployed setting, which is off when unknown.
func TerminationProtectionChanged(deployed *bool, want bool) bool {
	return aws.ToBool(deployed) != want
}
