// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package hotswap

import (
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The tests of upstream's code-build-projects-hotswap-deployments.test.ts, each in both modes.

// project is a stack whose resource CodeBuildProject has the type and properties, as JSON, and, unless empty, its aws:asset:path metadata; other is any other resources, as JSON members.
func project(resourceType, props, assetPath, other string) string {
	r := `"CodeBuildProject": {"Type": "` + resourceType + `", "Properties": {` + props + `}`
	if assetPath != "" {
		r += `, "Metadata": {"aws:asset:path": "` + assetPath + `"}`
	}
	r += `}`
	if other != "" {
		r = other + ", " + r
	}
	return `{"Resources": {` + r + `}}`
}

func TestCodeBuildProjectsUpstream(t *testing.T) {
	const cb = "AWS::CodeBuild::Project"
	runModes(t, "returns undefined when a new CodeBuild Project is added to the Stack", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"CodeBuildProject": {"Type": "AWS::CodeBuild::Project"}}}`, nil), nil)
		wantSkipped(t, mode, res, err)
		e.wantNoCall(t, "UpdateProject")
	})
	runModes(t, "calls the updateProject() API when it receives only a source difference in a CodeBuild project", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, project(cb, `"Source": {"BuildSpec": "current-spec", "Type": "NO_SOURCE"}, "Name": "my-project"`, "old-path", ""))
		res, err := e.try(t, mode, artifact(t, stackName, project(cb, `"Source": {"BuildSpec": "new-spec", "Type": "NO_SOURCE"}, "Name": "my-project"`, "new-path", ""), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateProject", `{"name": "my-project", "source": {"type": "NO_SOURCE", "buildspec": "new-spec"}}`)
	})
	runModes(t, "calls the updateProject() API when it receives only a source version difference in a CodeBuild project", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, project(cb, `"Source": {"BuildSpec": "current-spec", "Type": "NO_SOURCE"}, "Name": "my-project", "SourceVersion": "v1"`, "old-path", ""))
		res, err := e.try(t, mode, artifact(t, stackName, project(cb, `"Source": {"BuildSpec": "current-spec", "Type": "NO_SOURCE"}, "Name": "my-project", "SourceVersion": "v2"`, "new-path", ""), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateProject", `{"name": "my-project", "sourceVersion": "v2"}`)
	})
	runModes(t, "calls the updateProject() API when it receives only an environment difference in a CodeBuild project", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		environment := func(vars string) string {
			return `"Source": {"BuildSpec": "current-spec", "Type": "NO_SOURCE"}, "Name": "my-project", "Environment": {"ComputeType": "BUILD_GENERAL1_SMALL", "EnvironmentVariables": [` + vars + `], "Image": "aws/codebuild/standard:1.0", "ImagePullCredentialsType": "CODEBUILD", "PrivilegedMode": false, "Type": "LINUX_CONTAINER"}`
		}
		e.deployed(stackName, project(cb, environment(`{"Name": "SUPER_IMPORTANT_ENV_VAR", "Type": "PLAINTEXT", "Value": "super cool value"}, {"Name": "SECOND_IMPORTANT_ENV_VAR", "Type": "PLAINTEXT", "Value": "yet another super cool value"}`), "old-path", ""))
		res, err := e.try(t, mode, artifact(t, stackName, project(cb, environment(`{"Name": "SUPER_IMPORTANT_ENV_VAR", "Type": "PLAINTEXT", "Value": "changed value"}, {"Name": "NEW_IMPORTANT_ENV_VAR", "Type": "PLAINTEXT", "Value": "new value"}`), "new-path", ""), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateProject", `{"name": "my-project", "environment": {"computeType": "BUILD_GENERAL1_SMALL", "environmentVariables": [{"name": "SUPER_IMPORTANT_ENV_VAR", "type": "PLAINTEXT", "value": "changed value"}, {"name": "NEW_IMPORTANT_ENV_VAR", "type": "PLAINTEXT", "value": "new value"}], "image": "aws/codebuild/standard:1.0", "imagePullCredentialsType": "CODEBUILD", "privilegedMode": false, "type": "LINUX_CONTAINER"}}`)
	})
	runModes(t, "correctly evaluates the project's name when it references a different resource from the template", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		bucket := `"Bucket": {"Type": "AWS::S3::Bucket"}`
		name := `"Name": {"Fn::Join": ["-", [{"Ref": "Bucket"}, "project"]]}`
		e.deployed(stackName, project(cb, `"Source": {"BuildSpec": "current-spec", "Type": "NO_SOURCE"}, `+name, "old-path", bucket))
		e.resources(stackName, summary("Bucket", "AWS::S3::Bucket", "mybucket"))
		res, err := e.try(t, mode, artifact(t, stackName, project(cb, `"Source": {"BuildSpec": "new-spec", "Type": "NO_SOURCE"}, `+name, "old-path", bucket), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateProject", `{"name": "mybucket-project", "source": {"type": "NO_SOURCE", "buildspec": "new-spec"}}`)
	})
	runModes(t, "correctly falls back to taking the project's name from the current stack if it can't evaluate it in the template", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		template := func(spec, path string) string {
			return `{"Parameters": {"Param1": {"Type": "String"}, "AssetBucketParam": {"Type": "String"}}, "Resources": {"CodeBuildProject": {"Type": "AWS::CodeBuild::Project", "Properties": {"Source": {"BuildSpec": "` + spec + `", "Type": "NO_SOURCE"}, "Name": {"Ref": "Param1"}}, "Metadata": {"aws:asset:path": "` + path + `"}}}}`
		}
		e.deployed(stackName, template("current-spec", "old-path"))
		e.resources(stackName, summary("CodeBuildProject", cb, "my-project"))
		res, err := e.try(t, mode, artifact(t, stackName, template("new-spec", "new-path"), nil), map[string]string{"AssetBucketParam": "asset-bucket"})
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateProject", `{"name": "my-project", "source": {"type": "NO_SOURCE", "buildspec": "new-spec"}}`)
	})
	runModes(t, "will not perform a hotswap deployment if it cannot find a Ref target (outside the project's name)", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		template := func(sourceType, path string) string {
			return `{"Parameters": {"Param1": {"Type": "String"}}, "Resources": {"CodeBuildProject": {"Type": "AWS::CodeBuild::Project", "Properties": {"Source": {"BuildSpec": {"Fn::Sub": "${Param1}"}, "Type": "` + sourceType + `"}}, "Metadata": {"aws:asset:path": "` + path + `"}}}}`
		}
		e.deployed(stackName, template("NO_SOURCE", "old-path"))
		e.resources(stackName, summary("CodeBuildProject", cb, "my-project"))
		_, err := e.try(t, mode, artifact(t, stackName, template("CODEPIPELINE", "new-path"), nil), nil)
		wantErrorContaining(t, err, "Parameter or resource 'Param1' could not be found for evaluation")
	})
	runModes(t, "will not perform a hotswap deployment if it doesn't know how to handle a specific attribute (outside the project's name)", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		bucket := `"Bucket": {"Type": "AWS::S3::Bucket"}`
		e.deployed(stackName, project(cb, `"Source": {"BuildSpec": {"Fn::GetAtt": ["Bucket", "UnknownAttribute"]}, "Type": "NO_SOURCE"}`, "old-path", bucket))
		e.resources(stackName, summary("CodeBuildProject", cb, "my-project"), summary("Bucket", "AWS::S3::Bucket", "my-bucket"))
		e.cc.SetResource("AWS::S3::Bucket", "my-bucket", "{}")
		_, err := e.try(t, mode, artifact(t, stackName, project(cb, `"Source": {"BuildSpec": {"Fn::GetAtt": ["Bucket", "UnknownAttribute"]}, "Type": "S3"}`, "new-path", bucket), nil), nil)
		wantErrorContaining(t, err, "We don't support the 'UnknownAttribute' attribute of the 'AWS::S3::Bucket' resource. This is a CDK limitation. Please report it at https://github.com/aws/aws-cdk/issues/new/choose")
	})
	runModes(t, "calls the updateProject() API when it receives a difference in a CodeBuild project with no name", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, project(cb, `"Source": {"BuildSpec": "current-spec", "Type": "NO_SOURCE"}`, "current-path", ""))
		e.resources(stackName, summary("CodeBuildProject", cb, "mock-project-resource-id"))
		res, err := e.try(t, mode, artifact(t, stackName, project(cb, `"Source": {"BuildSpec": "new-spec", "Type": "NO_SOURCE"}`, "current-path", ""), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateProject", `{"name": "mock-project-resource-id", "source": {"type": "NO_SOURCE", "buildspec": "new-spec"}}`)
	})
	runModes(t, "does not call the updateProject() API when it receives a change that is not Source, SourceVersion, or Environment difference in a CodeBuild project", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, project(cb, `"Source": {"BuildSpec": "current-spec", "Type": "NO_SOURCE"}, "ConcurrentBuildLimit": 1`, "", ""))
		res, err := e.try(t, mode, artifact(t, stackName, project(cb, `"Source": {"BuildSpec": "current-spec", "Type": "NO_SOURCE"}, "ConcurrentBuildLimit": 2`, "", ""), nil), nil)
		wantSkipped(t, mode, res, err)
		e.wantNoCall(t, "UpdateProject")
	})
	runModes(t, "when it receives a change that is not Source, SourceVersion, or Environment difference in a CodeBuild project alongside a hotswappable change, it does not call the updateProject() API in CLASSIC mode, but it does in HOTSWAP_ONLY mode", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, project(cb, `"Source": {"BuildSpec": "current-spec", "Type": "NO_SOURCE"}, "ConcurrentBuildLimit": 1`, "", ""))
		e.resources(stackName, summary("CodeBuildProject", cb, "mock-project-resource-id"))
		res, err := e.try(t, mode, artifact(t, stackName, project(cb, `"Source": {"BuildSpec": "new-spec", "Type": "NO_SOURCE"}, "ConcurrentBuildLimit": 2`, "", ""), nil), nil)
		if mode == iohost.HotswapFallBack {
			wantResult(t, res, err, true, false)
			e.wantNoCall(t, "UpdateProject")
			return
		}
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateProject", `{"name": "mock-project-resource-id", "source": {"type": "NO_SOURCE", "buildspec": "new-spec"}}`)
	})
	runModes(t, "does not call the updateProject() API when a resource with type that is not AWS::CodeBuild::Project but has the same properties is changed", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, project("AWS::NotCodeBuild::NotAProject", `"Source": {"BuildSpec": "current-spec", "Type": "NO_SOURCE"}`, "old-path", ""))
		res, err := e.try(t, mode, artifact(t, stackName, project("AWS::NotCodeBuild::NotAProject", `"Source": {"BuildSpec": "new-spec", "Type": "NO_SOURCE"}`, "old-path", ""), nil), nil)
		wantSkipped(t, mode, res, err)
		e.wantNoCall(t, "UpdateProject")
	})
}
