// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package main

// Translations of the toolkit-lib fixtures upstream keeps only as TypeScript builders (test/_fixtures/<name>/index.ts at the pinned commit).
// Names and construct IDs match upstream's, so ported upstream tests find the stacks they expect.

import (
	"encoding/json/v2"
	"fmt"
	"maps"
	"os"
	"slices"

	"github.com/aws/aws-cdk-go/awscdk/v2"
	"github.com/aws/aws-cdk-go/awscdk/v2/awss3"
	"github.com/aws/constructs-go/constructs/v10"
	"github.com/aws/jsii-runtime-go"
)

func init() {
	fixtures["exclude-refactor"] = excludeRefactor
	fixtures["multiple-environments"] = multipleEnvironments
	fixtures["stack-with-nested-validation-report"] = stackWithNestedValidationReport
	fixtures["stack-with-stage"] = stackWithStage
	fixtures["stack-with-two-buckets"] = stackWithTwoBuckets
	fixtures["stage-only"] = stageOnly
}

func excludeRefactor(app awscdk.App) {
	stack := awscdk.NewStack(app, jsii.String("Stack1"), nil)
	bucket := awss3.NewBucket(stack, jsii.String("MyBucket"), nil)
	bucket.Node().DefaultChild().Node().AddMetadata(jsii.String("aws:cdk:do-not-refactor"), true, nil)
}

func multipleEnvironments(app awscdk.App) {
	stack1 := awscdk.NewStack(app, jsii.String("Stack1"), &awscdk.StackProps{Env: env("us-east-1")})
	awss3.NewBucket(stack1, jsii.String("NewBucketNameInStack1"), nil)
	stack2 := awscdk.NewStack(app, jsii.String("Stack2"), &awscdk.StackProps{Env: env("us-east-2")})
	awss3.NewBucket(stack2, jsii.String("NewBucketNameInStack2"), nil)
}

// stackWithNestedValidationReport puts a stack inside a plain grouping construct (not a Stage), so its hierarchical ID is myGroup/MyStack although it lives in the top-level assembly.
// A policy validation plugin reports every bucket as a violation.
func stackWithNestedValidationReport(app awscdk.App) {
	awscdk.Validations_Of(app).AddPlugins(&noPublicBucketsPlugin{})
	group := constructs.NewConstruct(app, jsii.String("myGroup"))
	stack := awscdk.NewStack(group, jsii.String("MyStack"), &awscdk.StackProps{Env: env("us-east-1")})
	awss3.NewBucket(stack, jsii.String("MyBucket"), nil)
}

// noPublicBucketsPlugin is upstream's NoPublicBucketsPlugin: an error violation for every bucket in every template.
type noPublicBucketsPlugin struct{}

func (*noPublicBucketsPlugin) Name() *string       { return jsii.String("TestPlugin") }
func (*noPublicBucketsPlugin) Version() *string    { return jsii.String("1.0.0") }
func (*noPublicBucketsPlugin) RuleIds() *[]*string { return nil }

func (*noPublicBucketsPlugin) Validate(context awscdk.IPolicyValidationContext) *awscdk.PolicyValidationPluginReport {
	var violating []*awscdk.PolicyViolatingResource
	for _, st := range *context.StackTemplates() {
		b, err := os.ReadFile(*st.TemplatePath)
		if err != nil {
			panic(fmt.Sprintf("reading %s: %v", *st.TemplatePath, err))
		}
		var template struct {
			Resources map[string]struct{ Type string }
		}
		if err := json.Unmarshal(b, &template); err != nil {
			panic(fmt.Sprintf("parsing %s: %v", *st.TemplatePath, err))
		}
		// Upstream walks the template in its own order; a Go map has none, so sort for stable output.
		for _, id := range slices.Sorted(maps.Keys(template.Resources)) {
			if template.Resources[id].Type == "AWS::S3::Bucket" {
				violating = append(violating, &awscdk.PolicyViolatingResource{
					ResourceLogicalId: jsii.String(id),
					TemplatePath:      st.TemplatePath,
					Locations:         jsii.Strings("/Resources/" + id),
				})
			}
		}
	}
	if len(violating) == 0 {
		return &awscdk.PolicyValidationPluginReport{Success: jsii.Bool(true), Violations: &[]*awscdk.PolicyViolation{}}
	}
	return &awscdk.PolicyValidationPluginReport{
		Success: jsii.Bool(false),
		Violations: &[]*awscdk.PolicyViolation{{
			RuleName:           jsii.String("no-public-buckets"),
			Description:        jsii.String("S3 Buckets must not be publicly accessible"),
			Fix:                jsii.String("Set PublicAccessBlockConfiguration on the bucket"),
			Severity:           jsii.String("error"),
			ViolatingResources: &violating,
		}},
	}
}

// stackWithStage has hierarchical IDs TopLevelStack and Stage/StackInStage.
func stackWithStage(app awscdk.App) {
	awscdk.NewStack(app, jsii.String("TopLevelStack"), nil)
	stage := awscdk.NewStage(app, jsii.String("Stage"), nil)
	awscdk.NewStack(stage, jsii.String("StackInStage"), nil)
}

func stackWithTwoBuckets(app awscdk.App) {
	stack := awscdk.NewStack(app, jsii.String("Stack1"), &awscdk.StackProps{Env: env("us-east-1")})
	awss3.NewBucket(stack, jsii.String("MyBucket1"), nil)
	awss3.NewBucket(stack, jsii.String("MyBucket2"), nil)
}

// stageOnly has no top-level stack: its only stack is Stage/StackInStage.
func stageOnly(app awscdk.App) {
	stage := awscdk.NewStage(app, jsii.String("Stage"), nil)
	awscdk.NewStack(stage, jsii.String("StackInStage"), nil)
}
