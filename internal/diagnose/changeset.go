// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package diagnose

import (
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
)

// ChangeSet is what the diagnoser reads of a change set: upstream's ChangeSetSummary, which DescribeChangeSet's output and ListChangeSets' summaries both give.
type ChangeSet struct {
	ID           string
	Name         string
	StackID      string
	StackName    string
	Status       types.ChangeSetStatus
	StatusReason string
}

// ChangeSetFromDescription returns what the diagnoser reads of a change set's description.
func ChangeSetFromDescription(d *cloudformation.DescribeChangeSetOutput) ChangeSet {
	return ChangeSet{
		ID:           aws.ToString(d.ChangeSetId),
		Name:         aws.ToString(d.ChangeSetName),
		StackID:      aws.ToString(d.StackId),
		StackName:    aws.ToString(d.StackName),
		Status:       d.Status,
		StatusReason: aws.ToString(d.StatusReason),
	}
}

// ChangeSetFromSummary returns what the diagnoser reads of a change set's summary.
func ChangeSetFromSummary(s types.ChangeSetSummary) ChangeSet {
	return ChangeSet{
		ID:           aws.ToString(s.ChangeSetId),
		Name:         aws.ToString(s.ChangeSetName),
		StackID:      aws.ToString(s.StackId),
		StackName:    aws.ToString(s.StackName),
		Status:       s.Status,
		StatusReason: aws.ToString(s.StatusReason),
	}
}

// HasNoChanges reports whether a change set failed for having no changes: upstream's changeSetHasNoChanges.
// It goes by the status and its reason, not the changes, because a change set whose resources are unchanged can still change outputs and be executed.
func HasNoChanges(cs ChangeSet) bool {
	return cs.Status == types.ChangeSetStatusFailed &&
		(strings.HasPrefix(cs.StatusReason, "The submitted information didn't contain changes.") ||
			// The reason when a transform is involved.
			strings.HasPrefix(cs.StatusReason, "No updates are to be performed."))
}

// failedAutoImport parses the resources of a failed automatic import out of a change set's reason, or returns false when it isn't one.
// The reason ends "The affected resources are SomeBucketD5B70704 ({BucketName=zomaareenbucket}), OtherID ({Prop=Value})".
func (d *Diagnoser) failedAutoImport(cs ChangeSet) ([]resourceError, bool) {
	msg := cs.StatusReason
	if !strings.Contains(msg, "CloudFormation is attempting to import some resources because they already exist in your account") {
		return nil, false
	}
	const marker = "The affected resources are "
	i := strings.Index(msg, marker)
	if i < 0 {
		return nil, false
	}
	var out []resourceError
	for remaining := msg[i+len(marker):]; remaining != ""; {
		resource := remaining
		if end := strings.Index(remaining, "), "); end >= 0 {
			resource = remaining[:end+1]
		}
		remaining = remaining[min(len(resource)+2, len(remaining)):]

		logicalID := ""
		if open := strings.Index(resource, "("); open >= 0 {
			logicalID = strings.TrimSpace(resource[:open])
		}
		out = append(out, resourceError{
			Message:               "Automatic import of existing resource " + resource + " needs a DeletionPolicy of 'Retain' or 'RetainExceptOnCreate'. Set the removal policy to 'RemovalPolicy.RETAIN' or 'RemovalPolicy.RETAIN_ON_UPDATE_OR_DELETE' (See https://docs.aws.amazon.com/cdk/v2/guide/resources.html#resources-removal)",
			ParentStackLogicalIDs: d.parents,
			StackARN:              cs.StackID,
			ErrorCode:             "AutomaticImportNeedsRetain",
			LogicalID:             logicalID,
		})
	}
	return out, true
}
