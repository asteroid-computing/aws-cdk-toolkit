// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package hotswap

import (
	"encoding/base64"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The tests of upstream's appsync-mapping-templates-hotswap-deployments.test.ts, each in both modes.
// Upstream's tests write a pipeline resolver's PipelineConfig as a list and a function's Runtime as text, which the JavaScript SDK sends as they are; here they have the shapes the API takes, {"Functions": [...]} and {"Name": ..., "RuntimeVersion": ...}, since a value that doesn't fit the API's input isn't sent.

const (
	resolverARN   = "arn:aws:appsync:us-east-1:111111111111:apis/apiId/types/Query/resolvers/myField"
	schemaARN     = "arn:aws:appsync:us-east-1:111111111111:apis/apiId/schema/my-schema"
	apiKeyARN     = "arn:aws:appsync:us-east-1:111111111111:apis/apiId/apikeys/api-key-id"
	pipeline      = `"PipelineConfig": {"Functions": ["function1"]}`
	pipelineWant  = `"pipelineConfig": {"functions": ["function1"]}`
	jsRuntime     = `"Runtime": {"Name": "APPSYNC_JS", "RuntimeVersion": "1.0.0"}`
	jsRuntimeWant = `"runtime": {"name": "APPSYNC_JS", "runtimeVersion": "1.0.0"}`
	concurrentMod = `{"__type": "ConcurrentModificationException", "message": "Schema is currently being altered, please wait until that is complete."}`
)

// appSync is a stack whose one resource, with the logical ID, has the AppSync type and the properties, as JSON.
func appSync(logicalID, resourceType, props string) string {
	return `{"Resources": {"` + logicalID + `": {"Type": "AWS::AppSync::` + resourceType + `", "Properties": {` + props + `}}}}`
}

// s3Object makes GetObject answer with content, path style, as the fake serves S3.
func (e *env) s3Object(t *testing.T, content string) {
	t.Setenv(awsauth.ForcePathStyleEnv, "1")
	e.f.On("GetObject", content)
}

// wantGetObject checks that the object at bucket and key was read.
func (e *env) wantGetObject(t *testing.T, bucket, key string) {
	t.Helper()
	for _, c := range e.f.CallsTo("GetObject") {
		if c.Params.Get("Bucket") == bucket && c.Params.Get("Key") == key {
			return
		}
	}
	t.Errorf("GetObject calls = %+v, want one of %s/%s", e.f.CallsTo("GetObject"), bucket, key)
}

// listsMyFunction makes ListFunctions answer with the function my-function.
func (e *env) listsMyFunction() {
	e.f.On("ListFunctions", `{"functions": [{"name": "my-function", "functionId": "functionId"}]}`)
}

// b64 is s as base64, as a blob is written in JSON.
func b64(s string) string {
	return base64.StdEncoding.EncodeToString([]byte(s))
}

func TestAppSyncUpstream(t *testing.T) {
	runModes(t, "A new Resolver being added to the Stack returns undefined in CLASSIC mode and returns a noOp in HOTSWAP_ONLY mode", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"AppSyncResolver": {"Type": "AWS::AppSync::Resolver"}}}`, nil), nil)
		wantSkipped(t, mode, res, err)
		e.wantNoCall(t, "UpdateFunction")
		e.wantNoCall(t, "UpdateResolver")
	})
	resolver := func(props string) string {
		return appSync("AppSyncResolver", "Resolver", `"ApiId": "apiId", "FieldName": "myField", "TypeName": "Query", "DataSourceName": "my-datasource", `+props)
	}
	for _, c := range []struct{ name, old, updated, want, s3 string }{
		{"calls the updateResolver() API when it receives only a mapping template difference in a Unit Resolver", `"Kind": "UNIT", "RequestMappingTemplate": "## original request template", "ResponseMappingTemplate": "## original response template"`, `"Kind": "UNIT", "RequestMappingTemplate": "## new request template", "ResponseMappingTemplate": "## original response template"`, `"kind": "UNIT", "requestMappingTemplate": "## new request template", "responseMappingTemplate": "## original response template"`, ""},
		{"calls the updateResolver() API when it receives only a mapping template difference s3 location in a Unit Resolver", `"Kind": "UNIT", "RequestMappingTemplateS3Location": "s3://test-bucket/old_location", "ResponseMappingTemplate": "## original response template"`, `"Kind": "UNIT", "RequestMappingTemplateS3Location": "s3://test-bucket/path/to/key", "ResponseMappingTemplate": "## original response template"`, `"kind": "UNIT", "requestMappingTemplate": "template defined in s3", "responseMappingTemplate": "## original response template"`, "template defined in s3"},
		{"calls the updateResolver() API when it receives only a code s3 location in a Pipeline Resolver", pipeline + `, "CodeS3Location": "s3://test-bucket/old_location"`, pipeline + `, "CodeS3Location": "s3://test-bucket/path/to/key"`, pipelineWant + `, "code": "code defined in s3"`, "code defined in s3"},
		{"calls the updateResolver() API when it receives only a code difference in a Pipeline Resolver", pipeline + `, "Code": "old code"`, pipeline + `, "Code": "new code"`, pipelineWant + `, "code": "new code"`, ""},
		{"calls the updateResolver() API when it receives only a mapping template difference in a Pipeline Resolver", `"Kind": "PIPELINE", ` + pipeline + `, "RequestMappingTemplate": "## original request template", "ResponseMappingTemplate": "## original response template"`, `"Kind": "PIPELINE", ` + pipeline + `, "RequestMappingTemplate": "## new request template", "ResponseMappingTemplate": "## original response template"`, `"kind": "PIPELINE", ` + pipelineWant + `, "requestMappingTemplate": "## new request template", "responseMappingTemplate": "## original response template"`, ""},
	} {
		runModes(t, c.name, func(t *testing.T, e *env, mode iohost.HotswapMode) {
			if c.s3 != "" {
				e.s3Object(t, c.s3)
			}
			e.deployed(stackName, resolver(c.old))
			e.resources(stackName, summary("AppSyncResolver", appSyncResolver, resolverARN))
			res, err := e.try(t, mode, artifact(t, stackName, resolver(c.updated), nil), nil)
			wantResult(t, res, err, false, false)
			e.wantCall(t, "UpdateResolver", `{"ApiId": "apiId", "dataSourceName": "my-datasource", "TypeName": "Query", "FieldName": "myField", `+c.want+`}`)
			if c.s3 != "" {
				e.wantGetObject(t, "test-bucket", "path/to/key")
			}
		})
	}
	runModes(t, "when it receives a change that is not a mapping template difference in a Resolver, it does not call the updateResolver() API in CLASSIC mode but does call the updateResolver() API in HOTSWAP_ONLY mode", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, appSync("AppSyncResolver", "Resolver", `"ResponseMappingTemplate": "## original response template", "RequestMappingTemplate": "## original request template", "FieldName": "oldField", "ApiId": "apiId", "TypeName": "Query"`))
		e.resources(stackName, summary("AppSyncResolver", appSyncResolver, resolverARN))
		res, err := e.try(t, mode, artifact(t, stackName, appSync("AppSyncResolver", "Resolver", `"ResponseMappingTemplate": "## original response template", "RequestMappingTemplate": "## new request template", "FieldName": "newField", "ApiId": "apiId", "TypeName": "Query"`), nil), nil)
		if mode == iohost.HotswapFallBack {
			wantResult(t, res, err, true, false)
			e.wantNoCall(t, "UpdateResolver")
		} else {
			wantResult(t, res, err, false, false)
			e.wantCall(t, "UpdateResolver", `{"ApiId": "apiId", "TypeName": "Query", "FieldName": "oldField", "requestMappingTemplate": "## new request template", "responseMappingTemplate": "## original response template"}`)
		}
		e.wantNoCall(t, "UpdateFunction")
	})
	runModes(t, "does not call the updateResolver() API when a resource with type that is not AWS::AppSync::Resolver but has the same properties is changed", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, appSync("AppSyncResolver", "NotAResolver", `"RequestMappingTemplate": "## original template", "FieldName": "oldField"`))
		res, err := e.try(t, mode, artifact(t, stackName, appSync("AppSyncResolver", "NotAResolver", `"RequestMappingTemplate": "## new template", "FieldName": "newField"`), nil), nil)
		wantSkipped(t, mode, res, err)
		e.wantNoCall(t, "UpdateFunction")
		e.wantNoCall(t, "UpdateResolver")
	})

	function := func(props string) string {
		return appSync("AppSyncFunction", "FunctionConfiguration", `"Name": "my-function", "ApiId": "apiId", "DataSourceName": "my-datasource", `+props)
	}
	for _, c := range []struct{ name, old, updated, want, s3 string }{
		{"calls the updateFunction() API when it receives only a mapping template difference in a Function", `"FunctionVersion": "2018-05-29", "RequestMappingTemplate": "## original request template", "ResponseMappingTemplate": "## original response template"`, `"FunctionVersion": "2018-05-29", "RequestMappingTemplate": "## original request template", "ResponseMappingTemplate": "## new response template"`, `"functionVersion": "2018-05-29", "requestMappingTemplate": "## original request template", "responseMappingTemplate": "## new response template"`, ""},
		{"calls the updateFunction() API with function version when it receives both function version and runtime with a mapping template in a Function", `"FunctionVersion": "2018-05-29", ` + jsRuntime + `, "RequestMappingTemplate": "## original request template", "ResponseMappingTemplate": "## original response template"`, `"FunctionVersion": "2018-05-29", ` + jsRuntime + `, "RequestMappingTemplate": "## original request template", "ResponseMappingTemplate": "## new response template"`, `"functionVersion": "2018-05-29", "requestMappingTemplate": "## original request template", "responseMappingTemplate": "## new response template"`, ""},
		{"calls the updateFunction() API with runtime when it receives both function version and runtime with code in a Function", `"FunctionVersion": "2018-05-29", ` + jsRuntime + `, "Code": "old test code"`, `"FunctionVersion": "2018-05-29", ` + jsRuntime + `, "Code": "new test code"`, jsRuntimeWant + `, "code": "new test code"`, ""},
		{"calls the updateFunction() API when it receives only a mapping template s3 location difference in a Function", `"FunctionVersion": "2018-05-29", "RequestMappingTemplate": "## original request template", "ResponseMappingTemplateS3Location": "s3://test-bucket/old_location"`, `"FunctionVersion": "2018-05-29", "RequestMappingTemplate": "## original request template", "ResponseMappingTemplateS3Location": "s3://test-bucket/path/to/key"`, `"functionVersion": "2018-05-29", "requestMappingTemplate": "## original request template", "responseMappingTemplate": "template defined in s3"`, "template defined in s3"},
	} {
		runModes(t, c.name, func(t *testing.T, e *env, mode iohost.HotswapMode) {
			if c.s3 != "" {
				e.s3Object(t, c.s3)
			}
			e.listsMyFunction()
			e.deployed(stackName, function(c.old))
			res, err := e.try(t, mode, artifact(t, stackName, function(c.updated), nil), nil)
			wantResult(t, res, err, false, false)
			e.wantCall(t, "UpdateFunction", `{"ApiId": "apiId", "dataSourceName": "my-datasource", "FunctionId": "functionId", "name": "my-function", `+c.want+`}`)
			calls := e.serviceCalls(t, "UpdateFunction")
			if len(calls) == 1 && (calls[0]["runtime"] != nil) == (calls[0]["functionVersion"] != nil) {
				t.Errorf("UpdateFunction = %v, want either a runtime or a function version", calls[0])
			}
			if c.s3 != "" {
				e.wantGetObject(t, "test-bucket", "path/to/key")
			}
		})
	}
	runModes(t, "when it receives a change that is not a mapping template difference in a Function, it does not call the updateFunction() API in CLASSIC mode but does in HOTSWAP_ONLY mode", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.listsMyFunction()
		e.deployed(stackName, appSync("AppSyncFunction", "FunctionConfiguration", `"RequestMappingTemplate": "## original request template", "ResponseMappingTemplate": "## original response template", "Name": "my-function", "ApiId": "apiId", "DataSourceName": "my-datasource"`))
		res, err := e.try(t, mode, artifact(t, stackName, appSync("AppSyncFunction", "FunctionConfiguration", `"RequestMappingTemplate": "## new request template", "ResponseMappingTemplate": "## original response template", "ApiId": "apiId", "Name": "my-function", "DataSourceName": "new-datasource"`), nil), nil)
		if mode == iohost.HotswapFallBack {
			wantResult(t, res, err, true, false)
			return
		}
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateFunction", `{"ApiId": "apiId", "dataSourceName": "my-datasource", "FunctionId": "functionId", "name": "my-function", "requestMappingTemplate": "## new request template", "responseMappingTemplate": "## original response template"}`)
		e.wantNoCall(t, "UpdateResolver")
	})
	runModes(t, "does not call the updateFunction() API when a resource with type that is not AWS::AppSync::FunctionConfiguration but has the same properties is changed", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, appSync("AppSyncFunction", "NotAFunctionConfiguration", `"RequestMappingTemplate": "## original template", "Name": "my-function", "DataSourceName": "my-datasource"`))
		res, err := e.try(t, mode, artifact(t, stackName, appSync("AppSyncFunction", "NotAFunctionConfiguration", `"RequestMappingTemplate": "## new template", "Name": "my-resolver", "DataSourceName": "my-datasource"`), nil), nil)
		wantSkipped(t, mode, res, err)
		e.wantNoCall(t, "UpdateFunction")
		e.wantNoCall(t, "UpdateResolver")
	})
	runModes(t, "updateFunction() API recovers from failed update attempt through retry logic", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.listsMyFunction()
		e.f.OnError("UpdateFunction", 409, concurrentMod)
		e.f.Then("UpdateFunction", 200, `{"functionConfiguration": {"name": "my-function", "dataSourceName": "my-datasource", "functionId": "functionId"}}`)
		e.deployed(stackName, function(`"FunctionVersion": "2018-05-29", "RequestMappingTemplate": "## original request template", "ResponseMappingTemplate": "## original response template"`))
		res, err := e.try(t, mode, artifact(t, stackName, function(`"FunctionVersion": "2018-05-29", "RequestMappingTemplate": "## original request template", "ResponseMappingTemplate": "## new response template"`), nil), nil)
		wantResult(t, res, err, false, false)
		if n := len(e.f.CallsTo("UpdateFunction")); n != 2 {
			t.Errorf("UpdateFunction calls = %d, want 2, a failure and then a success", n)
		}
		e.wantCall(t, "UpdateFunction", `{"ApiId": "apiId", "dataSourceName": "my-datasource", "FunctionId": "functionId", "functionVersion": "2018-05-29", "name": "my-function", "requestMappingTemplate": "## original request template", "responseMappingTemplate": "## new response template"}`)
	})
	runModes(t, "updateFunction() API fails if it recieves 7 failed attempts in a row", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.listsMyFunction()
		e.f.OnError("UpdateFunction", 409, concurrentMod)
		for range 6 {
			e.f.Then("UpdateFunction", 409, concurrentMod)
		}
		e.f.Then("UpdateFunction", 200, `{"functionConfiguration": {"name": "my-function", "dataSourceName": "my-datasource", "functionId": "functionId"}}`)
		e.deployed(stackName, function(`"FunctionVersion": "2018-05-29", "RequestMappingTemplate": "## original request template", "ResponseMappingTemplate": "## original response template"`))
		_, err := e.try(t, mode, artifact(t, stackName, function(`"FunctionVersion": "2018-05-29", "RequestMappingTemplate": "## original request template", "ResponseMappingTemplate": "## new response template"`), nil), nil)
		wantErrorContaining(t, err, "ConcurrentModificationException")
		if n := len(e.f.CallsTo("UpdateFunction")); n != 7 {
			t.Errorf("UpdateFunction calls = %d, want 7: the first and 6 retries", n)
		}
	})
	runModes(t, "calls the updateFunction() API with functionId when function is listed on second page", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.f.On("ListFunctions", `{"functions": [{"name": "other-function", "functionId": "other-functionId"}], "nextToken": "nextToken"}`, `{"functions": [{"name": "my-function", "functionId": "functionId"}]}`)
		e.deployed(stackName, function(`"FunctionVersion": "2018-05-29", `+jsRuntime+`, "Code": "old test code"`))
		res, err := e.try(t, mode, artifact(t, stackName, function(`"FunctionVersion": "2018-05-29", `+jsRuntime+`, "Code": "new test code"`), nil), nil)
		wantResult(t, res, err, false, false)
		lists := e.f.CallsTo("ListFunctions")
		if len(lists) != 2 || lists[1].Params.Get("nextToken") != "nextToken" {
			t.Errorf("ListFunctions calls = %+v, want two, the second with the next token", lists)
		}
		e.wantCall(t, "UpdateFunction", `{"ApiId": "apiId", "dataSourceName": "my-datasource", "FunctionId": "functionId", `+jsRuntimeWant+`, "name": "my-function", "code": "new test code"}`)
	})

	schema := func(resourceType, props string) string {
		return appSync("AppSyncGraphQLSchema", resourceType, `"ApiId": "apiId", `+props)
	}
	for _, c := range []struct{ name, old, updated, want, s3 string }{
		{"calls the startSchemaCreation() API when it receives only a definition difference in a graphql schema", `"Definition": "original graphqlSchema"`, `"Definition": "new graphqlSchema"`, "new graphqlSchema", ""},
		{"calls the startSchemaCreation() API when it receives only a definition s3 location difference in a graphql schema", `"DefinitionS3Location": "s3://test-bucket/old_location"`, `"DefinitionS3Location": "s3://test-bucket/path/to/key"`, "schema defined in s3", "schema defined in s3"},
	} {
		runModes(t, c.name, func(t *testing.T, e *env, mode iohost.HotswapMode) {
			if c.s3 != "" {
				e.s3Object(t, c.s3)
			}
			e.f.On("StartSchemaCreation", `{"status": "SUCCESS"}`)
			e.deployed(stackName, schema("GraphQLSchema", c.old))
			e.resources(stackName, summary("AppSyncGraphQLSchema", appSyncSchema, schemaARN))
			res, err := e.try(t, mode, artifact(t, stackName, schema("GraphQLSchema", c.updated), nil), nil)
			wantResult(t, res, err, false, false)
			e.wantCall(t, "StartSchemaCreation", `{"ApiId": "apiId", "definition": "`+b64(c.want)+`"}`)
			if c.s3 != "" {
				e.wantGetObject(t, "test-bucket", "path/to/key")
			}
		})
	}
	runModes(t, "does not call startSchemaCreation() API when a resource with type that is not AWS::AppSync::GraphQLSchema but has the same properties is change", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, schema("NotGraphQLSchema", `"Definition": "original graphqlSchema"`))
		e.resources(stackName, summary("AppSyncGraphQLSchema", appSyncSchema, schemaARN))
		res, err := e.try(t, mode, artifact(t, stackName, schema("NotGraphQLSchema", `"Definition": "new graphqlSchema"`), nil), nil)
		wantSkipped(t, mode, res, err)
		e.wantNoCall(t, "StartSchemaCreation")
	})
	runModes(t, "calls the startSchemaCreation() and waits for schema creation to stabilize before finishing", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.f.On("StartSchemaCreation", `{"status": "PROCESSING"}`)
		e.f.On("GetSchemaCreationStatus", `{"status": "SUCCESS"}`)
		e.deployed(stackName, schema("GraphQLSchema", `"Definition": "original graphqlSchema"`))
		e.resources(stackName, summary("AppSyncGraphQLSchema", appSyncSchema, schemaARN))
		res, err := e.try(t, mode, artifact(t, stackName, schema("GraphQLSchema", `"Definition": "new graphqlSchema"`), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "StartSchemaCreation", `{"ApiId": "apiId", "definition": "`+b64("new graphqlSchema")+`"}`)
		e.wantCall(t, "GetSchemaCreationStatus", `{"ApiId": "apiId"}`)
	})
	runModes(t, "calls the startSchemaCreation() and throws if schema creation fails", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.f.On("StartSchemaCreation", `{"status": "PROCESSING"}`)
		e.f.On("GetSchemaCreationStatus", `{"status": "FAILED", "details": "invalid schema"}`)
		e.deployed(stackName, schema("GraphQLSchema", `"Definition": "original graphqlSchema"`))
		e.resources(stackName, summary("AppSyncGraphQLSchema", appSyncSchema, schemaARN))
		_, err := e.try(t, mode, artifact(t, stackName, schema("GraphQLSchema", `"Definition": "new graphqlSchema"`), nil), nil)
		wantErrorContaining(t, err, "invalid schema")
		e.wantCall(t, "StartSchemaCreation", `{"ApiId": "apiId", "definition": "`+b64("new graphqlSchema")+`"}`)
		e.wantCall(t, "GetSchemaCreationStatus", `{"ApiId": "apiId"}`)
	})
	runModes(t, "calls the updateApiKey() API when it receives only a expires property difference in an AppSync ApiKey", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, appSync("AppSyncApiKey", "ApiKey", `"ApiId": "apiId", "Expires": 1000, "Id": "key-id"`))
		e.resources(stackName, summary("AppSyncApiKey", appSyncAPIKey, apiKeyARN))
		res, err := e.try(t, mode, artifact(t, stackName, appSync("AppSyncApiKey", "ApiKey", `"ApiId": "apiId", "Expires": 1001, "Id": "key-id"`), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateApiKey", `{"ApiId": "apiId", "expires": 1001, "Id": "key-id"}`)
	})
	runModes(t, "calls the updateApiKey() API when it receives only a expires property difference and no api-key-id in an AppSync ApiKey", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, appSync("AppSyncApiKey", "ApiKey", `"ApiId": "apiId", "Expires": 1000`))
		e.resources(stackName, summary("AppSyncApiKey", appSyncAPIKey, apiKeyARN))
		res, err := e.try(t, mode, artifact(t, stackName, appSync("AppSyncApiKey", "ApiKey", `"ApiId": "apiId", "Expires": 1001`), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateApiKey", `{"ApiId": "apiId", "expires": 1001, "Id": "api-key-id"}`)
	})
}
