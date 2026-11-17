// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package hotswap

import (
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The tests of upstream's cloud-control-hotswap-deployments.test.ts, its describe.each over the two modes kept as runs of each mode.

const restAPI = "AWS::ApiGateway::RestApi"

func TestCloudControlUpstream(t *testing.T) {
	runModes(t, "returns undefined when a new CCAPI resource is added to the Stack", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"MyApi": {"Type": "AWS::ApiGateway::RestApi"}}}`, nil), nil)
		wantSkipped(t, mode, res, err)
		e.wantNoUpdate(t)
	})
	runModes(t, "calls Cloud Control updateResource when a property changes", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, `{"Resources": {"MyApi": {"Type": "AWS::ApiGateway::RestApi", "Properties": {"Id": "res-123", "Description": "old description"}}}}`)
		e.resources(stackName, summary("MyApi", restAPI, "res-123"))
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"MyApi": {"Type": "AWS::ApiGateway::RestApi", "Properties": {"Id": "res-123", "Description": "new description"}}}}`, nil), nil)
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{restAPI, "res-123", patch(`{"op":"replace","path":"/Description","value":"new description"}`)})
	})
	runModes(t, `uses "add" op for properties not present in the current resource`, func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, `{"Resources": {"MyApi": {"Type": "AWS::ApiGateway::RestApi", "Properties": {"Id": "res-123", "Name": "my-api"}}}}`)
		e.resources(stackName, summary("MyApi", restAPI, "res-123"))
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"MyApi": {"Type": "AWS::ApiGateway::RestApi", "Properties": {"Id": "res-123", "Name": "my-api", "Description": "brand new"}}}}`, nil), nil)
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{restAPI, "res-123", patch(`{"op":"add","path":"/Description","value":"brand new"}`)})
	})
	runModes(t, "skips updateResource when property values are already the same", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		const template = `{"Resources": {"MyApi": {"Type": "AWS::ApiGateway::RestApi", "Properties": {"Id": "res-123", "Description": "old"}}}}`
		e.deployed(stackName, template)
		e.resources(stackName, summary("MyApi", restAPI, "res-123"))
		res, err := e.try(t, mode, artifact(t, stackName, template, nil), nil)
		wantResult(t, res, err, false, true)
		e.wantNoUpdate(t)
	})
	runModes(t, "resolves compound primary identifiers joined with |", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.m.SetResourceSchema("AWS::ApiGatewayV2::Integration", `{"primaryIdentifier": ["/properties/ApiId", "/properties/IntegrationId"]}`)
		e.deployed(stackName, `{"Resources": {"MyIntegration": {"Type": "AWS::ApiGatewayV2::Integration", "Properties": {"ApiId": "api-123", "IntegrationId": "integ-456", "TimeoutInMillis": 29000}}}}`)
		e.resources(stackName, summary("MyIntegration", "AWS::ApiGatewayV2::Integration", "integ-456"))
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"MyIntegration": {"Type": "AWS::ApiGatewayV2::Integration", "Properties": {"ApiId": "api-123", "IntegrationId": "integ-456", "TimeoutInMillis": 15000}}}}`, nil), nil)
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{"AWS::ApiGatewayV2::Integration", "api-123|integ-456", patch(`{"op":"replace","path":"/TimeoutInMillis","value":15000}`)})
	})
	runModes(t, "resolves compound identifier when one property is read-only and absent from template", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, `{"Resources": {"MyIntegration": {"Type": "AWS::ApiGatewayV2::Integration", "Properties": {"ApiId": "api-123", "IntegrationType": "AWS_PROXY", "TimeoutInMillis": 29000}}}}`)
		e.resources(stackName, summary("MyIntegration", "AWS::ApiGatewayV2::Integration", "integ-456"))
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"MyIntegration": {"Type": "AWS::ApiGatewayV2::Integration", "Properties": {"ApiId": "api-123", "IntegrationType": "AWS_PROXY", "TimeoutInMillis": 15000}}}}`, nil), nil)
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{"AWS::ApiGatewayV2::Integration", "api-123|integ-456", patch(`{"op":"replace","path":"/TimeoutInMillis","value":15000}`)})
	})
	runModes(t, "falls back to CFN physical resource ID when schema has no primaryIdentifier", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.m.SetResourceSchema("AWS::Events::Rule", `{}`)
		e.deployed(stackName, `{"Resources": {"MyRule": {"Type": "AWS::Events::Rule", "Properties": {"Description": "old"}}}}`)
		e.resources(stackName, summary("MyRule", "AWS::Events::Rule", "my-rule-physical-id"))
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"MyRule": {"Type": "AWS::Events::Rule", "Properties": {"Description": "new"}}}}`, nil), nil)
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{"AWS::Events::Rule", "my-rule-physical-id", patch(`{"op":"replace","path":"/Description","value":"new"}`)})
	})
	runModes(t, "returns non-hotswappable when physical name cannot be determined", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, `{"Resources": {"MyApi": {"Type": "AWS::ApiGateway::RestApi", "Properties": {"Description": "old"}}}}`)
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"MyApi": {"Type": "AWS::ApiGateway::RestApi", "Properties": {"Description": "new"}}}}`, nil), nil)
		wantSkipped(t, mode, res, err)
		e.wantNoUpdate(t)
	})
	runModes(t, "classifies a create-only property change as non-hotswappable", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.m.SetResourceSchema("AWS::SQS::Queue", `{"primaryIdentifier": ["/properties/QueueName"], "createOnlyProperties": ["/properties/QueueName", "/properties/FifoQueue"]}`)
		e.deployed(stackName, `{"Resources": {"MyQueue": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": "sqs-co-repro-v1", "VisibilityTimeout": 30}}}}`)
		e.resources(stackName, summary("MyQueue", "AWS::SQS::Queue", "https://sqs.us-east-1.amazonaws.com/123456789012/sqs-co-repro-v1"))
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"MyQueue": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": "sqs-co-repro-v2", "VisibilityTimeout": 30}}}}`, nil), nil)
		wantSkipped(t, mode, res, err)
		e.wantNoUpdate(t)
	})
	runModes(t, "hotswaps only the mutable properties when a change mixes create-only and mutable ones", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.m.SetResourceSchema("AWS::SQS::Queue", `{"primaryIdentifier": ["/properties/QueueName"], "createOnlyProperties": ["/properties/QueueName", "/properties/FifoQueue"]}`)
		e.deployed(stackName, `{"Resources": {"MyQueue": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": "sqs-co-repro-v1", "VisibilityTimeout": 30}}}}`)
		const url = "https://sqs.us-east-1.amazonaws.com/123456789012/sqs-co-repro-v1"
		e.resources(stackName, summary("MyQueue", "AWS::SQS::Queue", url))
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"MyQueue": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": "sqs-co-repro-v2", "VisibilityTimeout": 90}}}}`, nil), nil)
		if mode == iohost.HotswapFallBack {
			wantResult(t, res, err, true, false)
			e.wantNoUpdate(t)
			return
		}
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{"AWS::SQS::Queue", url, patch(`{"op":"replace","path":"/VisibilityTimeout","value":90}`)})
	})
	runModes(t, "returns non-hotswappable when a property references an unresolvable parameter", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		// The templates are the same, so there are no changes, and both modes return a no-op.
		const template = `{"Parameters": {"Param1": {"Type": "String"}}, "Resources": {"MyApi": {"Type": "AWS::ApiGateway::RestApi", "Properties": {"Id": "res-123", "Description": {"Ref": "Param1"}}}}}`
		e.deployed(stackName, template)
		e.resources(stackName, summary("MyApi", restAPI, "res-123"))
		res, err := e.try(t, mode, artifact(t, stackName, template, nil), nil)
		wantResult(t, res, err, false, true)
		e.wantNoUpdate(t)
	})
	runModes(t, "evaluates Ref expressions in property values", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket"}, "MyApi": {"Type": "AWS::ApiGateway::RestApi", "Properties": {"Id": "res-123", "Description": "old"}}}}`)
		e.resources(stackName, summary("Bucket", "AWS::S3::Bucket", "my-bucket"), summary("MyApi", restAPI, "res-123"))
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket"}, "MyApi": {"Type": "AWS::ApiGateway::RestApi", "Properties": {"Id": "res-123", "Description": {"Fn::Join": ["-", [{"Ref": "Bucket"}, "desc"]]}}}}}`, nil), nil)
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{restAPI, "res-123", patch(`{"op":"replace","path":"/Description","value":"my-bucket-desc"}`)})
	})
	runModes(t, "does not hotswap when there are no property changes", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		const template = `{"Resources": {"MyApi": {"Type": "AWS::ApiGateway::RestApi", "Properties": {"Id": "res-123", "Description": "same"}}}}`
		e.deployed(stackName, template)
		res, err := e.try(t, mode, artifact(t, stackName, template, nil), nil)
		wantResult(t, res, err, false, true)
		e.wantNoUpdate(t)
	})
}

func TestCloudControlSanityUpstream(t *testing.T) {
	// Each type registered for Cloud Control can be hotswapped: upstream's two sanity tables, the second of types whose primary identifier isn't their physical ID.
	for _, tc := range []struct {
		resourceType, identifier string
	}{
		{"AWS::ApiGateway::RestApi", "res-123"},
		{"AWS::ApiGateway::Method", "res-123"},
		{"AWS::ApiGatewayV2::Api", "res-123"},
		{"AWS::Bedrock::Agent", "res-123"},
		{"AWS::Events::Rule", "res-123"},
		{"AWS::DynamoDB::Table", "res-123"},
		{"AWS::DynamoDB::GlobalTable", "res-123"},
		{"AWS::SQS::Queue", "res-123"},
		{"AWS::CloudWatch::Alarm", "res-123"},
		{"AWS::CloudWatch::CompositeAlarm", "res-123"},
		{"AWS::CloudWatch::Dashboard", "res-123"},
		{"AWS::StepFunctions::StateMachine", "res-123"},
		{"AWS::BedrockAgentCore::Runtime", "res-123"},
		{"AWS::QuickSight::Dashboard", "res-123"},
		{"AWS::QuickSight::Analysis", "res-123"},
		{"AWS::QuickSight::Template", "res-123"},
		{"AWS::QuickSight::DataSet", "res-123"},
		{"AWS::QuickSight::DataSource", "res-123"},
		{"AWS::ApiGateway::Deployment", "res-123|res-123"},
		{"AWS::ApiGatewayV2::Integration", "res-123|res-123"},
	} {
		run(t, tc.resourceType, func(t *testing.T, e *env) {
			e.deployed(stackName, `{"Resources": {"MyResource": {"Type": "`+tc.resourceType+`", "Properties": {"Id": "res-123", "SomeProp": "old"}}}}`)
			e.resources(stackName, summary("MyResource", tc.resourceType, "res-123"))
			res, err := e.try(t, iohost.HotswapOnly, artifact(t, stackName, `{"Resources": {"MyResource": {"Type": "`+tc.resourceType+`", "Properties": {"Id": "res-123", "SomeProp": "new"}}}}`, nil), nil)
			wantResult(t, res, err, false, false)
			e.wantUpdate(t, update{tc.resourceType, tc.identifier, patch(`{"op":"replace","path":"/SomeProp","value":"new"}`)})
		})
	}
}

func TestCloudControlQuickSightUpstream(t *testing.T) {
	runModes(t, "hotswaps a QuickSight Dashboard Name change", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, `{"Resources": {"MyDashboard": {"Type": "AWS::QuickSight::Dashboard", "Properties": {"AwsAccountId": "123456789012", "DashboardId": "my-dashboard", "Name": "Old Dashboard"}}}}`)
		e.resources(stackName, summary("MyDashboard", "AWS::QuickSight::Dashboard", "my-dashboard"))
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"MyDashboard": {"Type": "AWS::QuickSight::Dashboard", "Properties": {"AwsAccountId": "123456789012", "DashboardId": "my-dashboard", "Name": "New Dashboard"}}}}`, nil), nil)
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{"AWS::QuickSight::Dashboard", "my-dashboard", patch(`{"op":"replace","path":"/Name","value":"New Dashboard"}`)})
	})
	runModes(t, "hotswaps a QuickSight Dashboard Definition change", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, `{"Resources": {"MyDashboard": {"Type": "AWS::QuickSight::Dashboard", "Properties": {"AwsAccountId": "123456789012", "DashboardId": "my-dashboard", "Definition": {"DataSetIdentifierDeclarations": [{"Identifier": "ds1", "DataSetArn": "arn:old"}]}}}}}`)
		e.resources(stackName, summary("MyDashboard", "AWS::QuickSight::Dashboard", "my-dashboard"))
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"MyDashboard": {"Type": "AWS::QuickSight::Dashboard", "Properties": {"AwsAccountId": "123456789012", "DashboardId": "my-dashboard", "Definition": {"DataSetIdentifierDeclarations": [{"Identifier": "ds1", "DataSetArn": "arn:new"}]}}}}}`, nil), nil)
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{"AWS::QuickSight::Dashboard", "my-dashboard", patch(`{"op":"replace","path":"/Definition","value":{"DataSetIdentifierDeclarations":[{"Identifier":"ds1","DataSetArn":"arn:new"}]}}`)})
	})
}

func TestCloudControlPropertyRemovalUpstream(t *testing.T) {
	runModes(t, "uses remove op when a property is deleted from the new template", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, `{"Resources": {"Table": {"Type": "AWS::DynamoDB::Table", "Properties": {"TableName": "my-table", "BillingMode": "PROVISIONED", "ProvisionedThroughput": {"ReadCapacityUnits": 5, "WriteCapacityUnits": 5}}}}}`)
		e.resources(stackName, summary("Table", "AWS::DynamoDB::Table", "my-table"))
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"Table": {"Type": "AWS::DynamoDB::Table", "Properties": {"TableName": "my-table", "BillingMode": "PAY_PER_REQUEST"}}}}`, nil), nil)
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{"AWS::DynamoDB::Table", "my-table", patch(`{"op":"replace","path":"/BillingMode","value":"PAY_PER_REQUEST"}`, `{"op":"remove","path":"/ProvisionedThroughput"}`)})
	})
	runModes(t, "uses add op when a new property is introduced in the new template", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, `{"Resources": {"Table": {"Type": "AWS::DynamoDB::Table", "Properties": {"TableName": "my-table", "BillingMode": "PAY_PER_REQUEST"}}}}`)
		e.resources(stackName, summary("Table", "AWS::DynamoDB::Table", "my-table"))
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"Table": {"Type": "AWS::DynamoDB::Table", "Properties": {"TableName": "my-table", "BillingMode": "PROVISIONED", "ProvisionedThroughput": {"ReadCapacityUnits": 10, "WriteCapacityUnits": 10}}}}}`, nil), nil)
		wantResult(t, res, err, false, false)
		e.wantUpdate(t, update{"AWS::DynamoDB::Table", "my-table", patch(`{"op":"replace","path":"/BillingMode","value":"PROVISIONED"}`, `{"op":"add","path":"/ProvisionedThroughput","value":{"ReadCapacityUnits":10,"WriteCapacityUnits":10}}`)})
	})
}

// patchOf returns the patch of the one UpdateResource request, decoded.
func patchOf(t *testing.T, e *env) string {
	t.Helper()
	u := e.updates(t)
	if len(u) != 1 {
		t.Fatalf("UpdateResource requests = %+v, want one", u)
	}
	return u[0].PatchDocument
}

// liveTags mirror the tags CloudFormation gives an SQS queue it creates: the reserved aws:cloudformation:* tags among the template's, in another order.
const liveTags = `[{"Key": "aws:cloudformation:logical-id", "Value": "Queue"}, {"Key": "DynamoTableArn", "Value": "arn:aws:dynamodb:us-east-1:1111:table/T"}, {"Key": "aws:cloudformation:stack-id", "Value": "arn:aws:cloudformation:us-east-1:1111:stack/s/1"}, {"Key": "aws:cloudformation:stack-name", "Value": "my-stack"}, {"Key": "DynamicTag", "Value": "original value"}]`

// givenQueue sets up a queue whose live tags are current, absent when it is empty, deployed with tags and changed to newTags.
func givenQueue(t *testing.T, e *env, current, tags, newTags string) {
	t.Helper()
	props := `{"Id": "q-123"}`
	if current != "" {
		props = `{"Id": "q-123", "Tags": ` + current + `}`
	}
	e.cc.SetResource("AWS::SQS::Queue", "q-123", props)
	e.deployed(stackName, `{"Resources": {"Queue": {"Type": "AWS::SQS::Queue", "Properties": {"Id": "q-123", "Tags": `+tags+`}}}}`)
	e.resources(stackName, summary("Queue", "AWS::SQS::Queue", "q-123"))
}

func queueArtifact(t *testing.T, newTags string) string {
	return `{"Resources": {"Queue": {"Type": "AWS::SQS::Queue", "Properties": {"Id": "q-123", "Tags": ` + newTags + `}}}}`
}

func TestCloudControlTagsUpstream(t *testing.T) {
	const unchanged = `{"Key": "DynamoTableArn", "Value": "arn:aws:dynamodb:us-east-1:1111:table/T"}`
	const original = `{"Key": "DynamicTag", "Value": "original value"}`
	tagsRun := func(name, current, tags, newTags, want string) {
		run(t, name, func(t *testing.T, e *env) {
			givenQueue(t, e, current, tags, newTags)
			if _, err := e.try(t, iohost.HotswapOnly, artifact(t, stackName, queueArtifact(t, newTags), nil), nil); err != nil {
				t.Fatal(err)
			}
			got := patchOf(t, e)
			if got != want {
				t.Errorf("patch = %s, want %s", got, want)
			}
			if strings.Contains(got, `"path":"/Tags"`) || strings.Contains(strings.ToLower(got), "aws:") {
				t.Errorf("patch %s replaces every tag or names a reserved one", got)
			}
		})
	}
	tagsRun("addresses the changed tag by its index in the live list, naming no reserved tag", liveTags, "["+original+", "+unchanged+"]", `[{"Key": "DynamicTag", "Value": "new value"}, `+unchanged+`]`,
		patch(`{"op":"replace","path":"/Tags/4","value":{"Key":"DynamicTag","Value":"new value"}}`))
	tagsRun("appends a tag the resource does not have yet", liveTags, "["+original+", "+unchanged+"]", "["+original+", "+unchanged+`, {"Key": "BrandNew", "Value": "x"}]`,
		patch(`{"op":"add","path":"/Tags/-","value":{"Key":"BrandNew","Value":"x"}}`))
	tagsRun("removes a tag dropped from the template but never a reserved one", liveTags, "["+original+", "+unchanged+"]", "["+original+"]",
		patch(`{"op":"remove","path":"/Tags/1"}`))
	tagsRun("treats a resource with no tags as all additions", "", "["+original+"]", `[{"Key": "DynamicTag", "Value": "new value"}]`,
		patch(`{"op":"add","path":"/Tags/-","value":{"Key":"DynamicTag","Value":"new value"}}`))

	run(t, "fails loudly when the live tags cannot be read, instead of sending a wholesale replace", func(t *testing.T, e *env) {
		givenQueue(t, e, liveTags, "["+original+"]", `[{"Key": "DynamicTag", "Value": "new value"}]`)
		e.f.OnError("GetResource", 400, `{"__type": "AccessDeniedException", "Message": "AccessDenied"}`)
		_, err := e.try(t, iohost.HotswapOnly, artifact(t, stackName, queueArtifact(t, `[{"Key": "DynamicTag", "Value": "new value"}]`), nil), nil)
		if err == nil || !strings.Contains(err.Error(), "could not read the current tags of q-123 (AWS::SQS::Queue)") {
			t.Errorf("Try() error = %v, want the tags unreadable", err)
		}
		e.wantNoUpdate(t)
	})
}

func TestCloudControlTagMapUpstream(t *testing.T) {
	const live = `{"aws:cloudformation:stack-name": "my-stack", "aws:cloudformation:logical-id": "Api", "DynamicTag": "original value"}`
	mapRun := func(name, current, tags, newTags, want string) {
		run(t, name, func(t *testing.T, e *env) {
			e.cc.SetResource("AWS::ApiGatewayV2::Api", "api-123", `{"Id": "api-123", "Tags": `+current+`}`)
			e.deployed(stackName, `{"Resources": {"Api": {"Type": "AWS::ApiGatewayV2::Api", "Properties": {"Id": "api-123", "Tags": `+tags+`}}}}`)
			e.resources(stackName, summary("Api", "AWS::ApiGatewayV2::Api", "api-123"))
			if _, err := e.try(t, iohost.HotswapOnly, artifact(t, stackName, `{"Resources": {"Api": {"Type": "AWS::ApiGatewayV2::Api", "Properties": {"Id": "api-123", "Tags": `+newTags+`}}}}`, nil), nil); err != nil {
				t.Fatal(err)
			}
			if got := patchOf(t, e); got != want {
				t.Errorf("patch = %s, want %s", got, want)
			}
		})
	}
	mapRun("addresses the changed tag by key, naming no reserved tag", live, `{"DynamicTag": "original value"}`, `{"DynamicTag": "new value"}`,
		patch(`{"op":"replace","path":"/Tags/DynamicTag","value":"new value"}`))
	mapRun("escapes / and ~ in tag keys per RFC 6901", `{"cost/center": "old", "a~b": "old"}`, `{"cost/center": "old", "a~b": "old"}`, `{"cost/center": "new", "a~b": "new"}`,
		patch(`{"op":"replace","path":"/Tags/cost~1center","value":"new"}`, `{"op":"replace","path":"/Tags/a~0b","value":"new"}`))
	mapRun("removes a tag dropped from the template but never a reserved one", `{"aws:cloudformation:stack-name": "my-stack", "aws:cloudformation:logical-id": "Api", "DynamicTag": "original value", "Obsolete": "x"}`, `{"DynamicTag": "original value", "Obsolete": "x"}`, `{"DynamicTag": "original value"}`,
		patch(`{"op":"remove","path":"/Tags/Obsolete"}`))
}

func TestCloudControlTagShapeUpstream(t *testing.T) {
	run(t, "fails rather than sending a wholesale replace when the live Tags shape is not the template shape", func(t *testing.T, e *env) {
		e.cc.SetResource("AWS::SQS::Queue", "q-123", `{"Id": "q-123", "Tags": "not-a-tag-collection"}`)
		e.deployed(stackName, `{"Resources": {"Queue": {"Type": "AWS::SQS::Queue", "Properties": {"Id": "q-123", "Tags": [{"Key": "DynamicTag", "Value": "a"}]}}}}`)
		e.resources(stackName, summary("Queue", "AWS::SQS::Queue", "q-123"))
		_, err := e.try(t, iohost.HotswapOnly, artifact(t, stackName, `{"Resources": {"Queue": {"Type": "AWS::SQS::Queue", "Properties": {"Id": "q-123", "Tags": [{"Key": "DynamicTag", "Value": "b"}]}}}}`, nil), nil)
		const want = "could not interpret the current tags of q-123 (AWS::SQS::Queue): the resource reports Tags as string but the template declares a list"
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Try() error = %v, want %q", err, want)
		}
		e.wantNoUpdate(t)
	})
}
