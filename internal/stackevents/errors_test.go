// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package stackevents

import (
	"reflect"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
)

const errorsStackARN = "arn:aws:cloudformation:us-east-1:123456789012:stack/MyStack/abc"

// resourceEvent is an event of MyStack's resource logicalID, changed by edit.
func resourceEvent(logicalID string, edit func(*types.StackEvent)) ResourceEvent {
	e := types.StackEvent{StackId: aws.String(errorsStackARN), StackName: aws.String("MyStack"), Timestamp: aws.Time(time.Now()), LogicalResourceId: aws.String(logicalID), ResourceType: aws.String("AWS::S3::Bucket")}
	edit(&e)
	return ResourceEvent{Event: e}
}

func failedHook(logicalID string, status types.HookStatus, reason string) ResourceEvent {
	return resourceEvent(logicalID, func(e *types.StackEvent) {
		e.ResourceStatus, e.HookStatus, e.HookType, e.HookInvocationId = "UPDATE_IN_PROGRESS", status, aws.String("Private::Guard::TestHook"), aws.String("hook-invocation-1")
		if reason != "" {
			e.HookStatusReason = aws.String(reason)
		}
	})
}

func failedResource(reason string) ResourceEvent {
	return resourceEvent("MyBucket", func(e *types.StackEvent) {
		e.ResourceStatus, e.ResourceStatusReason = "CREATE_FAILED", aws.String(reason)
	})
}

func TestResourceErrorsHookFailures(t *testing.T) {
	const named = "The following hook(s) failed: [Private::Guard::TestHook]"
	tests := []struct {
		name   string
		events []ResourceEvent
		want   []HookFailure
	}{
		{
			name:   "a preceding hook failure is attached to the error it caused",
			events: []ResourceEvent{failedHook("MyBucket", "HOOK_COMPLETE_FAILED", "Template failed validation"), failedResource(named)},
			want:   []HookFailure{{HookType: "Private::Guard::TestHook", HookInvocationID: "hook-invocation-1", HookStatusReason: "Template failed validation"}},
		},
		{
			name:   "a hook the reason doesn't name isn't attached",
			events: []ResourceEvent{failedHook("MyBucket", "HOOK_COMPLETE_FAILED", ""), failedResource("Some unrelated failure")},
		},
		{
			name:   "a hook failure on another resource isn't attached",
			events: []ResourceEvent{failedHook("OtherResource", "HOOK_COMPLETE_FAILED", ""), failedResource(named)},
		},
		{
			name:   "a hook that didn't fail isn't attached",
			events: []ResourceEvent{failedHook("MyBucket", "HOOK_COMPLETE_SUCCEEDED", ""), failedResource(named)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var r ResourceErrors
			r.update(tt.events...)
			all := r.All()
			if len(all) != 1 || all[0].LogicalID != "MyBucket" {
				t.Fatalf("errors = %+v, want MyBucket's", all)
			}
			if !reflect.DeepEqual(all[0].HookFailures, tt.want) {
				t.Errorf("hook failures = %+v, want %+v", all[0].HookFailures, tt.want)
			}
		})
	}
}

func TestResourceErrorsLeavesOut(t *testing.T) {
	var r ResourceErrors
	r.update(
		resourceEvent("Cancelled", func(e *types.StackEvent) {
			e.ResourceStatus, e.ResourceStatusReason = "CREATE_FAILED", aws.String("Resource creation cancelled")
		}),
		resourceEvent("Nested", func(e *types.StackEvent) {
			e.ResourceStatus, e.ResourceType = "UPDATE_FAILED", aws.String(stackType)
		}),
		resourceEvent("Done", func(e *types.StackEvent) { e.ResourceStatus = "CREATE_COMPLETE" }),
		resourceEvent("Rollback", func(e *types.StackEvent) {
			e.ResourceStatus, e.ResourceStatusReason = "UPDATE_ROLLBACK_IN_PROGRESS", aws.String("rolling back")
		}),
	)
	if got := r.Messages(); !reflect.DeepEqual(got, []string{"rolling back"}) {
		t.Errorf("messages = %q, want only the rollback's", got)
	}
}

func TestErrorCode(t *testing.T) {
	tests := []struct {
		resourceType, reason, want string
	}{
		{"AWS::S3::Bucket", "Bucket exists (HandlerErrorCode: AlreadyExists)", "S3Bucket:AlreadyExists"},
		{"AWS::Lambda::Function", "Bad (Service: Lambda, Status Code: 400, Error Code: InvalidParameterValueException)", "LambdaFunction:InvalidParameterValueException"},
		{"AWS::S3::Bucket", "no code here", "S3Bucket:UnknownError"},
		{"Private::Resource::Type", "Error Code: X", "PrivateResourceError"},
		{"Custom::S3AutoDeleteObjects", "failed", "CustomS3AutoDeleteObjects:UnknownError"},
		{"Custom::MyThing", "failed", "PrivateResourceError"},
		{"", "failed", "PrivateResourceError"},
	}
	for _, tt := range tests {
		e := types.StackEvent{ResourceType: aws.String(tt.resourceType), ResourceStatusReason: aws.String(tt.reason)}
		if got := ErrorCode(e); got != tt.want {
			t.Errorf("ErrorCode(%s, %q) = %q, want %q", tt.resourceType, tt.reason, got, tt.want)
		}
	}
}

// The operation principals tests of upstream's resource-errors.test.ts.

func principalEvent(id, logicalID, resourceType, physicalID, status string) ResourceEvent {
	return resourceEvent(logicalID, func(e *types.StackEvent) {
		e.EventId, e.ResourceType, e.ResourceStatus = aws.String(id), aws.String(resourceType), types.ResourceStatus(status)
		if physicalID != "" {
			e.PhysicalResourceId = aws.String(physicalID)
		}
	})
}

func TestResourceErrorsPrincipals(t *testing.T) {
	t.Run("records roles and functions seen in any event, including ones later rolled back", func(t *testing.T) {
		var r ResourceErrors
		r.update(
			// No physical ID yet on the first CREATE_IN_PROGRESS event.
			principalEvent("1", "NewRole", "AWS::IAM::Role", "", "CREATE_IN_PROGRESS"),
			principalEvent("2", "NewRole", "AWS::IAM::Role", "MyStack-NewRole-abc", "CREATE_COMPLETE"),
			principalEvent("3", "Fn", "AWS::Lambda::Function", "MyStack-Fn-def", "CREATE_FAILED"),
			principalEvent("4", "NewRole", "AWS::IAM::Role", "MyStack-NewRole-abc", "DELETE_COMPLETE"),
		)
		want := []OperationPrincipal{
			{StackARN: errorsStackARN, LogicalID: "NewRole", ResourceType: "AWS::IAM::Role", PhysicalID: "MyStack-NewRole-abc"},
			{StackARN: errorsStackARN, LogicalID: "Fn", ResourceType: "AWS::Lambda::Function", PhysicalID: "MyStack-Fn-def"},
		}
		if got := r.Principals(); !reflect.DeepEqual(got, want) {
			t.Errorf("Principals = %+v, want %+v", got, want)
		}
	})
	t.Run("records both the old and the new physical ID of a replaced role", func(t *testing.T) {
		var r ResourceErrors
		r.update(
			principalEvent("1", "Role", "AWS::IAM::Role", "old-role", "UPDATE_IN_PROGRESS"),
			principalEvent("2", "Role", "AWS::IAM::Role", "new-role", "UPDATE_COMPLETE"),
		)
		var got []string
		for _, p := range r.Principals() {
			got = append(got, p.PhysicalID)
		}
		if want := []string{"old-role", "new-role"}; !reflect.DeepEqual(got, want) {
			t.Errorf("physical IDs = %q, want %q", got, want)
		}
	})
	t.Run("ignores resources that do not act as principals", func(t *testing.T) {
		var r ResourceErrors
		r.update(principalEvent("1", "Bucket", "AWS::S3::Bucket", "my-bucket", "CREATE_COMPLETE"))
		if got := r.Principals(); len(got) != 0 {
			t.Errorf("Principals = %+v, want none", got)
		}
	})
}
