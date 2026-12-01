// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package hotswap

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"
	"golang.org/x/sync/errgroup"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/jsonjs"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The resource types of Lambda's detector.
const (
	lambdaFunction = "AWS::Lambda::Function"
	lambdaVersion  = "AWS::Lambda::Version"
	lambdaAlias    = "AWS::Lambda::Alias"
)

// The waits for a function to finish updating: upstream's, 1 s growing to 10 s, for at most 600 s.
const (
	functionUpdateMinDelay = 1 * time.Second
	functionUpdateMaxDelay = 10 * time.Second
	functionUpdateMaxWait  = 600 * time.Second
)

// lambdaDetector hotswaps a change to a Lambda function's Code, Environment or Description: upstream's isHotswappableLambdaFunctionChange.
//
// Changes to a version are ignored, since a new version is published when the function it refers to is hotswapped, and of an alias only those to properties other than FunctionVersion are reported, since an alias is updated with its function.
// A function's code is updated, and then its configuration, each waited for until the function has finished updating; then, when a version refers to the function, a version is published, and every resource that refers to such a version is updated as an alias to it.
// A function whose name can't be found, or whose inline code's runtime is empty, isn't hotswapped, and nor is its change rejected.
func lambdaDetector(ctx context.Context, logicalID string, c *resourceChange, ev *evaluator) ([]operation, []rejection, error) {
	switch c.resourceType() {
	case lambdaVersion:
		return nil, nil, nil
	case lambdaAlias:
		return nil, classifyChanges(c, []string{"FunctionVersion"}).reportUnhotswappable(), nil
	case lambdaFunction:
	default:
		return nil, nil, nil
	}

	cc := classifyChanges(c, []string{"Code", "Environment", "Description"})
	rejected := cc.reportUnhotswappable()
	name, err := ev.establishResourcePhysicalName(ctx, logicalID, member(c.diff.New, "Properties", "FunctionName"))
	if err != nil {
		return nil, nil, err
	}
	if !truthy(name) || len(cc.hotswappable) == 0 {
		return nil, rejected, nil
	}
	functionName := cfntemplate.ToString(name)
	fc, err := evaluateFunctionChange(ctx, c, cc.hotswappable, member(c.diff.New, "Properties", "Runtime"), ev)
	if err != nil || fc == nil {
		return nil, rejected, err
	}
	dependants, err := dependantResources(ctx, logicalID, functionName, ev)
	if err != nil {
		return nil, nil, err
	}

	op := operation{
		service: "lambda",
		change: iohost.HotswappableChange{
			Cause:     c.payload(),
			Resources: append([]iohost.AffectedResource{{LogicalID: logicalID, ResourceType: lambdaFunction, PhysicalName: functionName, Metadata: ev.metadataFor(logicalID)}}, dependants...),
		},
		apply: func(ctx context.Context, cfg aws.Config) error {
			client := lambda.NewFromConfig(cfg)
			if fc.code != nil {
				code := fc.code
				if _, err := client.UpdateFunctionCode(ctx, &lambda.UpdateFunctionCodeInput{FunctionName: aws.String(functionName), S3Bucket: code.s3Bucket, S3Key: code.s3Key, ImageUri: code.imageURI, ZipFile: code.zip, S3ObjectVersion: code.s3ObjectVersion}); err != nil {
					return err
				}
				if err := waitForFunctionUpdated(ctx, client, functionName); err != nil {
					return err
				}
			}
			if fc.configuration != nil {
				in := &lambda.UpdateFunctionConfigurationInput{FunctionName: aws.String(functionName), Description: fc.configuration.description, Environment: fc.configuration.environment}
				if _, err := client.UpdateFunctionConfiguration(ctx, in); err != nil {
					return err
				}
				if err := waitForFunctionUpdated(ctx, client, functionName); err != nil {
					return err
				}
			}
			var aliases []iohost.AffectedResource
			hasVersion := false
			for _, d := range dependants {
				switch d.ResourceType {
				case lambdaVersion:
					hasVersion = true
				case lambdaAlias:
					aliases = append(aliases, d)
				}
			}
			// Only a function with a version referring to it has anything to publish.
			if !hasVersion {
				return nil
			}
			published, err := client.PublishVersion(ctx, &lambda.PublishVersionInput{FunctionName: aws.String(functionName)})
			if err != nil {
				return err
			}
			// The aliases are updated at once, each to its end.
			var g errgroup.Group
			for _, a := range aliases {
				g.Go(func() error {
					_, err := client.UpdateAlias(ctx, &lambda.UpdateAliasInput{FunctionName: aws.String(functionName), Name: aws.String(a.PhysicalName), FunctionVersion: published.Version})
					return err
				})
			}
			return g.Wait()
		},
	}
	return []operation{op}, rejected, nil
}

// functionChange is what hotswapping a function updates: its code, its configuration, or both: upstream's LambdaFunctionChange.
type functionChange struct {
	code          *functionCode
	configuration *functionConfiguration
}

// functionCode is a function's new code, each part nil where the template doesn't set it: upstream's LambdaFunctionCode.
type functionCode struct {
	s3Bucket, s3Key, s3ObjectVersion, imageURI *string
	zip                                        []byte
}

// functionConfiguration is a function's new configuration: upstream's LambdaFunctionConfigurations.
type functionConfiguration struct {
	description *string
	environment *lambdatypes.Environment
}

// evaluateFunctionChange evaluates the new values of the function's properties named in hotswappable, which are Code, Environment and Description, against the deployed stack: upstream's evaluateLambdaFunctionProps.
// It returns nil when there is nothing to update, or when the function's code is inline and its runtime, the template's runtime evaluated, is empty.
// Inline code is zipped as index.js for a Node.js runtime and index.py for a Python one, and any other runtime is an [*EvaluationError].
func evaluateFunctionChange(ctx context.Context, c *resourceChange, hotswappable []string, runtime any, ev *evaluator) (*functionChange, error) {
	// Only the new values are read: the old ones may refer to parameters that no longer exist, and a changed Code has all its parts in its new value.
	var fc functionChange
	for _, name := range hotswappable {
		d, _ := c.updates.Get(name)
		switch name {
		case "Code":
			code := &functionCode{}
			newCode, _ := d.New.(*cfntemplate.Object)
			for _, part := range orderedKeys(newCode) {
				expr, _ := newCode.Get(part)
				var target **string
				switch part {
				case "S3Bucket":
					target = &code.s3Bucket
				case "S3Key":
					target = &code.s3Key
				case "S3ObjectVersion":
					target = &code.s3ObjectVersion
				case "ImageUri":
					target = &code.imageURI
				case "ZipFile":
					source, err := ev.evaluate(ctx, expr)
					if err != nil {
						return nil, err
					}
					rt, err := ev.evaluate(ctx, runtime)
					if err != nil {
						return nil, err
					}
					if !truthy(rt) {
						return nil, nil
					}
					ext, err := codeFileExtension(cfntemplate.ToString(rt))
					if err != nil {
						return nil, err
					}
					if code.zip, err = zipString("index."+ext, textOf(source)); err != nil {
						return nil, err
					}
					continue
				default:
					continue
				}
				v, err := ev.evaluate(ctx, expr)
				if err != nil {
					return nil, err
				}
				*target = stringOrNil(v)
			}
			fc.code = code
		case "Description":
			v, err := ev.evaluate(ctx, d.New)
			if err != nil {
				return nil, err
			}
			// An empty description is a change, so the description is set whenever the template has one.
			if !d.HasNew {
				continue
			}
			if fc.configuration == nil {
				fc.configuration = &functionConfiguration{}
			}
			fc.configuration.description = stringOrNil(v)
		case "Environment":
			v, err := ev.evaluate(ctx, d.New)
			if err != nil {
				return nil, err
			}
			// An environment the template no longer sets updates nothing.
			if !truthy(v) {
				continue
			}
			if fc.configuration == nil {
				fc.configuration = &functionConfiguration{}
			}
			fc.configuration.environment = environmentOf(v)
		default:
			return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "UnexpectedHotswapProperty", Msg: "while apply()ing, found a property that cannot be hotswapped. Please report this at github.com/aws/aws-cdk/issues/new/choose"}
		}
	}
	if fc.code == nil && fc.configuration == nil {
		return nil, nil
	}
	return &fc, nil
}

// environmentOf returns a function's Environment, evaluated, as Lambda's API takes it: its Variables, each written as text.
func environmentOf(v any) *lambdatypes.Environment {
	env := &lambdatypes.Environment{}
	vars, ok := member(v, "Variables").(*cfntemplate.Object)
	if !ok {
		return env
	}
	env.Variables = map[string]string{}
	for _, k := range vars.Keys() {
		x, _ := vars.Get(k)
		env.Variables[k] = textOf(x)
	}
	return env
}

// waitForFunctionUpdated waits until the function has finished updating, as Lambda's FunctionUpdatedV2 waiter does: until GetFunction reports its last update Successful, or Failed, for at most 600 s.
// A function can't be updated again until its last update has finished, which takes about a second for a function outside a VPC, and up to minutes for one in a VPC or from a container image.
func waitForFunctionUpdated(ctx context.Context, client *lambda.Client, functionName string) error {
	return waitFor(ctx, functionUpdateMinDelay, functionUpdateMaxDelay, functionUpdateMaxWait, func(ctx context.Context) (waiterState, error) {
		out, err := client.GetFunction(ctx, &lambda.GetFunctionInput{FunctionName: aws.String(functionName)})
		if err != nil {
			return "", err
		}
		var status lambdatypes.LastUpdateStatus
		if out.Configuration != nil {
			status = out.Configuration.LastUpdateStatus
		}
		switch status {
		case lambdatypes.LastUpdateStatusSuccessful:
			return waiterSuccess, nil
		case lambdatypes.LastUpdateStatusFailed:
			return waiterFailure, nil
		}
		return waiterRetry, nil
	})
}

// codeFileExtension returns the extension of the file inline code is zipped as, for the runtime: js for Node.js and py for Python, the only runtimes inline code supports.
func codeFileExtension(runtime string) (string, error) {
	switch {
	case strings.HasPrefix(runtime, "node"):
		return "js", nil
	case strings.HasPrefix(runtime, "python"):
		return "py", nil
	}
	return "", evaluationError("runtime %s is unsupported, only node.js and python runtimes are currently supported.", runtime)
}

// dependantResources returns the versions that refer to the function with the logical ID, then the resources that refer to those versions, taken for its aliases, each named with its Name evaluated: upstream's dependantResources.
func dependantResources(ctx context.Context, logicalID, functionName string, ev *evaluator) ([]iohost.AffectedResource, error) {
	var versions, aliases []iohost.AffectedResource
	for _, v := range ev.findReferencesTo(logicalID) {
		if v.resourceType() != lambdaVersion {
			continue
		}
		versions = append(versions, iohost.AffectedResource{LogicalID: v.logicalID, ResourceType: lambdaVersion, Description: fmt.Sprintf("%s for %s '%s'", lambdaVersion, lambdaFunction, functionName), Metadata: ev.metadataFor(v.logicalID)})
		for _, a := range ev.findReferencesTo(v.logicalID) {
			n, err := ev.evaluate(ctx, member(a.resource, "Properties", "Name"))
			if err != nil {
				return nil, err
			}
			name := textOf(n)
			aliases = append(aliases, iohost.AffectedResource{LogicalID: a.logicalID, ResourceType: a.resourceType(), PhysicalName: name, Description: fmt.Sprintf("%s '%s' for %s '%s'", a.resourceType(), name, lambdaFunction, functionName), Metadata: ev.metadataFor(a.logicalID)})
		}
	}
	return append(versions, aliases...), nil
}

// zipEpoch is 1980-01-01 00:00 as a DOS date, the date upstream's zipString gives its entry.
const zipEpoch = 0x21

// zipString returns a zip of one file, name, holding content, as upstream's zipString makes it: deflated, with the mode rw-rw-r--, dated 1980-01-01 00:00 with no extended timestamp.
func zipString(name, content string) ([]byte, error) {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	// Setting Modified instead would add an extended-timestamp field, which upstream's zip doesn't have.
	//lint:ignore SA1019 the DOS date and time are the only way to date an entry without the extended-timestamp field.
	h := &zip.FileHeader{Name: name, Method: zip.Deflate, ModifiedDate: zipEpoch}
	h.SetMode(0o664)
	f, err := w.CreateHeader(h)
	if err != nil {
		return nil, err
	}
	if _, err := f.Write([]byte(content)); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// truthy reports whether a template value is truthy, as JavaScript has it: anything but null, false, 0, NaN and the empty string.
func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case float64:
		return v != 0 && !math.IsNaN(v)
	case string:
		return v != ""
	}
	return true
}

// textOf returns a template value as text: JavaScript's String of it, and the empty string for null.
func textOf(v any) string {
	if v == nil {
		return ""
	}
	return cfntemplate.ToString(v)
}

// stringOrNil returns a template value as text for an API's input, or nil for null.
func stringOrNil(v any) *string {
	if v == nil {
		return nil
	}
	return aws.String(cfntemplate.ToString(v))
}

// orderedKeys returns an object's keys in the order JavaScript enumerates them, or none for nil.
func orderedKeys(o *cfntemplate.Object) []string {
	if o == nil {
		return nil
	}
	return jsonjs.Order(o.Keys())
}
