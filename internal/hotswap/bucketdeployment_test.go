// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package hotswap

import (
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/deploy"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The tests of upstream's s3-bucket-hotswap-deployments.test.ts and iam-policy-hotswap-deployment.test.ts, each in both modes.

// invokePayload is the event a bucket deployment's handler is invoked with, with the resource properties, as JSON.
func invokePayload(properties string) string {
	const req = "required-to-be-present-by-cfn"
	return `{"RequestType":"Update","ResponseURL":"` + req + `","PhysicalResourceId":"` + req + `","StackId":"` + req + `","RequestId":"` + req + `","LogicalResourceId":"` + req + `","ResourceProperties":` + properties + `}`
}

// wantInvoke checks that the function was invoked with the payload, exactly as JSON.stringify writes it.
func (e *env) wantInvoke(t *testing.T, functionName, payload string) {
	t.Helper()
	calls := e.f.CallsTo("Invoke")
	for _, c := range calls {
		if c.Params.Get("FunctionName") == functionName && c.Body == payload {
			return
		}
	}
	t.Errorf("Invoke calls = %+v, want one of %s with %s", calls, functionName, payload)
}

// wantInvokeOnlyInHotswapOnly checks the result of a bucket deployment's change beside one that can't be hotswapped: nil and no invocation in fall-back mode, and the invocation in hotswap-only mode.
func (e *env) wantInvokeOnlyInHotswapOnly(t *testing.T, mode iohost.HotswapMode, res any, err error, functionName, payload string) {
	t.Helper()
	if err != nil {
		t.Fatalf("Try() error = %v", err)
	}
	if mode == iohost.HotswapFallBack {
		if res != nil {
			t.Errorf("Try() = %+v, want nil", res)
		}
		e.wantNoLambdaCall(t, "Invoke")
		return
	}
	if r, ok := res.(*deploy.Deployed); !ok || r.NoOp {
		t.Errorf("Try() = %+v, want a result that isn't a no-op", res)
	}
	e.wantInvoke(t, functionName, payload)
}

const deploymentLambdaARN = "arn:swa:lambda:here:123456789012:function:my-deployment-lambda"

func TestS3BucketDeploymentsUpstream(t *testing.T) {
	runModes(t, "calls the lambdaInvoke() API when it receives only an asset difference in an S3 bucket deployment and evaluates CFN expressions in S3 Deployment Properties", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, `{"Resources": {"S3Deployment": {"Type": "Custom::CDKBucketDeployment", "Properties": {"ServiceToken": "a-lambda-arn", "SourceBucketNames": ["src-bucket"], "SourceObjectKeys": ["src-key-old"], "DestinationBucketName": "dest-bucket", "DestinationBucketKeyPrefix": "my-key/some-old-prefix"}}}}`)
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"S3Deployment": {"Type": "Custom::CDKBucketDeployment", "Properties": {"ServiceToken": "a-lambda-arn", "SourceBucketNames": ["src-bucket"], "SourceObjectKeys": {"Fn::Split": ["-", "key1-key2-key3"]}, "DestinationBucketName": "dest-bucket", "DestinationBucketKeyPrefix": "my-key/some-new-prefix"}}}}`, nil), nil)
		wantResult(t, res, err, false, false)
		e.wantInvoke(t, "a-lambda-arn", invokePayload(`{"SourceBucketNames":["src-bucket"],"SourceObjectKeys":["key1","key2","key3"],"DestinationBucketName":"dest-bucket","DestinationBucketKeyPrefix":"my-key/some-new-prefix"}`))
	})
	runModes(t, "does not call the invoke() API when a resource with type that is not Custom::CDKBucketDeployment but has the same properties is changed", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, `{"Resources": {"S3Deployment": {"Type": "Custom::NotCDKBucketDeployment", "Properties": {"SourceObjectKeys": ["src-key-old"]}}}}`)
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"S3Deployment": {"Type": "Custom::NotCDKBucketDeployment", "Properties": {"SourceObjectKeys": ["src-key-new"]}}}}`, nil), nil)
		wantSkipped(t, mode, res, err)
		e.wantNoLambdaCall(t, "Invoke")
	})
	runModes(t, "does not call the invokeLambda() api if the updated Policy has no Roles in CLASSIC mode but does in HOTSWAP_ONLY mode", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		template := func(key, param string) string {
			return `{"Parameters": {"WebsiteBucketParamOld": {"Type": "String"}, "WebsiteBucketParamNew": {"Type": "String"}}, "Resources": {"S3Deployment": {"Type": "Custom::CDKBucketDeployment", "Properties": {"ServiceToken": "a-lambda-arn", "SourceObjectKeys": ["` + key + `"], "SourceBucketNames": ["src-bucket"], "DestinationBucketName": "dest-bucket"}}, "Policy": {"Type": "AWS::IAM::Policy", "Properties": {"PolicyName": "my-policy", "PolicyDocument": {"Statement": [{"Action": ["s3:GetObject*"], "Effect": "Allow", "Resource": {"Ref": "` + param + `"}}]}}}}}`
		}
		e.deployed(stackName, template("src-key-old", "WebsiteBucketParamOld"))
		res, err := e.try(t, mode, artifact(t, stackName, template("src-key-new", "WebsiteBucketParamNew"), nil), nil)
		e.wantInvokeOnlyInHotswapOnly(t, mode, resultOf(res), err, "a-lambda-arn", invokePayload(`{"SourceObjectKeys":["src-key-new"],"SourceBucketNames":["src-bucket"],"DestinationBucketName":"dest-bucket"}`))
	})
	runModes(t, "throws an error when the serviceToken fails evaluation in the template", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		template := func(key string) string {
			return `{"Resources": {"S3Deployment": {"Type": "Custom::CDKBucketDeployment", "Properties": {"ServiceToken": {"Ref": "BadLamba"}, "SourceBucketNames": ["src-bucket"], "SourceObjectKeys": ["` + key + `"], "DestinationBucketName": "dest-bucket"}}}}`
		}
		e.deployed(stackName, template("src-key-old"))
		_, err := e.try(t, mode, artifact(t, stackName, template("src-key-new"), nil), nil)
		wantErrorContaining(t, err, "Parameter or resource 'BadLamba' could not be found for evaluation")
		e.wantNoLambdaCall(t, "Invoke")
	})

	// Old-style synthesis: the policy of the deployment's handler refers to the assets directly, so it changes with them.
	const (
		parameters    = `{"WebsiteBucketParamOld": {"Type": "String"}, "WebsiteBucketParamNew": {"Type": "String"}, "DifferentBucketParamNew": {"Type": "String"}}`
		serviceRole   = `{"Type": "AWS::IAM::Role", "Properties": {"AssumeRolePolicyDocument": {"Statement": [{"Action": "sts:AssumeRole", "Effect": "Allow", "Principal": {"Service": "lambda.amazonaws.com"}}], "Version": "2012-10-17"}}}`
		policyOld     = `{"Type": "AWS::IAM::Policy", "Properties": {"PolicyName": "my-policy-old", "Roles": [{"Ref": "ServiceRole"}], "PolicyDocument": {"Statement": [{"Action": ["s3:GetObject*"], "Effect": "Allow", "Resource": {"Ref": "WebsiteBucketParamOld"}}]}}}`
		policyNew     = `{"Type": "AWS::IAM::Policy", "Properties": {"PolicyName": "my-policy-new", "Roles": [{"Ref": "ServiceRole"}], "PolicyDocument": {"Statement": [{"Action": ["s3:GetObject*"], "Effect": "Allow", "Resource": {"Ref": "WebsiteBucketParamNew"}}]}}}`
		policy2Old    = `{"Type": "AWS::IAM::Policy", "Properties": {"PolicyName": "my-policy-old-2", "Roles": [{"Ref": "ServiceRole"}], "PolicyDocument": {"Statement": [{"Action": ["s3:GetObject*"], "Effect": "Allow", "Resource": {"Ref": "WebsiteBucketParamOld"}}]}}}`
		policy2New    = `{"Type": "AWS::IAM::Policy", "Properties": {"PolicyName": "my-policy-new-2", "Roles": [{"Ref": "ServiceRole2"}], "PolicyDocument": {"Statement": [{"Action": ["s3:GetObject*"], "Effect": "Allow", "Resource": {"Ref": "DifferentBucketParamOld"}}]}}}`
		lambdaRole    = `{"Type": "AWS::Lambda::Function", "Role": {"Fn::GetAtt": ["ServiceRole", "Arn"]}}`
		deploymentOld = `{"Type": "Custom::CDKBucketDeployment", "Properties": {"ServiceToken": {"Fn::GetAtt": ["S3DeploymentLambda", "Arn"]}, "SourceBucketNames": ["src-bucket-old"], "SourceObjectKeys": ["src-key-old"], "DestinationBucketName": "WebsiteBucketOld"}}`
		deploymentNew = `{"Type": "Custom::CDKBucketDeployment", "Properties": {"ServiceToken": {"Fn::GetAtt": ["S3DeploymentLambda", "Arn"]}, "SourceBucketNames": ["src-bucket-new"], "SourceObjectKeys": ["src-key-new"], "DestinationBucketName": "WebsiteBucketNew"}}`
		newProperties = `{"SourceBucketNames":["src-bucket-new"],"SourceObjectKeys":["src-key-new"],"DestinationBucketName":"WebsiteBucketNew"}`
	)
	oldStyle := func(t *testing.T, name string, test func(t *testing.T, e *env, mode iohost.HotswapMode)) {
		runModes(t, "old-style synthesis: "+name, func(t *testing.T, e *env, mode iohost.HotswapMode) {
			e.resources(stackName, summary("S3DeploymentLambda", "AWS::Lambda::Function", "my-deployment-lambda"), summary("ServiceRole", "AWS::IAM::Role", "my-service-role"))
			test(t, e, mode)
		})
	}
	oldStyle(t, "calls the lambdaInvoke() API when it receives an asset difference in an S3 bucket deployment and an IAM Policy difference using old-style synthesis", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, `{"Resources": {"Parameters": `+parameters+`, "ServiceRole": `+serviceRole+`, "Policy": `+policyOld+`, "S3DeploymentLambda": `+lambdaRole+`, "S3Deployment": `+deploymentOld+`}}`)
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"Parameters": `+parameters+`, "ServiceRole": `+serviceRole+`, "Policy": `+policyNew+`, "S3DeploymentLambda": `+lambdaRole+`, "S3Deployment": `+deploymentNew+`}}`, nil), map[string]string{"WebsiteBucketParamOld": "WebsiteBucketOld", "WebsiteBucketParamNew": "WebsiteBucketNew"})
		wantResult(t, res, err, false, false)
		e.wantInvoke(t, deploymentLambdaARN, invokePayload(newProperties))
	})
	oldStyle(t, "does not call the lambdaInvoke() API when the difference in the S3 deployment is referred to in one IAM policy change but not another in CLASSIC mode but does in HOTSWAP_ONLY", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, `{"Resources": {"ServiceRole": `+serviceRole+`, "Policy1": `+policyOld+`, "Policy2": `+policy2Old+`, "S3DeploymentLambda": `+lambdaRole+`, "S3Deployment": `+deploymentOld+`}}`)
		policy2 := `{"Properties": {"Roles": [{"Ref": "ServiceRole"}, "different-role"], "PolicyDocument": {"Statement": [{"Action": ["s3:GetObject*"], "Effect": "Allow", "Resource": {"Fn::GetAtt": ["DifferentBucketNew", "Arn"]}}]}}}`
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"ServiceRole": `+serviceRole+`, "Policy1": `+policyNew+`, "Policy2": `+policy2+`, "S3DeploymentLambda": `+lambdaRole+`, "S3Deployment": `+deploymentNew+`}}`, nil), nil)
		e.wantInvokeOnlyInHotswapOnly(t, mode, resultOf(res), err, deploymentLambdaARN, invokePayload(newProperties))
	})
	oldStyle(t, "does not call the lambdaInvoke() API when the lambda that references the role is referred to by something other than an S3 deployment in CLASSIC mode but does in HOTSWAP_ONLY mode", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		endpoint := `{"Type": "AWS::Lambda::Permission", "Properties": {"Action": "lambda:InvokeFunction", "FunctionName": {"Fn::GetAtt": ["S3DeploymentLambda", "Arn"]}, "Principal": "apigateway.amazonaws.com"}}`
		e.deployed(stackName, `{"Resources": {"ServiceRole": `+serviceRole+`, "Policy": `+policyOld+`, "S3DeploymentLambda": `+lambdaRole+`, "S3Deployment": `+deploymentOld+`, "Endpoint": `+endpoint+`}}`)
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"ServiceRole": `+serviceRole+`, "Policy": `+policyNew+`, "S3DeploymentLambda": `+lambdaRole+`, "S3Deployment": `+deploymentNew+`, "Endpoint": `+endpoint+`}}`, nil), nil)
		e.wantInvokeOnlyInHotswapOnly(t, mode, resultOf(res), err, deploymentLambdaARN, invokePayload(newProperties))
	})
	oldStyle(t, "calls the lambdaInvoke() API when it receives an asset difference in two S3 bucket deployments and IAM Policy differences using old-style synthesis", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		lambda2Old := `{"Type": "AWS::Lambda::Function", "Role": {"Fn::GetAtt": ["ServiceRole", "Arn"]}}`
		lambda2New := `{"Type": "AWS::Lambda::Function", "Role": {"Fn::GetAtt": ["ServiceRole2", "Arn"]}}`
		deployment2Old := `{"Type": "Custom::CDKBucketDeployment", "Properties": {"ServiceToken": {"Fn::GetAtt": ["S3DeploymentLambda2", "Arn"]}, "SourceBucketNames": ["src-bucket-old"], "SourceObjectKeys": ["src-key-old"], "DestinationBucketName": "DifferentBucketOld"}}`
		deployment2New := `{"Type": "Custom::CDKBucketDeployment", "Properties": {"ServiceToken": {"Fn::GetAtt": ["S3DeploymentLambda2", "Arn"]}, "SourceBucketNames": ["src-bucket-new"], "SourceObjectKeys": ["src-key-new"], "DestinationBucketName": "DifferentBucketNew"}}`
		e.deployed(stackName, `{"Resources": {"ServiceRole": `+serviceRole+`, "ServiceRole2": `+serviceRole+`, "Policy1": `+policyOld+`, "Policy2": `+policy2Old+`, "S3DeploymentLambda": `+lambdaRole+`, "S3DeploymentLambda2": `+lambda2Old+`, "S3Deployment": `+deploymentOld+`, "S3Deployment2": `+deployment2Old+`}}`)
		e.resources(stackName, summary("S3DeploymentLambda2", "AWS::Lambda::Function", "my-deployment-lambda-2"), summary("ServiceRole2", "AWS::IAM::Role", "my-service-role-2"))
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"Parameters": `+parameters+`, "ServiceRole": `+serviceRole+`, "ServiceRole2": `+serviceRole+`, "Policy1": `+policyNew+`, "Policy2": `+policy2New+`, "S3DeploymentLambda": `+lambdaRole+`, "S3DeploymentLambda2": `+lambda2New+`, "S3Deployment": `+deploymentNew+`, "S3Deployment2": `+deployment2New+`}}`, nil), map[string]string{"WebsiteBucketParamOld": "WebsiteBucketOld", "WebsiteBucketParamNew": "WebsiteBucketNew", "DifferentBucketParamNew": "WebsiteBucketNew"})
		wantResult(t, res, err, false, false)
		e.wantInvoke(t, deploymentLambdaARN, invokePayload(newProperties))
		e.wantInvoke(t, deploymentLambdaARN+"-2", invokePayload(`{"SourceBucketNames":["src-bucket-new"],"SourceObjectKeys":["src-key-new"],"DestinationBucketName":"DifferentBucketNew"}`))
	})
	oldStyle(t, "does not call the lambdaInvoke() API when it receives an asset difference in an S3 bucket deployment that references two different policies in CLASSIC mode but does in HOTSWAP_ONLY mode", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, `{"Resources": {"ServiceRole": `+serviceRole+`, "Policy1": `+policyOld+`, "Policy2": `+policy2Old+`, "S3DeploymentLambda": `+lambdaRole+`, "S3Deployment": `+deploymentOld+`}}`)
		policy2 := `{"Properties": {"Roles": [{"Ref": "ServiceRole"}], "PolicyDocument": {"Statement": [{"Action": ["s3:GetObject*"], "Effect": "Allow", "Resource": {"Fn::GetAtt": ["DifferentBucketNew", "Arn"]}}]}}}`
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"ServiceRole": `+serviceRole+`, "Policy1": `+policyNew+`, "Policy2": `+policy2+`, "S3DeploymentLambda": `+lambdaRole+`, "S3Deployment": `+deploymentNew+`}}`, nil), nil)
		e.wantInvokeOnlyInHotswapOnly(t, mode, resultOf(res), err, deploymentLambdaARN, invokePayload(newProperties))
	})
	oldStyle(t, "does not call the lambdaInvoke() API when a policy is referenced by a resource that is not an S3 deployment in CLASSIC mode but does in HOTSWAP_ONLY mode", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		other := `{"Type": "AWS::Not::S3Deployment", "Properties": {"Prop": {"Ref": "ServiceRole"}}}`
		e.deployed(stackName, `{"Resources": {"ServiceRole": `+serviceRole+`, "Policy1": `+policyOld+`, "S3DeploymentLambda": `+lambdaRole+`, "S3Deployment": `+deploymentOld+`, "NotADeployment": `+other+`}}`)
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"ServiceRole": `+serviceRole+`, "Policy1": `+policyNew+`, "S3DeploymentLambda": `+lambdaRole+`, "S3Deployment": `+deploymentNew+`, "NotADeployment": `+other+`}}`, nil), nil)
		e.wantInvokeOnlyInHotswapOnly(t, mode, resultOf(res), err, deploymentLambdaARN, invokePayload(newProperties))
	})
}

func TestIAMPolicyUpstream(t *testing.T) {
	runModes(t, "A change to an IAM Policy results in a full deployment for HOTSWAP and a noOp for HOTSWAP_ONLY", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		template := func(actions string) string {
			return `{"Resources": {"RoleOne": {"Type": "AWS::IAM::Role", "Properties": {"AssumeRolePolicyDocument": {"Statement": [{"Action": "sts:AssumeRole", "Effect": "Allow", "Principal": {"Service": "sqs.amazonaws.com"}}], "Version": "2012-10-17"}}}, "RoleDefaultPolicy": {"Type": "AWS::IAM::Policy", "Properties": {"PolicyDocument": {"Statement": [{"Action": ` + actions + `, "Effect": "Allow", "Resource": "*"}], "Version": "2012-10-17"}, "PolicyName": "roleDefaultPolicy", "Roles": [{"Ref": "RoleOne"}]}}}}`
		}
		e.deployed(stackName, template(`["sqs:ChangeMessageVisibility", "sqs:DeleteMessage", "sqs:GetQueueAttributes", "sqs:GetQueueUrl", "sqs:ReceiveMessage"]`))
		e.resources(stackName, summary("RoleOne", "AWS::IAM::Role", "RoleOne"))
		res, err := e.try(t, mode, artifact(t, stackName, template(`["sqs:DeleteMessage"]`), nil), nil)
		wantSkipped(t, mode, res, err)
	})
}

// resultOf returns res, or an untyped nil for a nil result, for a check that takes any result.
func resultOf[T any](res *T) any {
	if res == nil {
		return nil
	}
	return res
}
