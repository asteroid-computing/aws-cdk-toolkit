// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package hotswap

import (
	"archive/zip"
	"bytes"
	"encoding/json/v2"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The tests of upstream's lambda-functions-hotswap-deployments.test.ts, lambda-functions-docker-hotswap-deployments.test.ts, lambda-functions-inline-hotswap-deployments.test.ts and lambda-versions-aliases-hotswap-deployments.test.ts, each in both modes.
// Upstream mocks the SDK's FunctionUpdatedV2 waiter and checks the delays it is called with; here the wait reads awsfake's GetFunction, and the tests check that it does, and how long it waits.

// serviceDefaults answers the services' calls as upstream's mock clients answer them by default: every update accepted, GetFunction reporting the function's last update successful, and DescribeServices a stable service, so that each wait ends at its first read.
func (e *env) serviceDefaults() {
	ok := func(awsfake.Call) awsfake.Response { return awsfake.Response{Status: 200, Body: "{}"} }
	for _, op := range []string{"UpdateFunctionCode", "UpdateFunctionConfiguration", "PublishVersion", "UpdateAlias", "Invoke", "RegisterTaskDefinition", "UpdateProject", "UpdateResolver", "UpdateFunction", "ListFunctions", "StartSchemaCreation", "GetSchemaCreationStatus", "UpdateApiKey"} {
		e.f.Handle(op, ok)
	}
	answer := func(body string) func(awsfake.Call) awsfake.Response {
		return func(awsfake.Call) awsfake.Response { return awsfake.Response{Status: 200, Body: body} }
	}
	e.f.Handle("GetFunction", answer(`{"Configuration": {"LastUpdateStatus": "Successful"}}`))
	e.f.Handle("UpdateService", answer(`{"service": {"clusterArn": "arn:aws:ecs:region:account:service/my-cluster", "serviceArn": "arn:aws:ecs:region:account:service/my-cluster/my-service"}}`))
	e.f.Handle("DescribeServices", answer(`{"services": [{"deployments": [{"desiredCount": 1, "runningCount": 1}]}]}`))
}

// serviceCalls returns the calls to op, each as its JSON body's members, with the parameters of its path, such as a Lambda function's FunctionName.
func (e *env) serviceCalls(t *testing.T, op string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, c := range e.f.CallsTo(op) {
		m := map[string]any{}
		if c.Body != "" && op != "Invoke" {
			if err := json.Unmarshal([]byte(c.Body), &m); err != nil {
				t.Fatal(err)
			}
		}
		for k := range c.Params {
			m[k] = c.Params.Get(k)
		}
		out = append(out, m)
	}
	return out
}

// wantCall checks that some call to op had every member of want, as JSON, among others: upstream's toHaveReceivedCommandWith.
func (e *env) wantCall(t *testing.T, op, want string) {
	t.Helper()
	var w map[string]any
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	calls := e.serviceCalls(t, op)
	for _, c := range calls {
		if hasMembers(c, w) {
			return
		}
	}
	t.Errorf("%s calls = %v, want one with %s", op, calls, want)
}

// wantNoCall checks that op wasn't called.
func (e *env) wantNoCall(t *testing.T, op string) {
	t.Helper()
	if calls := e.f.CallsTo(op); len(calls) != 0 {
		t.Errorf("%s calls = %d, want none", op, len(calls))
	}
}

// hasMembers reports whether got has every member of want, with an equal value as JSON.
func hasMembers(got, want map[string]any) bool {
	for k, v := range want {
		g, ok := got[k]
		if !ok {
			return false
		}
		a, _ := json.Marshal(g, json.Deterministic(true))
		b, _ := json.Marshal(v, json.Deterministic(true))
		if !bytes.Equal(a, b) {
			return false
		}
	}
	return true
}

// function is a stack whose one resource, Func, is a Lambda function with the properties, as JSON, and, unless empty, its aws:asset:path metadata; other is any other resources, as JSON members.
func function(props, assetPath, other string) string {
	r := `"Func": {"Type": "AWS::Lambda::Function", "Properties": {` + props + `}`
	if assetPath != "" {
		r += `, "Metadata": {"aws:asset:path": "` + assetPath + `"}`
	}
	r += `}`
	if other != "" {
		r = other + ", " + r
	}
	return `{"Resources": {` + r + `}}`
}

// wantErrorContaining checks that Try failed with an error whose message contains s.
func wantErrorContaining(t *testing.T, err error, s string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), s) {
		t.Errorf("Try() error = %v, want one containing %q", err, s)
	}
}

func TestLambdaFunctionsUpstream(t *testing.T) {
	runModes(t, "returns undefined when a new Lambda function is added to the Stack", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"Func": {"Type": "AWS::Lambda::Function"}}}`, nil), nil)
		wantSkipped(t, mode, res, err)
		e.wantNoCall(t, "UpdateFunctionCode")
	})
	runModes(t, "calls the updateLambdaCode() API when it receives only a code difference in a Lambda function", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, function(`"Code": {"S3Bucket": "current-bucket", "S3Key": "current-key"}, "FunctionName": "my-function"`, "old-path", ""))
		res, err := e.try(t, mode, artifact(t, stackName, function(`"Code": {"S3Bucket": "current-bucket", "S3Key": "new-key"}, "FunctionName": "my-function"`, "new-path", ""), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateFunctionCode", `{"FunctionName": "my-function", "S3Bucket": "current-bucket", "S3Key": "new-key"}`)
	})
	runModes(t, "correctly evaluates the function's name when it references a different resource from the template", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		name := `"FunctionName": {"Fn::Join": ["-", ["lambda", {"Ref": "Bucket"}, "function"]]}`
		bucket := `"Bucket": {"Type": "AWS::S3::Bucket"}`
		e.deployed(stackName, function(`"Code": {"S3Bucket": "current-bucket", "S3Key": "current-key"}, `+name, "old-path", bucket))
		e.resources(stackName, summary("Bucket", "AWS::S3::Bucket", "mybucket"))
		res, err := e.try(t, mode, artifact(t, stackName, function(`"Code": {"S3Bucket": "current-bucket", "S3Key": "new-key"}, `+name, "old-path", bucket), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateFunctionCode", `{"FunctionName": "lambda-mybucket-function", "S3Bucket": "current-bucket", "S3Key": "new-key"}`)
	})
	runModes(t, "correctly falls back to taking the function's name from the current stack if it can't evaluate it in the template", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		template := func(key, path string) string {
			return `{"Parameters": {"Param1": {"Type": "String"}, "AssetBucketParam": {"Type": "String"}}, "Resources": {"Func": {"Type": "AWS::Lambda::Function", "Properties": {"Code": {"S3Bucket": {"Ref": "AssetBucketParam"}, "S3Key": "` + key + `"}, "FunctionName": {"Ref": "Param1"}}, "Metadata": {"aws:asset:path": "` + path + `"}}}}`
		}
		e.deployed(stackName, template("current-key", "old-path"))
		e.resources(stackName, summary("Func", "AWS::Lambda::Function", "my-function"))
		res, err := e.try(t, mode, artifact(t, stackName, template("new-key", "new-path"), nil), map[string]string{"AssetBucketParam": "asset-bucket"})
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateFunctionCode", `{"FunctionName": "my-function", "S3Bucket": "asset-bucket", "S3Key": "new-key"}`)
	})
	runModes(t, "will not perform a hotswap deployment if it cannot find a Ref target (outside the function's name)", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		template := func(key, path string) string {
			return `{"Parameters": {"Param1": {"Type": "String"}}, "Resources": {"Func": {"Type": "AWS::Lambda::Function", "Properties": {"Code": {"S3Bucket": {"Fn::Sub": "${Param1}"}, "S3Key": "` + key + `"}}, "Metadata": {"aws:asset:path": "` + path + `"}}}}`
		}
		e.deployed(stackName, template("current-key", "old-path"))
		e.resources(stackName, summary("Func", "AWS::Lambda::Function", "my-func"))
		_, err := e.try(t, mode, artifact(t, stackName, template("new-key", "new-path"), nil), nil)
		wantErrorContaining(t, err, "Parameter or resource 'Param1' could not be found for evaluation")
	})
	runModes(t, "will not perform a hotswap deployment if it doesn't know how to handle a specific attribute (outside the function's name)", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		bucket := `"Bucket": {"Type": "AWS::S3::Bucket"}`
		e.deployed(stackName, function(`"Code": {"S3Bucket": {"Fn::GetAtt": ["Bucket", "UnknownAttribute"]}, "S3Key": "current-key"}`, "old-path", bucket))
		e.resources(stackName, summary("Func", "AWS::Lambda::Function", "my-func"), summary("Bucket", "AWS::S3::Bucket", "my-bucket"))
		// Upstream's mock Cloud Control answers with no properties.
		e.cc.SetResource("AWS::S3::Bucket", "my-bucket", "{}")
		_, err := e.try(t, mode, artifact(t, stackName, function(`"Code": {"S3Bucket": {"Fn::GetAtt": ["Bucket", "UnknownAttribute"]}, "S3Key": "new-key"}`, "new-path", bucket), nil), nil)
		wantErrorContaining(t, err, "We don't support the 'UnknownAttribute' attribute of the 'AWS::S3::Bucket' resource. This is a CDK limitation. Please report it at https://github.com/aws/aws-cdk/issues/new/choose")
	})
	runModes(t, "calls the updateLambdaCode() API when it receives a code difference in a Lambda function with no name", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, function(`"Code": {"S3Bucket": "current-bucket", "S3Key": "current-key"}`, "current-path", ""))
		e.resources(stackName, summary("Func", "AWS::Lambda::Function", "mock-function-resource-id"))
		res, err := e.try(t, mode, artifact(t, stackName, function(`"Code": {"S3Bucket": "current-bucket", "S3Key": "new-key"}`, "current-path", ""), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateFunctionCode", `{"FunctionName": "mock-function-resource-id", "S3Bucket": "current-bucket", "S3Key": "new-key"}`)
	})
	runModes(t, "does not call the updateLambdaCode() API when it receives a change that is not a code difference in a Lambda function", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, function(`"Code": {"S3Bucket": "current-bucket", "S3Key": "current-key"}, "PackageType": "Zip"`, "", ""))
		res, err := e.try(t, mode, artifact(t, stackName, function(`"Code": {"S3Bucket": "current-bucket", "S3Key": "current-key"}, "PackageType": "Image"`, "", ""), nil), nil)
		wantSkipped(t, mode, res, err)
		e.wantNoCall(t, "UpdateFunctionCode")
	})
	runModes(t, "when it receives a non-hotswappable change that includes a code difference in a Lambda function, it does not call the updateLambdaCode() API in CLASSIC mode but does in HOTSWAP_ONLY mode", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, function(`"Code": {"S3Bucket": "current-bucket", "S3Key": "current-key"}, "FunctionName": "my-function", "PackageType": "Zip"`, "", ""))
		res, err := e.try(t, mode, artifact(t, stackName, function(`"Code": {"S3Bucket": "current-bucket", "S3Key": "new-key"}, "FunctionName": "my-function", "PackageType": "Image"`, "", ""), nil), nil)
		if mode == iohost.HotswapFallBack {
			wantResult(t, res, err, true, false)
			e.wantNoCall(t, "UpdateFunctionCode")
			return
		}
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateFunctionCode", `{"FunctionName": "my-function", "S3Bucket": "current-bucket", "S3Key": "new-key"}`)
	})
	runModes(t, "does not call the updateLambdaCode() API when a resource with type that is not AWS::Lambda::Function but has the same properties is changed", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		notFunction := func(key string) string {
			return `{"Resources": {"Func": {"Type": "AWS::NotLambda::NotAFunction", "Properties": {"Code": {"S3Bucket": "current-bucket", "S3Key": "` + key + `"}}, "Metadata": {"aws:asset:path": "old-path"}}}}`
		}
		e.deployed(stackName, notFunction("current-key"))
		res, err := e.try(t, mode, artifact(t, stackName, notFunction("new-key"), nil), nil)
		wantSkipped(t, mode, res, err)
		e.wantNoCall(t, "UpdateFunctionCode")
	})
	for _, c := range []struct{ name, updated string }{
		{"calls waiter after function code is updated with delay 1", "{}"},
		{"calls waiter after function code is updated and VpcId is empty string with delay 1", `{"VpcConfig": {"VpcId": ""}}`},
		{"calls getFunction() after function code is updated on a VPC function with delay 5", `{"VpcConfig": {"VpcId": "abc"}}`},
	} {
		runModes(t, c.name, func(t *testing.T, e *env, mode iohost.HotswapMode) {
			e.f.On("UpdateFunctionCode", c.updated)
			e.deployed(stackName, function(`"Code": {"S3Bucket": "current-bucket", "S3Key": "current-key"}, "FunctionName": "my-function"`, "old-path", ""))
			res, err := e.try(t, mode, artifact(t, stackName, function(`"Code": {"S3Bucket": "current-bucket", "S3Key": "new-key"}, "FunctionName": "my-function"`, "new-path", ""), nil), nil)
			wantResult(t, res, err, false, false)
			e.wantCall(t, "UpdateFunctionCode", `{"FunctionName": "my-function"}`)
			e.wantCall(t, "GetFunction", `{"FunctionName": "my-function"}`)
		})
	}
	runModes(t, "calls the updateLambdaConfiguration() API when it receives difference in Description field of a Lambda function", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, function(`"Code": {"S3Bucket": "s3-bucket", "S3Key": "s3-key"}, "FunctionName": "my-function", "Description": "Old Description"`, "asset-path", ""))
		res, err := e.try(t, mode, artifact(t, stackName, function(`"Code": {"S3Bucket": "s3-bucket", "S3Key": "s3-key"}, "FunctionName": "my-function", "Description": "New Description"`, "asset-path", ""), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateFunctionConfiguration", `{"FunctionName": "my-function", "Description": "New Description"}`)
	})
	runModes(t, "calls the updateLambdaConfiguration() API when a Lambda function Description is changed to an empty string", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, function(`"Code": {"S3Bucket": "s3-bucket", "S3Key": "s3-key"}, "FunctionName": "my-function", "Description": "Old Description"`, "asset-path", ""))
		res, err := e.try(t, mode, artifact(t, stackName, function(`"Code": {"S3Bucket": "s3-bucket", "S3Key": "s3-key"}, "FunctionName": "my-function", "Description": ""`, "asset-path", ""), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateFunctionConfiguration", `{"FunctionName": "my-function", "Description": ""}`)
	})
	runModes(t, "calls the updateLambdaConfiguration() API when it receives difference in Environment field of a Lambda function", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, function(`"Code": {"S3Bucket": "s3-bucket", "S3Key": "s3-key"}, "FunctionName": "my-function", "Environment": {"Variables": {"Key1": "Value1", "Key2": "Value2"}}`, "asset-path", ""))
		res, err := e.try(t, mode, artifact(t, stackName, function(`"Code": {"S3Bucket": "s3-bucket", "S3Key": "s3-key"}, "FunctionName": "my-function", "Environment": {"Variables": {"Key1": "Value1", "Key2": "Value2", "NewKey": "NewValue"}}`, "asset-path", ""), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateFunctionConfiguration", `{"FunctionName": "my-function", "Environment": {"Variables": {"Key1": "Value1", "Key2": "Value2", "NewKey": "NewValue"}}}`)
	})
	runModes(t, "calls both updateLambdaCode() and updateLambdaConfiguration() API when it receives both code and configuration change", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, function(`"Code": {"S3Bucket": "current-bucket", "S3Key": "current-key"}, "FunctionName": "my-function", "Description": "Old Description"`, "asset-path", ""))
		res, err := e.try(t, mode, artifact(t, stackName, function(`"Code": {"S3Bucket": "new-bucket", "S3Key": "new-key"}, "FunctionName": "my-function", "Description": "New Description"`, "asset-path", ""), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateFunctionConfiguration", `{"FunctionName": "my-function", "Description": "New Description"}`)
		e.wantCall(t, "UpdateFunctionCode", `{"FunctionName": "my-function", "S3Bucket": "new-bucket", "S3Key": "new-key"}`)
	})
	runModes(t, "Lambda hotswap works properly with changes of environment variables and description with tokens", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		bus := `"EventBus": {"Type": "AWS::Events::EventBus", "Properties": {"Name": "my-event-bus"}}`
		props := func(value string) string {
			return `"Code": {"S3Bucket": "s3-bucket", "S3Key": "s3-key"}, "FunctionName": "my-function", "Environment": {"Variables": {"token": {"Fn::GetAtt": ["EventBus", "Arn"]}, "literal": "` + value + `"}}, "Description": {"Fn::Join": ["", ["` + value + `", {"Fn::GetAtt": ["EventBus", "Arn"]}]]}`
		}
		e.deployed(stackName, function(props("oldValue"), "asset-path", bus))
		e.resources(stackName, summary("EventBus", "AWS::Events::EventBus", "my-event-bus"))
		res, err := e.try(t, mode, artifact(t, stackName, function(props("newValue"), "asset-path", bus), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateFunctionConfiguration", `{"FunctionName": "my-function", "Environment": {"Variables": {"token": "arn:swa:events:here:123456789012:event-bus/my-event-bus", "literal": "newValue"}}, "Description": "newValuearn:swa:events:here:123456789012:event-bus/my-event-bus"}`)
	})
	runModes(t, "S3ObjectVersion is hotswappable", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, function(`"Code": {"S3Key": "current-key", "S3ObjectVersion": "current-obj"}, "FunctionName": "my-function"`, "", ""))
		res, err := e.try(t, mode, artifact(t, stackName, function(`"Code": {"S3Key": "new-key", "S3ObjectVersion": "new-obj"}, "FunctionName": "my-function"`, "", ""), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateFunctionCode", `{"FunctionName": "my-function", "S3Key": "new-key", "S3ObjectVersion": "new-obj"}`)
	})
}

func TestLambdaFunctionsDockerUpstream(t *testing.T) {
	image := func(e *env, t *testing.T) (string, string) {
		e.f.On("UpdateFunctionCode", `{"PackageType": "Image"}`)
		return function(`"Code": {"ImageUri": "current-image"}, "FunctionName": "my-function"`, "old-path", ""), function(`"Code": {"ImageUri": "new-image"}, "FunctionName": "my-function"`, "new-path", "")
	}
	runModes(t, "calls the updateLambdaCode() API when it receives only a code difference in a Lambda function", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		old, updated := image(e, t)
		e.deployed(stackName, old)
		res, err := e.try(t, mode, artifact(t, stackName, updated, nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateFunctionCode", `{"FunctionName": "my-function", "ImageUri": "new-image"}`)
	})
	runModes(t, "calls the waiter with a delay of 5", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		old, updated := image(e, t)
		e.deployed(stackName, old)
		res, err := e.try(t, mode, artifact(t, stackName, updated, nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "GetFunction", `{"FunctionName": "my-function"}`)
	})
	runModes(t, "throws error in case of timeout", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		old, updated := image(e, t)
		e.f.OnError("GetFunction", 404, `{"__type": "ResourceNotFoundException", "Message": "The function with name foo cannot be found."}`)
		e.deployed(stackName, old)
		start := time.Now()
		_, err := e.try(t, mode, artifact(t, stackName, updated, nil), nil)
		wantErrorContaining(t, err, "[lambda] Resource is not in the expected state due to waiter status: TIMEOUT. Waiter has timed out. Observed responses:\n  - 404: The function with name foo cannot be found. (")
		if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Code != "HotswapWaiterFailed" {
			t.Errorf("Try() error = %#v, want Code HotswapWaiterFailed", err)
		}
		if waited := time.Since(start); waited > functionUpdateMaxWait {
			t.Errorf("waited %v, want at most %v", waited, functionUpdateMaxWait)
		}
	})
}

func TestLambdaFunctionsInlineUpstream(t *testing.T) {
	inline := func(code, runtime string) string {
		return function(`"Code": {"ZipFile": "`+code+`"}, "Runtime": "`+runtime+`", "FunctionName": "my-function"`, "", "")
	}
	for _, c := range []struct{ name, runtime, old, updated, file string }{
		{"calls the updateLambdaCode() API when it receives only a code difference in a Lambda function (Inline Node.js code)", "nodejs22.x", "exports.handler = () => {return true}", "exports.handler = () => {return false}", "index.js"},
		{"calls the updateLambdaCode() API when it receives only a code difference in a Lambda function (Inline Python code)", "python3.9", `def handler(event, context):\n return True`, `def handler(event, context):\n return False`, "index.py"},
	} {
		runModes(t, c.name, func(t *testing.T, e *env, mode iohost.HotswapMode) {
			e.deployed(stackName, inline(c.old, c.runtime))
			res, err := e.try(t, mode, artifact(t, stackName, inline(c.updated, c.runtime), nil), nil)
			wantResult(t, res, err, false, false)
			calls := e.serviceCalls(t, "UpdateFunctionCode")
			if len(calls) != 1 || calls[0]["FunctionName"] != "my-function" {
				t.Fatalf("UpdateFunctionCode calls = %v, want one of my-function", calls)
			}
			// The zip holds the one file, as upstream's zipString writes it.
			var b []byte
			if err := json.Unmarshal([]byte(e.f.CallsTo("UpdateFunctionCode")[0].Body), &struct{ ZipFile *[]byte }{&b}); err != nil {
				t.Fatal(err)
			}
			r, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
			if err != nil {
				t.Fatal(err)
			}
			if len(r.File) != 1 || r.File[0].Name != c.file || r.File[0].Mode().Perm() != 0o664 || r.File[0].Method != zip.Deflate {
				t.Fatalf("zip entries = %+v, want %s alone, rw-rw-r--, deflated", r.File, c.file)
			}
			rc, err := r.File[0].Open()
			if err != nil {
				t.Fatal(err)
			}
			got, _ := io.ReadAll(rc)
			if want := strings.ReplaceAll(c.updated, `\n`, "\n"); string(got) != want {
				t.Errorf("zipped code = %q, want %q", got, want)
			}
		})
	}
	runModes(t, "throw a CfnEvaluationException when it receives an unsupported function runtime", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, inline("def handler(event:, context:) true end", "ruby2.7"))
		_, err := e.try(t, mode, artifact(t, stackName, inline("def handler(event:, context:) false end", "ruby2.7"), nil), nil)
		wantErrorContaining(t, err, "runtime ruby2.7 is unsupported, only node.js and python runtimes are currently supported.")
		if !IsEvaluationError(err) {
			t.Errorf("Try() error = %v, want an evaluation error", err)
		}
	})
}

func TestLambdaVersionsAliasesUpstream(t *testing.T) {
	fn := func(key string) string {
		return `"Func": {"Type": "AWS::Lambda::Function", "Properties": {"Code": {"S3Bucket": "current-bucket", "S3Key": "` + key + `"}, "FunctionName": "my-function"}}`
	}
	version := func(id string) string {
		return `"` + id + `": {"Type": "AWS::Lambda::Version", "Properties": {"FunctionName": {"Ref": "Func"}}}`
	}
	alias := func(versionID string) string {
		return `"Alias": {"Type": "AWS::Lambda::Alias", "Properties": {"FunctionName": {"Ref": "Func"}, "FunctionVersion": {"Fn::GetAtt": ["` + versionID + `", "Version"]}, "Name": "dev"}}`
	}
	runModes(t, "hotswaps a Version if it points to a changed Function, even if it itself is unchanged", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, `{"Resources": {`+fn("current-key")+`, `+version("Version")+`}}`)
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {`+fn("new-key")+`, `+version("Version")+`}}`, nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "PublishVersion", `{"FunctionName": "my-function"}`)
	})
	runModes(t, "hotswaps a Version if it points to a changed Function, even if it itself is replaced", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, `{"Resources": {`+fn("current-key")+`, `+version("Version1")+`}}`)
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {`+fn("new-key")+`, `+version("Version2")+`}}`, nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "PublishVersion", `{"FunctionName": "my-function"}`)
	})
	runModes(t, "hotswaps a Version and an Alias if the Function they point to changed", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.f.On("PublishVersion", `{"Version": "v2"}`)
		e.deployed(stackName, `{"Resources": {`+fn("current-key")+`, `+version("Version1")+`, `+alias("Version1")+`}}`)
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {`+fn("new-key")+`, `+version("Version2")+`, `+alias("Version2")+`}}`, nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateAlias", `{"FunctionName": "my-function", "FunctionVersion": "v2", "Name": "dev"}`)
	})
}

func TestLambdaRules(t *testing.T) {
	run(t, "the wait reads GetFunction until the function's last update is successful, from 1 s apart", func(t *testing.T, e *env) {
		var reads []time.Time
		e.f.Handle("GetFunction", func(awsfake.Call) awsfake.Response {
			reads = append(reads, time.Now())
			status := "InProgress"
			if len(reads) == 3 {
				status = "Successful"
			}
			return awsfake.Response{Status: 200, Body: `{"Configuration": {"LastUpdateStatus": "` + status + `"}}`}
		})
		e.deployed(stackName, function(`"Code": {"S3Bucket": "b", "S3Key": "old"}, "FunctionName": "my-function"`, "", ""))
		res, err := e.try(t, iohost.HotswapOnly, artifact(t, stackName, function(`"Code": {"S3Bucket": "b", "S3Key": "new"}, "FunctionName": "my-function"`, "", ""), nil), nil)
		wantResult(t, res, err, false, false)
		if len(reads) != 3 {
			t.Fatalf("GetFunction reads = %d, want 3", len(reads))
		}
		for i := 1; i < len(reads); i++ {
			if d := reads[i].Sub(reads[i-1]); d < functionUpdateMinDelay || d > functionUpdateMaxDelay {
				t.Errorf("delay %d = %v, want between %v and %v", i, d, functionUpdateMinDelay, functionUpdateMaxDelay)
			}
		}
	})
	run(t, "a function whose last update failed fails the hotswap with Code HotswapWaiterFailed", func(t *testing.T, e *env) {
		e.f.On("GetFunction", `{"Configuration": {"LastUpdateStatus": "Failed"}}`)
		e.deployed(stackName, function(`"Code": {"S3Bucket": "b", "S3Key": "old"}, "FunctionName": "my-function"`, "", ""))
		_, err := e.try(t, iohost.HotswapOnly, artifact(t, stackName, function(`"Code": {"S3Bucket": "b", "S3Key": "new"}, "FunctionName": "my-function"`, "", ""), nil), nil)
		if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Code != "HotswapWaiterFailed" || e.Msg != "[lambda] Resource is not in the expected state due to waiter status: FAILURE. Observed responses:\n  - 200: OK (1)" {
			t.Errorf("Try() error = %#v, want Code HotswapWaiterFailed with the failure", err)
		}
	})
	run(t, "the function, its versions and the resources referring to them are the operation's resources, in that order", func(t *testing.T, e *env) {
		template := func(key string) string {
			return `{"Resources": {"Func": {"Type": "AWS::Lambda::Function", "Properties": {"Code": {"S3Bucket": "b", "S3Key": "` + key + `"}, "FunctionName": "my-function"}}, "Version": {"Type": "AWS::Lambda::Version", "Properties": {"FunctionName": {"Ref": "Func"}}}, "Alias": {"Type": "AWS::Lambda::Alias", "Properties": {"FunctionName": {"Ref": "Func"}, "FunctionVersion": {"Fn::GetAtt": ["Version", "Version"]}, "Name": "live"}}}}`
		}
		e.deployed(stackName, template("old"))
		res, err := e.try(t, iohost.HotswapOnly, artifact(t, stackName, template("new"), nil), nil)
		wantResult(t, res, err, false, false)
		msgs := e.rec.WithCode(iohost.ToolkitI5403.ID)
		if len(msgs) != 1 {
			t.Fatalf("I5403 messages = %d, want 1", len(msgs))
		}
		want := "   ✨ AWS::Lambda::Function 'my-function' hotswapped!\n   ✨ AWS::Lambda::Version for AWS::Lambda::Function 'my-function' hotswapped!\n   ✨ AWS::Lambda::Alias 'live' for AWS::Lambda::Function 'my-function' hotswapped!"
		if msgs[0].Text != want {
			t.Errorf("I5403 = %q, want %q", msgs[0].Text, want)
		}
		change, _ := msgs[0].Data.(iohost.HotswappableChange)
		var ids []string
		for _, r := range change.Resources {
			ids = append(ids, r.LogicalID)
		}
		if !slices.Equal(ids, []string{"Func", "Version", "Alias"}) {
			t.Errorf("resources = %v, want Func, Version, Alias", ids)
		}
		e.wantCall(t, "UpdateAlias", `{"FunctionName": "my-function", "Name": "live"}`)
	})
	run(t, "the environment is decoded into Lambda's input, an unknown member dropped", func(t *testing.T, e *env) {
		template := func(value string) string {
			return function(`"Code": {"S3Bucket": "b", "S3Key": "k"}, "FunctionName": "my-function", "Environment": {"Variables": {"A": `+value+`}, "Unknown": 1}`, "", "")
		}
		e.deployed(stackName, template(`"old"`))
		res, err := e.try(t, iohost.HotswapOnly, artifact(t, stackName, template(`"new"`), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "UpdateFunctionConfiguration", `{"FunctionName": "my-function", "Environment": {"Variables": {"A": "new"}}}`)
		if calls := e.serviceCalls(t, "UpdateFunctionConfiguration"); len(calls) != 1 || strings.Contains(jsonOf(calls[0]["Environment"]), "Unknown") {
			t.Errorf("UpdateFunctionConfiguration calls = %v, want one without the unknown member", calls)
		}
	})
	run(t, "an environment value that isn't text fails the operation before it is sent", func(t *testing.T, e *env) {
		template := func(value string) string {
			return function(`"Code": {"S3Bucket": "b", "S3Key": "k"}, "FunctionName": "my-function", "Environment": {"Variables": {"A": `+value+`}}`, "", "")
		}
		e.deployed(stackName, template(`"old"`))
		_, err := e.try(t, iohost.HotswapOnly, artifact(t, stackName, template(`1`), nil), nil)
		wantErrorContaining(t, err, "[lambda] the template's value doesn't fit the API's input")
		e.wantNoCall(t, "UpdateFunctionConfiguration")
	})
	run(t, "a change to an alias's other properties can't be hotswapped", func(t *testing.T, e *env) {
		alias := func(desc string) string {
			return `{"Resources": {"Alias": {"Type": "AWS::Lambda::Alias", "Properties": {"FunctionName": "f", "FunctionVersion": "1", "Name": "live", "Description": "` + desc + `"}}}}`
		}
		e.deployed(stackName, alias("old"))
		res, err := e.try(t, iohost.HotswapFallBack, artifact(t, stackName, alias("new"), nil), nil)
		wantResult(t, res, err, true, false)
	})
}
