// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package stackevents

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
)

// stackEvent is a root event of stack1 in status, nested in parents.
func stackEvent(status string, parents ...string) ResourceEvent {
	return ResourceEvent{
		Event:                 types.StackEvent{LogicalResourceId: aws.String("stack1"), ResourceStatus: types.ResourceStatus(status), ResourceType: aws.String(stackType), StackName: aws.String("stack-name")},
		ParentStackLogicalIDs: parents,
	}
}

func TestProgress(t *testing.T) {
	tests := []struct {
		name      string
		resources int
		events    []ResourceEvent
		want      []string // after each event
	}{
		{name: "in progress", resources: 3, events: []ResourceEvent{stackEvent("CREATE_IN_PROGRESS")}, want: []string{"0/4"}},
		{name: "complete", resources: 3, events: []ResourceEvent{stackEvent("UPDATE_COMPLETE")}, want: []string{"1/4"}},
		{name: "complete in a nested stack", resources: 3, events: []ResourceEvent{stackEvent("UPDATE_COMPLETE", "NestedStackLogicalId")}, want: []string{"0/4"}},
		{name: "rollback complete", resources: 3, events: []ResourceEvent{stackEvent("ROLLBACK_COMPLETE")}, want: []string{"1/4"}},
		{name: "failed", resources: 3, events: []ResourceEvent{stackEvent("UPDATE_FAILED")}, want: []string{"0/4"}},
		{name: "unknown total", events: []ResourceEvent{stackEvent("UPDATE_COMPLETE")}, want: []string{"  1"}},
		{name: "completed, then rolled back", resources: 3, events: []ResourceEvent{stackEvent("UPDATE_COMPLETE"), stackEvent("ROLLBACK_COMPLETE")}, want: []string{"1/4", "0/4"}},
		{name: "cleanup, then complete, counts once", resources: 3, events: []ResourceEvent{stackEvent("UPDATE_COMPLETE_CLEANUP_IN_PROGRESS"), stackEvent("UPDATE_COMPLETE")}, want: []string{"1/4", "1/4"}},
		{name: "padded to ceil(log10(total)), as upstream pads", resources: 99, events: []ResourceEvent{stackEvent("UPDATE_COMPLETE")}, want: []string{" 1/100"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := newProgress(tt.resources)
			for i, e := range tt.events {
				p.process(e)
				if got := p.report().Formatted; got != tt.want[i] {
					t.Errorf("after event %d: progress = %q, want %q", i, got, tt.want[i])
				}
			}
		})
	}
}
