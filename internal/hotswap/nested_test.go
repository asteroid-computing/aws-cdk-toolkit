// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package hotswap

import (
	"slices"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The tests of upstream's nested-stacks-hotswap.test.ts, each in both modes.
// Upstream's change in each nested stack is to a Lambda function's code; here, but in the last test, it is to a state machine's definition, hotswapped through Cloud Control, with the same nesting, parameters and outputs, so that the tests are about nested stacks alone.
// The last, a version published in a nested stack, is upstream's as it is.

// nestedStack is a CDK-managed nested stack resource, whose template is at path in the assembly, with the template URL and, unless empty, the parameters, as JSON.
func nestedStack(path, url, params string) string {
	p := `"TemplateURL": "` + url + `"`
	if params != "" {
		p += `, "Parameters": ` + params
	}
	return `{"Type": "AWS::CloudFormation::Stack", "Properties": {` + p + `}, "Metadata": {"aws:asset:path": "` + path + `"}}`
}

// machineResource is a state machine with the definition, as JSON.
func machineResource(definition string) string {
	return `{"Type": "AWS::StepFunctions::StateMachine", "Properties": {"DefinitionString": ` + definition + `}}`
}

// nestedARN is the ARN of the nested stack named name, as upstream's tests give it.
func nestedARN(name string) string {
	return "arn:aws:cloudformation:bermuda-triangle-1337:123456789012:stack/" + name + "/abcd"
}

// wantUpdates checks that the UpdateResource requests sent were want, in any order, since operations run at once.
func (e *env) wantUpdates(t *testing.T, want ...update) {
	t.Helper()
	got := e.updates(t)
	if len(got) != len(want) {
		t.Fatalf("UpdateResource requests = %+v, want %+v", got, want)
	}
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("UpdateResource requests = %+v, want one %+v", got, w)
		}
	}
}

// definition is the patch replacing a state machine's definition with value.
func definition(value string) string {
	return patch(`{"op":"replace","path":"/DefinitionString","value":"` + value + `"}`)
}

func TestNestedStacksUpstream(t *testing.T) {
	runModes(t, "can hotswap a state machine in a 1-level nested stack", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed("LambdaRoot", `{"Resources": {"NestedStack": `+nestedStack("one-machine-stack.nested.template.json", "https://www.amazoff.com", "")+`}}`)
		e.deployed("NestedStack", `{"Resources": {"Machine": `+machineResource(`"current"`)+`}}`)
		e.resources("LambdaRoot", summary("NestedStack", "AWS::CloudFormation::Stack", nestedARN("NestedStack")))
		e.resources("NestedStack", summary("Machine", stateMachine, "my-machine"))
		root := artifact(t, "LambdaRoot", `{"Resources": {"NestedStack": `+nestedStack("one-machine-stack.nested.template.json", "https://www.amazon.com", "")+`}}`, map[string]string{
			"one-machine-stack.nested.template.json": `{"Resources": {"Machine": ` + machineResource(`"new"`) + `}}`,
		})
		res, err := e.try(t, mode, root, nil)
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{stateMachine, "my-machine", definition("new")})
	})
	runModes(t, "hotswappable changes do not override hotswappable changes in their ancestors", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed("TwoLevelLambdaRoot", `{"Resources": {"ChildStack": `+nestedStack("one-machine-one-stack-stack.nested.template.json", "https://www.amazoff.com", "")+`}}`)
		e.deployed("ChildStack", `{"Resources": {"Machine": `+machineResource(`"current"`)+`, "GrandChildStack": `+nestedStack("one-machine-stack.nested.template.json", "https://www.amazoff.com", "")+`}}`)
		e.deployed("GrandChildStack", `{"Resources": {"Machine": `+machineResource(`"current"`)+`}}`)
		e.resources("TwoLevelLambdaRoot", summary("ChildStack", "AWS::CloudFormation::Stack", nestedARN("ChildStack")))
		e.resources("ChildStack", summary("GrandChildStack", "AWS::CloudFormation::Stack", nestedARN("GrandChildStack")), summary("Machine", stateMachine, "child-machine"))
		e.resources("GrandChildStack", summary("Machine", stateMachine, "my-machine"))
		root := artifact(t, "TwoLevelLambdaRoot", `{"Resources": {"ChildStack": `+nestedStack("one-machine-one-stack-stack.nested.template.json", "https://www.amazon.com", "")+`}}`, map[string]string{
			"one-machine-one-stack-stack.nested.template.json": `{"Resources": {"Machine": ` + machineResource(`"new-child"`) + `, "GrandChildStack": ` + nestedStack("one-machine-stack.nested.template.json", "https://www.amazon.com", "") + `}}`,
			"one-machine-stack.nested.template.json":           `{"Resources": {"Machine": ` + machineResource(`"new"`) + `}}`,
		})
		res, err := e.try(t, mode, root, nil)
		wantResult(t, res, err, false, false)
		e.wantUpdates(t, update{stateMachine, "child-machine", definition("new-child")}, update{stateMachine, "my-machine", definition("new")})
	})
	runModes(t, "hotswappable changes in nested stacks do not override hotswappable changes in their parent stack", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed("SiblingLambdaRoot", `{"Resources": {"NestedStack": `+nestedStack("one-machine-stack.nested.template.json", "https://www.magic-url.com", "")+`, "Machine": `+machineResource(`"current"`)+`}}`)
		e.deployed("NestedStack", `{"Resources": {"Machine": `+machineResource(`"current"`)+`}}`)
		e.resources("SiblingLambdaRoot", summary("NestedStack", "AWS::CloudFormation::Stack", nestedARN("NestedStack")), summary("Machine", stateMachine, "root-machine"))
		e.resources("NestedStack", summary("Machine", stateMachine, "my-machine"))
		root := artifact(t, "SiblingLambdaRoot", `{"Resources": {"NestedStack": `+nestedStack("one-machine-stack.nested.template.json", "https://www.amazon.com", "")+`, "Machine": `+machineResource(`"new-root"`)+`}}`, map[string]string{
			"one-machine-stack.nested.template.json": `{"Resources": {"Machine": ` + machineResource(`"new"`) + `}}`,
		})
		res, err := e.try(t, mode, root, nil)
		wantResult(t, res, err, false, false)
		e.wantUpdates(t, update{stateMachine, "root-machine", definition("new-root")}, update{stateMachine, "my-machine", definition("new")})
	})
	runModes(t, "non-hotswappable changes in nested stacks result in a full deployment, even if their parent contains a hotswappable change in CLASSIC mode, but perform a hotswap deployment in HOTSWAP_ONLY", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed("NonHotswappableRoot", `{"Resources": {"NestedStack": `+nestedStack("one-topic-stack.nested.template.json", "https://www.magic-url.com", "")+`, "Machine": `+machineResource(`"current"`)+`}}`)
		e.deployed("NestedStack", `{"Resources": {"Topic": {"Type": "AWS::SNS::Topic", "Properties": {"DisplayName": "current"}}}}`)
		e.resources("NonHotswappableRoot", summary("NestedStack", "AWS::CloudFormation::Stack", nestedARN("NestedStack")), summary("Machine", stateMachine, "root-machine"))
		root := artifact(t, "NonHotswappableRoot", `{"Resources": {"NestedStack": `+nestedStack("one-topic-stack.nested.template.json", "https://www.amazon.com", "")+`, "Machine": `+machineResource(`"new-root"`)+`}}`, map[string]string{
			"one-topic-stack.nested.template.json": `{"Resources": {"Topic": {"Type": "AWS::SNS::Topic", "Properties": {"DisplayName": "new"}}}}`,
		})
		res, err := e.try(t, mode, root, nil)
		if mode == iohost.HotswapFallBack {
			wantResult(t, res, err, true, false)
			e.wantNoUpdate(t)
			return
		}
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{stateMachine, "root-machine", definition("new-root")})
	})
	runModes(t, "deleting a nested stack results in a full deployment in CLASSIC mode, even if their parent contains a hotswappable change, but results in a hotswap deployment in HOTSWAP_ONLY mode", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed("NestedStackDeletionRoot", `{"Resources": {"NestedStack": `+nestedStack("one-machine-stack.nested.template.json", "https://www.magic-url.com", "")+`, "Machine": `+machineResource(`"current"`)+`}}`)
		e.deployed("NestedStack", `{"Resources": {"Machine": `+machineResource(`"current"`)+`}}`)
		e.resources("NestedStackDeletionRoot", summary("NestedStack", "AWS::CloudFormation::Stack", nestedARN("NestedStack")), summary("Machine", stateMachine, "root-machine"))
		root := artifact(t, "NestedStackDeletionRoot", `{"Resources": {"Machine": `+machineResource(`"new-root"`)+`}}`, nil)
		res, err := e.try(t, mode, root, nil)
		if mode == iohost.HotswapFallBack {
			wantResult(t, res, err, true, false)
			e.wantNoUpdate(t)
			return
		}
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{stateMachine, "root-machine", definition("new-root")})
	})
	runModes(t, "creating a nested stack results in a full deployment in CLASSIC mode, even if their parent contains a hotswappable change, but results in a hotswap deployment in HOTSWAP_ONLY mode", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed("NestedStackCreationRoot", `{"Resources": {"Machine": `+machineResource(`"current"`)+`}}`)
		e.resources("NestedStackCreationRoot", summary("Machine", stateMachine, "root-machine"))
		root := artifact(t, "NestedStackCreationRoot", `{"Resources": {"Machine": `+machineResource(`"new-root"`)+`, "NestedStack": `+nestedStack("one-machine-stack.nested.template.json", "https://www.amazon.com", "")+`}}`, map[string]string{
			"one-machine-stack.nested.template.json": `{"Resources": {"Machine": ` + machineResource(`"new"`) + `}}`,
		})
		res, err := e.try(t, mode, root, nil)
		if mode == iohost.HotswapFallBack {
			wantResult(t, res, err, true, false)
			e.wantNoUpdate(t)
			return
		}
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{stateMachine, "root-machine", definition("new-root")})
	})
	runModes(t, "attempting to hotswap a newly created nested stack with the same logical ID as a resource with a different type results in a full deployment in CLASSIC mode and a hotswap deployment in HOTSWAP_ONLY mode", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed("NestedStackTypeChangeRoot", `{"Resources": {"Machine": `+machineResource(`"current"`)+`, "FutureNestedStack": `+machineResource(`"spooky"`)+`}}`)
		e.resources("NestedStackTypeChangeRoot", summary("Machine", stateMachine, "root-machine"))
		root := artifact(t, "NestedStackTypeChangeRoot", `{"Resources": {"Machine": `+machineResource(`"new-root"`)+`, "FutureNestedStack": `+nestedStack("one-machine-stack.nested.template.json", "https://www.amazon.com", "")+`}}`, map[string]string{
			"one-machine-stack.nested.template.json": `{"Resources": {"Machine": ` + machineResource(`"new"`) + `}}`,
		})
		res, err := e.try(t, mode, root, nil)
		if mode == iohost.HotswapFallBack {
			wantResult(t, res, err, true, false)
			e.wantNoUpdate(t)
			return
		}
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{stateMachine, "root-machine", definition("new-root")})
	})
	runModes(t, "changing a nested stack without asset metadata results in a full deployment in CLASSIC mode, but results in a hotswap deployment in HOTSWAP_ONLY mode", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		template := func(definition, url string) string {
			return `{"Resources": {"Machine": ` + machineResource(definition) + `, "NestedStack": {"Type": "AWS::CloudFormation::Stack", "Properties": {"TemplateURL": "` + url + `"}}}}`
		}
		e.deployed("NestedStackNoMetadataRoot", template(`"current"`, "https://www.amazoff.com"))
		e.resources("NestedStackNoMetadataRoot", summary("Machine", stateMachine, "root-machine"))
		res, err := e.try(t, mode, artifact(t, "NestedStackNoMetadataRoot", template(`"new-root"`, "https://www.amazon.com"), nil), nil)
		if !slices.ContainsFunc(e.rec.Messages(), func(m iohost.Message) bool {
			return strings.Contains(m.Text, "nested stacks without 'aws:asset:path' metadata cannot be hotswapped")
		}) {
			t.Errorf("messages = %+v, want the nested stack's rejection", e.rec.Messages())
		}
		if mode == iohost.HotswapFallBack {
			wantResult(t, res, err, true, false)
			e.wantNoUpdate(t)
			return
		}
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{stateMachine, "root-machine", definition("new-root")})
	})
	runModes(t, "multi-sibling + 3-layer nested stack structure is hotswappable", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		const child = "one-unnamed-machine-two-stacks-stack.nested.template.json"
		const grandchild = "one-unnamed-machine-stack.nested.template.json"
		e.deployed("MultiLayerRoot", `{"Resources": {"ChildStack": `+nestedStack(child, "https://www.magic-url.com", "")+`, "Machine": `+machineResource(`"current"`)+`}}`)
		e.deployed("ChildStack", `{"Resources": {"GrandChildStackA": `+nestedStack(grandchild, "https://www.magic-url.com", "")+`, "GrandChildStackB": `+nestedStack(grandchild, "https://www.magic-url.com", "")+`, "Machine": `+machineResource(`"current"`)+`}}`)
		e.deployed("GrandChildStackA", `{"Resources": {"Machine": `+machineResource(`"current"`)+`}}`)
		e.deployed("GrandChildStackB", `{"Resources": {"Machine": `+machineResource(`"current"`)+`}}`)
		e.resources("MultiLayerRoot", summary("ChildStack", "AWS::CloudFormation::Stack", nestedARN("ChildStack")), summary("Machine", stateMachine, "root-machine"))
		e.resources("ChildStack", summary("GrandChildStackA", "AWS::CloudFormation::Stack", nestedARN("GrandChildStackA")), summary("GrandChildStackB", "AWS::CloudFormation::Stack", nestedARN("GrandChildStackB")), summary("Machine", stateMachine, "child-machine"))
		e.resources("GrandChildStackA", summary("Machine", stateMachine, "grandchild-A-machine"))
		e.resources("GrandChildStackB", summary("Machine", stateMachine, "grandchild-B-machine"))
		root := artifact(t, "MultiLayerRoot", `{"Resources": {"ChildStack": `+nestedStack(child, "https://www.amazon.com", "")+`, "Machine": `+machineResource(`"new"`)+`}}`, map[string]string{
			child:      `{"Resources": {"GrandChildStackA": ` + nestedStack(grandchild, "https://www.amazon.com", "") + `, "GrandChildStackB": ` + nestedStack(grandchild, "https://www.amazon.com", "") + `, "Machine": ` + machineResource(`"new"`) + `}}`,
			grandchild: `{"Resources": {"Machine": ` + machineResource(`"new"`) + `}}`,
		})
		res, err := e.try(t, mode, root, nil)
		wantResult(t, res, err, false, false)
		e.wantUpdates(t,
			update{stateMachine, "root-machine", definition("new")},
			update{stateMachine, "child-machine", definition("new")},
			update{stateMachine, "grandchild-A-machine", definition("new")},
			update{stateMachine, "grandchild-B-machine", definition("new")},
		)
	})

	// The nested state machine's definition joins the parameters its parent passes it.
	const withParameters = `{"Parameters": {"referencetoS3BucketParam": {"Type": "String"}, "referencetoS3KeyParam": {"Type": "String"}}, "Resources": {"Machine": {"Type": "AWS::StepFunctions::StateMachine", "Properties": {"DefinitionString": {"Fn::Join": ["/", [{"Ref": "referencetoS3BucketParam"}, {"Ref": "referencetoS3KeyParam"}]]}}}}}`
	runModes(t, "can hotswap a state machine in a 1-level nested stack with asset parameters", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		params := `{"referencetoS3BucketParam": {"Ref": "S3BucketParam"}, "referencetoS3KeyParam": {"Ref": "S3KeyParam"}}`
		e.deployed("LambdaRoot", `{"Resources": {"NestedStack": `+nestedStack("one-machine-stack-with-asset-parameters.nested.template.json", "https://www.magic-url.com", params)+`}, "Parameters": {"S3BucketParam": {"Type": "String"}, "S3KeyParam": {"Type": "String"}}}`)
		e.deployed("NestedStack", `{"Resources": {"Machine": `+machineResource(`"current-bucket/current-key"`)+`}}`)
		e.resources("LambdaRoot", summary("NestedStack", "AWS::CloudFormation::Stack", nestedARN("NestedStack")))
		e.resources("NestedStack", summary("Machine", stateMachine, "my-machine"))
		root := artifact(t, "LambdaRoot", `{"Resources": {"NestedStack": `+nestedStack("one-machine-stack-with-asset-parameters.nested.template.json", "https://www.amazon.com", params)+`}, "Parameters": {"S3BucketParam": {"Type": "String"}, "S3KeyParam": {"Type": "String"}}}`, map[string]string{
			"one-machine-stack-with-asset-parameters.nested.template.json": withParameters,
		})
		res, err := e.try(t, mode, root, map[string]string{"S3BucketParam": "bucket-param-value", "S3KeyParam": "key-param-value"})
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{stateMachine, "my-machine", definition("bucket-param-value/key-param-value")})
	})
	runModes(t, "can hotswap a state machine in a 2-level nested stack with dependency on an output of 2nd level sibling stack", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		// RootStack passes its S3BucketParam to FirstLevelNestedStack, which passes it, and the output of NestedSiblingStack, to NestedLambdaStack.
		const first = "one-stack-with-two-nested-stacks-stack.template.json"
		const machineStack = "one-machine-stack-with-dependency-on-sibling-stack-output.nested.template.json"
		const outputStack = "one-output-stack.nested.template.json"
		rootTemplate := func(url string) string {
			return `{"Resources": {"FirstLevelNestedStack": ` + nestedStack(first, url, `{"S3BucketParam": {"Ref": "S3BucketParam"}}`) + `}, "Parameters": {"S3BucketParam": {"Type": "String"}}}`
		}
		firstTemplate := func(url string) string {
			return `{"Resources": {"NestedLambdaStack": ` + nestedStack(machineStack, url, `{"referenceToS3BucketParam": {"Ref": "S3BucketParam"}, "referenceToS3StackKeyOutput": {"Fn::GetAtt": ["NestedSiblingStack", "Outputs.NestedOutput"]}}`) + `, "NestedSiblingStack": ` + nestedStack(outputStack, url, "") + `}, "Parameters": {"S3BucketParam": {"Type": "String"}}}`
		}
		const outputs = `{"Outputs": {"NestedOutput": {"Value": "s3-key-value-from-output"}}}`
		e.deployed("RootStack", rootTemplate("https://www.magic-url.com"))
		e.deployed("FirstLevelNestedStack", firstTemplate("https://www.magic-url.com"))
		e.deployed("NestedLambdaStack", `{"Resources": {"Machine": `+machineResource(`"current-bucket/current-key"`)+`}}`)
		e.deployed("NestedSiblingStack", outputs)
		e.resources("RootStack", summary("FirstLevelNestedStack", "AWS::CloudFormation::Stack", nestedARN("FirstLevelNestedStack")))
		e.resources("FirstLevelNestedStack", summary("NestedLambdaStack", "AWS::CloudFormation::Stack", nestedARN("NestedLambdaStack")), summary("NestedSiblingStack", "AWS::CloudFormation::Stack", nestedARN("NestedSiblingStack")))
		e.resources("NestedLambdaStack", summary("Machine", stateMachine, "nested-machine"))
		e.resources("NestedSiblingStack")
		root := artifact(t, "RootStack", rootTemplate("https://www.amazon.com"), map[string]string{
			first:        firstTemplate("https://www.amazon.com"),
			machineStack: `{"Parameters": {"referenceToS3BucketParam": {"Type": "String"}, "referenceToS3StackKeyOutput": {"Type": "String"}}, "Resources": {"Machine": {"Type": "AWS::StepFunctions::StateMachine", "Properties": {"DefinitionString": {"Fn::Join": ["/", [{"Ref": "referenceToS3BucketParam"}, {"Ref": "referenceToS3StackKeyOutput"}]]}}}}}`,
			outputStack:  outputs,
		})
		res, err := e.try(t, mode, root, map[string]string{"S3BucketParam": "new-bucket"})
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{stateMachine, "nested-machine", definition("new-bucket/s3-key-value-from-output")})
	})
	runModes(t, "can hotswap a state machine in a 1-level nested stack and read default parameters value if not provided", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		params := `{"referencetoS3BucketParam": {"Ref": "S3BucketParam"}, "referencetoS3KeyParam": {"Ref": "S3KeyParam"}}`
		declared := `"Parameters": {"S3BucketParam": {"Type": "String", "Default": "default-s3-bucket"}, "S3KeyParam": {"Type": "String", "Default": "default-s3-key"}}`
		e.deployed("LambdaRoot", `{"Resources": {"NestedStack": `+nestedStack("one-machine-stack-with-asset-parameters.nested.template.json", "https://www.magic-url.com", params)+`}, `+declared+`}`)
		e.deployed("NestedStack", `{"Resources": {"Machine": `+machineResource(`"current-bucket/current-key"`)+`}}`)
		e.resources("LambdaRoot", summary("NestedStack", "AWS::CloudFormation::Stack", nestedARN("NestedStack")))
		e.resources("NestedStack", summary("Machine", stateMachine, "my-machine"))
		root := artifact(t, "LambdaRoot", `{"Resources": {"NestedStack": `+nestedStack("one-machine-stack-with-asset-parameters.nested.template.json", "https://www.amazon.com", params)+`}, `+declared+`}`, map[string]string{
			"one-machine-stack-with-asset-parameters.nested.template.json": withParameters,
		})
		res, err := e.try(t, mode, root, nil)
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{stateMachine, "my-machine", definition("default-s3-bucket/default-s3-key")})
	})
	runModes(t, "can hotswap a state machine in a 2-level nested stack with asset parameters", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		const childPath = "one-machine-one-stack-stack-with-asset-parameters.nested.template.json"
		const grandchildPath = "one-machine-stack-with-asset-parameters.nested.template.json"
		rootParams := `{"referencetoGrandChildS3BucketParam": {"Ref": "GrandChildS3BucketParam"}, "referencetoGrandChildS3KeyParam": {"Ref": "GrandChildS3KeyParam"}, "referencetoChildS3BucketParam": {"Ref": "ChildS3BucketParam"}, "referencetoChildS3KeyParam": {"Ref": "ChildS3KeyParam"}}`
		declared := `"Parameters": {"GrandChildS3BucketParam": {"Type": "String"}, "GrandChildS3KeyParam": {"Type": "String"}, "ChildS3BucketParam": {"Type": "String"}, "ChildS3KeyParam": {"Type": "String"}}`
		e.deployed("LambdaRoot", `{"Resources": {"ChildStack": `+nestedStack(childPath, "https://www.magic-url.com", rootParams)+`}, `+declared+`}`)
		e.deployed("ChildStack", `{"Resources": {"Machine": `+machineResource(`"current-bucket/current-key"`)+`, "GrandChildStack": `+nestedStack(grandchildPath, "https://www.magic-url.com", "")+`}}`)
		e.deployed("GrandChildStack", `{"Resources": {"Machine": `+machineResource(`"current-bucket/current-key"`)+`}}`)
		e.resources("LambdaRoot", summary("ChildStack", "AWS::CloudFormation::Stack", nestedARN("ChildStack")))
		e.resources("ChildStack", summary("GrandChildStack", "AWS::CloudFormation::Stack", nestedARN("GrandChildStack")), summary("Machine", stateMachine, "child-machine"))
		e.resources("GrandChildStack", summary("Machine", stateMachine, "grandchild-machine"))
		root := artifact(t, "LambdaRoot", `{"Resources": {"ChildStack": `+nestedStack(childPath, "https://www.amazon.com", rootParams)+`}, `+declared+`}`, map[string]string{
			childPath:      `{"Parameters": {"referencetoGrandChildS3BucketParam": {"Type": "String"}, "referencetoGrandChildS3KeyParam": {"Type": "String"}, "referencetoChildS3BucketParam": {"Type": "String"}, "referencetoChildS3KeyParam": {"Type": "String"}}, "Resources": {"Machine": {"Type": "AWS::StepFunctions::StateMachine", "Properties": {"DefinitionString": {"Fn::Join": ["/", [{"Ref": "referencetoChildS3BucketParam"}, {"Ref": "referencetoChildS3KeyParam"}]]}}}, "GrandChildStack": ` + nestedStack(grandchildPath, "https://www.amazon.com", `{"referencetoS3BucketParam": {"Ref": "referencetoGrandChildS3BucketParam"}, "referencetoS3KeyParam": {"Ref": "referencetoGrandChildS3KeyParam"}}`) + `}}`,
			grandchildPath: withParameters,
		})
		res, err := e.try(t, mode, root, map[string]string{"GrandChildS3BucketParam": "child-bucket-param-value", "GrandChildS3KeyParam": "child-key-param-value", "ChildS3BucketParam": "bucket-param-value", "ChildS3KeyParam": "key-param-value"})
		wantResult(t, res, err, false, false)
		e.wantUpdates(t, update{stateMachine, "child-machine", definition("bucket-param-value/key-param-value")}, update{stateMachine, "grandchild-machine", definition("child-bucket-param-value/child-key-param-value")})
	})
	runModes(t, "looking up objects in nested stacks works", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed("LambdaRoot", `{"Resources": {"NestedStack": `+nestedStack("one-lambda-version-stack.nested.template.json", "https://www.amazoff.com", "")+`}}`)
		e.deployed("NestedStack", `{"Resources": {"Func": {"Type": "AWS::Lambda::Function", "Properties": {"Code": {"S3Bucket": "current-bucket", "S3Key": "current-key"}, "FunctionName": "my-function"}}, "Version": {"Type": "AWS::Lambda::Version", "Properties": {"FunctionName": {"Ref": "Func"}}}}}`)
		e.resources("LambdaRoot", summary("NestedStack", "AWS::CloudFormation::Stack", nestedARN("NestedStack")))
		root := artifact(t, "LambdaRoot", `{"Resources": {"NestedStack": `+nestedStack("one-lambda-version-stack.nested.template.json", "https://www.amazon.com", "")+`}}`, map[string]string{
			"one-lambda-version-stack.nested.template.json": `{"Resources": {"Func": {"Type": "AWS::Lambda::Function", "Properties": {"Code": {"S3Bucket": "current-bucket", "S3Key": "new-key"}, "FunctionName": "my-function"}}, "Version": {"Type": "AWS::Lambda::Version", "Properties": {"FunctionName": {"Ref": "Func"}}}}}`,
		})
		res, err := e.try(t, mode, root, nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "PublishVersion", `{"FunctionName": "my-function"}`)
	})
}
