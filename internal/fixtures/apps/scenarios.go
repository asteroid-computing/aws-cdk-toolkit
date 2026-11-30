// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

// Scenarios of our own: the shapes of cloud assembly the loader and later epics need that upstream's fixtures don't cover.

import (
	"path/filepath"

	"github.com/aws/aws-cdk-go/awscdk/v2"
	"github.com/aws/aws-cdk-go/awscdk/v2/awsecrassets"
	"github.com/aws/aws-cdk-go/awscdk/v2/awss3"
	"github.com/aws/aws-cdk-go/awscdk/v2/awss3assets"
	"github.com/aws/aws-cdk-go/awscdk/v2/awssqs"
	"github.com/aws/aws-cdk-go/awscdk/v2/awsssm"
	"github.com/aws/constructs-go/constructs/v10"
	"github.com/aws/jsii-runtime-go"
)

func init() {
	fixtures["cross-stack-references"] = crossStackReferences
	fixtures["feature-flags"] = featureFlags
	fixtures["nested-stack"] = nestedStack
	fixtures["refactored-before"] = refactoredBefore
	fixtures["refactored-after"] = refactoredAfter
	fixtures["stack-with-file-and-image-assets"] = stackWithFileAndImageAssets
	fixtures["stages"] = stages
}

// crossStackReferences has a consumer stack that reads a producer stack's bucket name, so the consumer depends on the producer through an export.
// The consumer's stack name differs from its construct ID.
//
// The reference strength is set to "strong", the default, because without it aws-cdk-lib warns, and the warning's stack trace holds the jsii runtime's temporary directories, which differ on every run.
func crossStackReferences(app awscdk.App) {
	app.Node().SetContext(jsii.String("@aws-cdk/core:defaultCrossStackReferences"), jsii.String("strong"))
	producer := awscdk.NewStack(app, jsii.String("Producer"), &awscdk.StackProps{Env: env("us-east-1")})
	bucket := awss3.NewBucket(producer, jsii.String("Bucket"), nil)
	consumer := awscdk.NewStack(app, jsii.String("Consumer"), &awscdk.StackProps{
		Env:       env("us-east-1"),
		StackName: jsii.String("consumer-with-its-own-name"),
	})
	awsssm.NewStringParameter(consumer, jsii.String("BucketName"), &awsssm.StringParameterProps{StringValue: bucket.BucketName()})
}

// featureFlags configures two feature flags, so its feature flag report has user values (M.6-D5): one set to the value aws-cdk-lib recommends, and one against it, whose unconfigured value is the recommended one.
// Neither changes the template of its stack, which holds a queue so that template validation finds nothing.
func featureFlags(app awscdk.App) {
	app.Node().SetContext(jsii.String("@aws-cdk/aws-iam:minimizePolicies"), jsii.Bool(true))
	app.Node().SetContext(jsii.String("@aws-cdk/aws-apigateway:usagePlanKeyOrderInsensitiveId"), jsii.Bool(false))
	stack := awscdk.NewStack(app, jsii.String("Flags"), &awscdk.StackProps{Env: env("us-east-1")})
	awssqs.NewQueue(stack, jsii.String("Queue"), nil)
}

// nestedStack has a stack holding a nested stack, whose template is a separate file in the assembly.
func nestedStack(app awscdk.App) {
	parent := awscdk.NewStack(app, jsii.String("Parent"), &awscdk.StackProps{Env: env("us-east-1")})
	nested := awscdk.NewNestedStack(parent, jsii.String("Nested"), nil)
	awssqs.NewQueue(nested, jsii.String("Queue"), nil)
}

// refactoredBefore is an app of two stacks, Inventory with a bucket and a queue, and Orders with a parameter, which refactoredAfter refactors.
func refactoredBefore(app awscdk.App) {
	inventory := awscdk.NewStack(app, jsii.String("Inventory"), &awscdk.StackProps{Env: env("us-east-1")})
	awss3.NewBucket(inventory, jsii.String("Bucket"), nil)
	awssqs.NewQueue(inventory, jsii.String("Queue"), nil)
	orders := awscdk.NewStack(app, jsii.String("Orders"), &awscdk.StackProps{Env: env("us-east-1")})
	awsssm.NewStringParameter(orders, jsii.String("Config"), &awsssm.StringParameterProps{StringValue: jsii.String("orders")})
}

// refactoredAfter is refactoredBefore refactored: Inventory's bucket moves under a construct, which renames its logical ID, and its queue moves to Orders, each otherwise unchanged.
func refactoredAfter(app awscdk.App) {
	inventory := awscdk.NewStack(app, jsii.String("Inventory"), &awscdk.StackProps{Env: env("us-east-1")})
	awss3.NewBucket(constructs.NewConstruct(inventory, jsii.String("Storage")), jsii.String("Bucket"), nil)
	orders := awscdk.NewStack(app, jsii.String("Orders"), &awscdk.StackProps{Env: env("us-east-1")})
	awsssm.NewStringParameter(orders, jsii.String("Config"), &awsssm.StringParameterProps{StringValue: jsii.String("orders")})
	awssqs.NewQueue(orders, jsii.String("Queue"), nil)
}

// stackWithFileAndImageAssets has a file asset (a directory, zipped) and a container image asset, and so an asset manifest artifact.
// Synthesis only stages the image's directory; nothing is built.
func stackWithFileAndImageAssets(app awscdk.App) {
	stack := awscdk.NewStack(app, jsii.String("Assets"), &awscdk.StackProps{Env: env("us-east-1")})
	awss3assets.NewAsset(stack, jsii.String("Site"), &awss3assets.AssetProps{Path: assetPath("site")})
	awsecrassets.NewDockerImageAsset(stack, jsii.String("Image"), &awsecrassets.DockerImageAssetProps{Directory: assetPath("image")})
}

// stages has two Stages, each a nested cloud assembly, in two environments, with a dependency between the stacks inside each.
func stages(app awscdk.App) {
	for _, s := range []struct{ id, region string }{{"Dev", "eu-west-1"}, {"Prod", "us-east-1"}} {
		stage := awscdk.NewStage(app, jsii.String(s.id), &awscdk.StageProps{Env: env(s.region)})
		network := awscdk.NewStack(stage, jsii.String("Network"), nil)
		service := awscdk.NewStack(stage, jsii.String("Service"), nil)
		service.AddStackDependency(network, jsii.String("the service runs in the network"))
		awssqs.NewQueue(network, jsii.String("Queue"), nil)
		awssqs.NewQueue(service, jsii.String("Queue"), nil)
	}
}

// assetPath returns the absolute path of a directory under assets.
// It resolves against the working directory, which walle sets to this module's directory.
func assetPath(name string) *string {
	p, err := filepath.Abs(filepath.Join("assets", name))
	if err != nil {
		panic(err)
	}
	return jsii.String(p)
}
