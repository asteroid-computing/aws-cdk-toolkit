// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

// Command lookups is a CDK app whose synthesis needs context lookups, for comparing the toolkit's context providers with the CDK CLI's against a real account: `./walle compare lookups`.
//
// Its one stack deploys to the default account and region, which both the CLI and the toolkit give an app as CDK_DEFAULT_ACCOUNT and CDK_DEFAULT_REGION.
// It looks up only what every account has, so it needs no setup beyond credentials and a bootstrapped region: the availability zones, AWS's public Amazon Linux SSM parameter, the latest Amazon Linux AMI, and the default VPC and its default security group.
// The VPC lookups need the region to still have its default VPC.
// The security group lookup needs the VPC's ID, so the synthesis takes two rounds of lookups.
//
// It is not one of the fixtures `./walle fixtures synth` writes, because it needs credentials.
package main

import (
	"os"

	"github.com/aws/aws-cdk-go/awscdk/v2"
	"github.com/aws/aws-cdk-go/awscdk/v2/awsec2"
	"github.com/aws/aws-cdk-go/awscdk/v2/awss3"
	"github.com/aws/aws-cdk-go/awscdk/v2/awsssm"
	"github.com/aws/jsii-runtime-go"
)

func main() {
	defer jsii.Close()
	app := awscdk.NewApp(nil)
	stack := awscdk.NewStack(app, jsii.String("Lookups"), &awscdk.StackProps{
		Env: &awscdk.Environment{
			Account: jsii.String(os.Getenv("CDK_DEFAULT_ACCOUNT")),
			Region:  jsii.String(os.Getenv("CDK_DEFAULT_REGION")),
		},
	})

	output(stack, "AvailabilityZones", awscdk.Fn_Join(jsii.String(","), stack.AvailabilityZones()))
	output(stack, "AmazonLinuxParameter", awsssm.StringParameter_ValueFromLookup(stack, jsii.String("/aws/service/ami-amazon-linux-latest/al2023-ami-kernel-default-x86_64"), nil, nil))
	image := awsec2.MachineImage_Lookup(&awsec2.LookupMachineImageProps{
		Name:   jsii.String("al2023-ami-2023.*-kernel-6.1-x86_64"),
		Owners: jsii.Strings("amazon"),
	})
	output(stack, "AmazonLinuxImage", image.GetImage(stack).ImageId)
	vpc := awsec2.Vpc_FromLookup(stack, jsii.String("DefaultVpc"), &awsec2.VpcLookupOptions{IsDefault: jsii.Bool(true)})
	output(stack, "DefaultVpc", vpc.VpcId())
	group := awsec2.SecurityGroup_FromLookupByName(stack, jsii.String("DefaultSecurityGroup"), jsii.String("default"), vpc)
	output(stack, "DefaultSecurityGroup", group.SecurityGroupId())

	// A resource, so the stack is an ordinary deployable one.
	awss3.NewBucket(stack, jsii.String("Bucket"), nil)

	app.Synth(nil)
}

func output(stack awscdk.Stack, id string, value *string) {
	awscdk.NewCfnOutput(stack, jsii.String(id+"Output"), &awscdk.CfnOutputProps{Value: value})
}
