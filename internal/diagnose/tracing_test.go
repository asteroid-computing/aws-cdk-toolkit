// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package diagnose_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/diagnose"
)

// The tests from upstream's stack-source-tracing.test.ts, on assemblies written by the test.

const bucketTemplate = `{"Resources": {"MyBucketD5B70704": {"Type": "AWS::S3::Bucket", "Metadata": {"aws:cdk:path": "MyStack/MyBucket/Resource"}}}}`

func TestStackTracerTraceResource(t *testing.T) {
	t.Run("finds construct path from template metadata", func(t *testing.T) {
		got, err := diagnose.NewStackTracer(writeStack(t, bucketTemplate, `{}`)).TraceResource("arn:stack", nil, "MyBucketD5B70704")
		if err != nil || got == nil || got.ConstructPath != "MyStack/MyBucket/Resource" {
			t.Errorf("TraceResource() = %+v, %v; want MyStack/MyBucket/Resource", got, err)
		}
	})
	t.Run("finds creation stack trace from artifact metadata", func(t *testing.T) {
		stack := writeStack(t, bucketTemplate, `{"/MyStack/MyBucket/Resource": [{"type": "aws:cdk:logicalId", "data": "MyBucketD5B70704", "trace": ["at new Bucket (lib/bucket.ts:42)", "at new MyStack (lib/stack.ts:10)"]}]}`)
		got, err := diagnose.NewStackTracer(stack).TraceResource("arn:stack", nil, "MyBucketD5B70704")
		if want := []string{"at new Bucket (lib/bucket.ts:42)", "at new MyStack (lib/stack.ts:10)"}; err != nil || got == nil || !slices.Equal(got.CreationStackTrace, want) {
			t.Errorf("TraceResource() = %+v, %v; want trace %q", got, err, want)
		}
	})
	t.Run("finds creation stack trace from aws:cdk:creationStack metadata", func(t *testing.T) {
		stack := writeStack(t, bucketTemplate, `{"/MyStack/MyBucket/Resource": [{"type": "aws:cdk:creationStack", "data": ["at new Bucket (lib/bucket.ts:99)", "at new MyStack (lib/stack.ts:5)"]}]}`)
		got, err := diagnose.NewStackTracer(stack).TraceResource("arn:stack", nil, "MyBucketD5B70704")
		if want := []string{"at new Bucket (lib/bucket.ts:99)", "at new MyStack (lib/stack.ts:5)"}; err != nil || got == nil || !slices.Equal(got.CreationStackTrace, want) {
			t.Errorf("TraceResource() = %+v, %v; want trace %q", got, err, want)
		}
	})
	t.Run("returns undefined when resource has no metadata", func(t *testing.T) {
		got, err := diagnose.NewStackTracer(writeStack(t, `{"Resources": {"MyBucketD5B70704": {"Type": "AWS::S3::Bucket"}}}`, `{}`)).TraceResource("arn:stack", nil, "MyBucketD5B70704")
		if got != nil || err != nil {
			t.Errorf("TraceResource() = %+v, %v; want nil", got, err)
		}
	})
	t.Run("returns undefined for non-existent logical ID", func(t *testing.T) {
		got, err := diagnose.NewStackTracer(writeStack(t, bucketTemplate, `{}`)).TraceResource("arn:stack", nil, "NonExistent")
		if got != nil || err != nil {
			t.Errorf("TraceResource() = %+v, %v; want nil", got, err)
		}
	})
	t.Run("traces into nested stacks", func(t *testing.T) {
		stack := writeStack(t,
			`{"Resources": {"NestedStackResource": {"Type": "AWS::CloudFormation::Stack", "Metadata": {"aws:asset:path": "nested-template.json", "aws:cdk:path": "MyStack/NestedStack.NestedStackResource"}}}}`, `{}`,
			"nested-template.json", `{"Resources": {"InnerBucket": {"Type": "AWS::S3::Bucket", "Metadata": {"aws:cdk:path": "MyStack/NestedStack/InnerBucket/Resource"}}}}`,
		)
		got, err := diagnose.NewStackTracer(stack).TraceResource("arn:nested-stack", []string{"NestedStackResource"}, "InnerBucket")
		if err != nil || got == nil || got.ConstructPath != "MyStack/NestedStack/InnerBucket/Resource" {
			t.Errorf("TraceResource() = %+v, %v; want MyStack/NestedStack/InnerBucket/Resource", got, err)
		}
	})
	t.Run("returns undefined when nested stack template cannot be found", func(t *testing.T) {
		stack := writeStack(t, `{"Resources": {"NestedStackResource": {"Type": "AWS::CloudFormation::Stack"}}}`, `{}`)
		got, err := diagnose.NewStackTracer(stack).TraceResource("arn:nested-stack", []string{"NestedStackResource"}, "InnerBucket")
		if got != nil || err != nil {
			t.Errorf("TraceResource() = %+v, %v; want nil", got, err)
		}
	})
}

func TestStackTracerTraceStack(t *testing.T) {
	t.Run("returns construct path for root stack", func(t *testing.T) {
		got, err := diagnose.NewStackTracer(writeStack(t, `{"Resources": {}}`, `{}`)).TraceStack("arn:stack", nil)
		if err != nil || !reflect.DeepEqual(got, &cdkerr.SourceTrace{ConstructPath: "MyStack"}) {
			t.Errorf("TraceStack() = %+v, %v; want MyStack", got, err)
		}
	})
	t.Run("traces nested stack by popping last logicalId and tracing as resource", func(t *testing.T) {
		stack := writeStack(t, `{"Resources": {"NestedStackResource": {"Type": "AWS::CloudFormation::Stack", "Metadata": {"aws:cdk:path": "MyStack/NestedStack.NestedStackResource"}}}}`, `{}`)
		parents := []string{"NestedStackResource"}
		got, err := diagnose.NewStackTracer(stack).TraceStack("arn:nested-stack", parents)
		if err != nil || got == nil || got.ConstructPath != "MyStack/NestedStack.NestedStackResource" {
			t.Errorf("TraceStack() = %+v, %v; want MyStack/NestedStack.NestedStackResource", got, err)
		}
		// Upstream pops the logical ID off the caller's list (G.9-D4).
		if !slices.Equal(parents, []string{"NestedStackResource"}) {
			t.Errorf("parents = %q after tracing, want them unchanged", parents)
		}
	})
}
