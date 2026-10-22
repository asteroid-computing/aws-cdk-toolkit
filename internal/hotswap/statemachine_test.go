// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package hotswap

import (
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The tests of upstream's state-machine-hotswap-deployments.test.ts: Step Functions state machines are hotswapped through Cloud Control.

const (
	stateMachine    = "AWS::StepFunctions::StateMachine"
	stateMachineARN = "arn:swa:states:here:123456789012:stateMachine:my-machine"
)

// givenMachine sets up upstream's beforeEach: the state machine's registry schema and its live properties.
func givenMachine(e *env) {
	e.m.SetResourceSchema(stateMachine, `{"primaryIdentifier": ["/properties/Arn"]}`)
	e.cc.SetResource(stateMachine, stateMachineARN, `{"Arn": "arn:swa:states:here:123456789012:stateMachine:my-machine", "StateMachineName": "my-machine", "DefinitionString": "{ Prop: \"old-value\" }"}`)
}

func machine(definition, extra string) string {
	return `{"Resources": {"Machine": {"Type": "AWS::StepFunctions::StateMachine", "Properties": {"DefinitionString": ` + definition + extra + `}}}}`
}

func TestStateMachineUpstream(t *testing.T) {
	runModes(t, "returns undefined when a new StateMachine is added to the Stack", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		givenMachine(e)
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"Machine": {"Type": "AWS::StepFunctions::StateMachine"}}}`, nil), nil)
		wantSkipped(t, mode, res, err)
		e.wantNoUpdate(t)
	})
	runModes(t, "calls Cloud Control updateResource when it receives only a definitionString change", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		givenMachine(e)
		e.deployed(stackName, machine(`"{ Prop: \"old-value\" }"`, `, "StateMachineName": "my-machine"`))
		e.resources(stackName, summary("Machine", stateMachine, stateMachineARN))
		res, err := e.try(t, mode, artifact(t, stackName, machine(`"{ Prop: \"new-value\" }"`, `, "StateMachineName": "my-machine"`), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{stateMachine, stateMachineARN, patch(`{"op":"replace","path":"/DefinitionString","value":"{ Prop: \"new-value\" }"}`)})
	})
	runModes(t, "calls Cloud Control updateResource when it receives a definitionString change with Fn::Join", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		givenMachine(e)
		e.deployed(stackName, machine(`{"Fn::Join": ["\n", ["{", "  \"StartAt\" : \"SuccessState\"", "}"]]}`, `, "StateMachineName": "my-machine"`))
		e.resources(stackName, summary("Machine", stateMachine, stateMachineARN))
		res, err := e.try(t, mode, artifact(t, stackName, machine(`{"Fn::Join": ["\n", ["{", "  \"StartAt\": \"FailState\"", "}"]]}`, `, "StateMachineName": "my-machine"`), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{stateMachine, stateMachineARN, patch(`{"op":"replace","path":"/DefinitionString","value":"{\n  \"StartAt\": \"FailState\"\n}"}`)})
	})
	runModes(t, "calls Cloud Control updateResource when the state machine has no name", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		givenMachine(e)
		e.deployed(stackName, machine(`"{ \"Prop\" : \"old-value\" }"`, ""))
		e.resources(stackName, summary("Machine", stateMachine, stateMachineARN))
		res, err := e.try(t, mode, artifact(t, stackName, machine(`"{ \"Prop\" : \"new-value\" }"`, ""), nil), nil)
		wantResult(t, res, err, false, false)
		if len(e.updates(t)) != 1 {
			t.Errorf("UpdateResource requests = %+v, want one", e.updates(t))
		}
	})
	runModes(t, "hotswaps a non-DefinitionString property change via Cloud Control API (all properties are hotswappable via CCAPI)", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		givenMachine(e)
		e.deployed(stackName, machine(`"{ \"Prop\" : \"old-value\" }"`, `, "LoggingConfiguration": {"IncludeExecutionData": true}`))
		e.resources(stackName, summary("Machine", stateMachine, stateMachineARN))
		res, err := e.try(t, mode, artifact(t, stackName, machine(`"{ \"Prop\" : \"new-value\" }"`, `, "LoggingConfiguration": {"IncludeExecutionData": false}`), nil), nil)
		wantResult(t, res, err, false, false)
		if len(e.updates(t)) != 1 {
			t.Errorf("UpdateResource requests = %+v, want one", e.updates(t))
		}
	})
	runModes(t, "does not call Cloud Control when a resource with a non-StateMachine type is changed", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		givenMachine(e)
		e.deployed(stackName, `{"Resources": {"Machine": {"Type": "AWS::NotStepFunctions::NotStateMachine", "Properties": {"DefinitionString": "{ Prop: \"old-value\" }"}}}}`)
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"Machine": {"Type": "AWS::NotStepFunctions::NotStateMachine", "Properties": {"DefinitionString": "{ Prop: \"new-value\" }"}}}}`, nil), nil)
		wantSkipped(t, mode, res, err)
		e.wantNoUpdate(t)
	})
	runModes(t, "can correctly hotswap old style synth changes", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		givenMachine(e)
		const arn = "arn:swa:states:here:123456789012:stateMachine:machine-name"
		e.deployed(stackName, `{"Parameters": {"AssetParam1": {"Type": "String"}}, "Resources": {"Machine": {"Type": "AWS::StepFunctions::StateMachine", "Properties": {"DefinitionString": {"Ref": "AssetParam1"}, "StateMachineName": "machine-name"}}}}`)
		e.resources(stackName, summary("Machine", stateMachine, arn))
		// Upstream's template gives AssetParam2 the type String, the JavaScript function, which JSON can't hold; it writes as no type.
		res, err := e.try(t, mode, artifact(t, stackName, `{"Parameters": {"AssetParam2": {}}, "Resources": {"Machine": {"Type": "AWS::StepFunctions::StateMachine", "Properties": {"DefinitionString": {"Ref": "AssetParam2"}, "StateMachineName": "machine-name"}}}}`, nil), map[string]string{"AssetParam2": "asset-param-2"})
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{stateMachine, arn, patch(`{"op":"replace","path":"/DefinitionString","value":"asset-param-2"}`)})
	})
	runModes(t, "calls Cloud Control updateResource when definitionString uses Fn::GetAtt", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		givenMachine(e)
		e.deployed(stackName, `{"Resources": {"Func": {"Type": "AWS::Lambda::Function"}, "Machine": {"Type": "AWS::StepFunctions::StateMachine", "Properties": {"DefinitionString": {"Fn::Join": ["\n", ["{", "  \"StartAt\" : \"SuccessState\"", "}"]]}, "StateMachineName": "my-machine"}}}}`)
		e.resources(stackName, summary("Machine", stateMachine, stateMachineARN), summary("Func", "AWS::Lambda::Function", "my-func"))
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"Func": {"Type": "AWS::Lambda::Function"}, "Machine": {"Type": "AWS::StepFunctions::StateMachine", "Properties": {"DefinitionString": {"Fn::Join": ["", ["\"Resource\": ", {"Fn::GetAtt": ["Func", "Arn"]}]]}, "StateMachineName": "my-machine"}}}}`, nil), nil)
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{stateMachine, stateMachineARN, patch(`{"op":"replace","path":"/DefinitionString","value":"\"Resource\": arn:swa:lambda:here:123456789012:function:my-func"}`)})
	})
	runModes(t, "will not perform a hotswap deployment if it cannot find a Ref target", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		givenMachine(e)
		e.deployed(stackName, `{"Parameters": {"Param1": {"Type": "String"}}, "Resources": {"Machine": {"Type": "AWS::StepFunctions::StateMachine", "Properties": {"DefinitionString": {"Fn::Join": ["", ["{ Prop: \"old-value\" }, ", "{ \"Param\" : ", {"Fn::Sub": "${Param1}"}, " }"]]}}}}}`)
		e.resources(stackName, summary("Machine", stateMachine, stateMachineARN))
		res, err := e.try(t, mode, artifact(t, stackName, `{"Parameters": {"Param1": {"Type": "String"}}, "Resources": {"Machine": {"Type": "AWS::StepFunctions::StateMachine", "Properties": {"DefinitionString": {"Fn::Join": ["", ["{ Prop: \"new-value\" }, ", "{ \"Param\" : ", {"Fn::Sub": "${Param1}"}, " }"]]}}}}}`, nil), nil)
		wantSkipped(t, mode, res, err)
		e.wantNoUpdate(t)
	})
	runModes(t, "will not perform a hotswap deployment if it doesn't know how to handle a specific attribute", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		givenMachine(e)
		e.cc.SetResource("AWS::S3::Bucket", "my-bucket", `{"BucketName": "my-bucket"}`)
		e.deployed(stackName, `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket"}, "Machine": {"Type": "AWS::StepFunctions::StateMachine", "Properties": {"DefinitionString": {"Fn::Join": ["", ["{ Prop: \"old-value\" }, ", "{ \"S3Bucket\" : ", {"Fn::GetAtt": ["Bucket", "UnknownAttribute"]}, " }"]]}, "StateMachineName": "my-machine"}}}}`)
		e.resources(stackName, summary("Machine", stateMachine, stateMachineARN), summary("Bucket", "AWS::S3::Bucket", "my-bucket"))
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket"}, "Machine": {"Type": "AWS::StepFunctions::StateMachine", "Properties": {"DefinitionString": {"Fn::Join": ["", ["{ Prop: \"new-value\" }, ", "{ \"S3Bucket\" : ", {"Fn::GetAtt": ["Bucket", "UnknownAttribute"]}, " }"]]}, "StateMachineName": "my-machine"}}}}`, nil), nil)
		wantSkipped(t, mode, res, err)
		e.wantNoUpdate(t)
	})
	runModes(t, "knows how to handle attributes of the AWS::Events::EventBus resource", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		givenMachine(e)
		def := func(n string) string {
			return `{"Fn::Join": ["", ["{\"EventBus` + n + `Arn\":\"", {"Fn::GetAtt": ["EventBus", "Arn"]}, "\",\"EventBus` + n + `Name\":\"", {"Fn::GetAtt": ["EventBus", "Name"]}, "\",\"EventBus` + n + `Ref\":\"", {"Ref": "EventBus"}, "\"}"]]}`
		}
		bus := `"EventBus": {"Type": "AWS::Events::EventBus", "Properties": {"Name": "my-event-bus"}}`
		e.deployed(stackName, `{"Resources": {`+bus+`, "Machine": {"Type": "AWS::StepFunctions::StateMachine", "Properties": {"DefinitionString": `+def("1")+`, "StateMachineName": "my-machine"}}}}`)
		e.resources(stackName, summary("EventBus", "AWS::Events::EventBus", "my-event-bus"), summary("Machine", stateMachine, stateMachineARN))
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {`+bus+`, "Machine": {"Type": "AWS::StepFunctions::StateMachine", "Properties": {"DefinitionString": `+def("2")+`, "StateMachineName": "my-machine"}}}}`, nil), nil)
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{stateMachine, stateMachineARN, patch(`{"op":"replace","path":"/DefinitionString","value":"{\"EventBus2Arn\":\"arn:swa:events:here:123456789012:event-bus/my-event-bus\",\"EventBus2Name\":\"my-event-bus\",\"EventBus2Ref\":\"my-event-bus\"}"}`)})
	})
	runModes(t, "knows how to handle attributes of the AWS::DynamoDB::Table resource", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		givenMachine(e)
		table := `"Table": {"Type": "AWS::DynamoDB::Table", "Properties": {"KeySchema": [{"AttributeName": "name", "KeyType": "HASH"}], "AttributeDefinitions": [{"AttributeName": "name", "AttributeType": "S"}], "BillingMode": "PAY_PER_REQUEST"}}`
		e.deployed(stackName, `{"Resources": {`+table+`, "Machine": {"Type": "AWS::StepFunctions::StateMachine", "Properties": {"DefinitionString": "{}", "StateMachineName": "my-machine"}}}}`)
		e.resources(stackName, summary("Table", "AWS::DynamoDB::Table", "my-dynamodb-table"), summary("Machine", stateMachine, stateMachineARN))
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {`+table+`, "Machine": {"Type": "AWS::StepFunctions::StateMachine", "Properties": {"DefinitionString": {"Fn::Join": ["", ["{\"TableName\":\"", {"Ref": "Table"}, "\",\"TableArn\":\"", {"Fn::GetAtt": ["Table", "Arn"]}, "\"}"]]}, "StateMachineName": "my-machine"}}}}`, nil), nil)
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{stateMachine, stateMachineARN, patch(`{"op":"replace","path":"/DefinitionString","value":"{\"TableName\":\"my-dynamodb-table\",\"TableArn\":\"arn:swa:dynamodb:here:123456789012:table/my-dynamodb-table\"}"}`)})
	})
	runModes(t, "knows how to handle attributes of the AWS::KMS::Key resource", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		givenMachine(e)
		key := `"Key": {"Type": "AWS::KMS::Key", "Properties": {"Description": "magic-key"}}`
		e.deployed(stackName, `{"Resources": {`+key+`, "Machine": {"Type": "AWS::StepFunctions::StateMachine", "Properties": {"DefinitionString": "{}", "StateMachineName": "my-machine"}}}}`)
		e.resources(stackName, summary("Key", "AWS::KMS::Key", "a-key"), summary("Machine", stateMachine, stateMachineARN))
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {`+key+`, "Machine": {"Type": "AWS::StepFunctions::StateMachine", "Properties": {"DefinitionString": {"Fn::Join": ["", ["{\"KeyId\":\"", {"Ref": "Key"}, "\",\"KeyArn\":\"", {"Fn::GetAtt": ["Key", "Arn"]}, "\"}"]]}, "StateMachineName": "my-machine"}}}}`, nil), nil)
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{stateMachine, stateMachineARN, patch(`{"op":"replace","path":"/DefinitionString","value":"{\"KeyId\":\"a-key\",\"KeyArn\":\"arn:swa:kms:here:123456789012:key/a-key\"}"}`)})
	})
	runModes(t, "does not explode if the DependsOn changes", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		givenMachine(e)
		e.deployed(stackName, `{"Resources": {"Machine": {"Type": "AWS::StepFunctions::StateMachine", "Properties": {"DefinitionString": "{ Prop: \"old-value\" }", "StateMachineName": "my-machine"}, "DependsOn": ["abc"]}}}`)
		// Upstream's new template has DependsOn among its resources, a value without a type, which isn't a change.
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"Machine": {"Type": "AWS::StepFunctions::StateMachine", "Properties": {"DefinitionString": "{ Prop: \"old-value\" }", "StateMachineName": "my-machine"}}, "DependsOn": ["xyz"]}}`, nil), nil)
		wantResult(t, res, err, false, true)
		e.wantNoUpdate(t)
	})
}
