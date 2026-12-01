// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package hotswap

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/appsync"
	appsynctypes "github.com/aws/aws-sdk-go-v2/service/appsync/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The resource types of AppSync's detector.
const (
	appSyncResolver = "AWS::AppSync::Resolver"
	appSyncFunction = "AWS::AppSync::FunctionConfiguration"
	appSyncSchema   = "AWS::AppSync::GraphQLSchema"
	appSyncAPIKey   = "AWS::AppSync::ApiKey"
)

// appSyncHotswappable are the properties of AppSync's resources that can be hotswapped.
var appSyncHotswappable = []string{"RequestMappingTemplate", "RequestMappingTemplateS3Location", "ResponseMappingTemplate", "ResponseMappingTemplateS3Location", "Code", "CodeS3Location", "Definition", "DefinitionS3Location", "Expires"}

// The retries of an AppSync function's update that fails with ConcurrentModificationException, which updating several functions, or a function and the schema, at once gives: 6, from 1 s, doubling.
const (
	functionUpdateRetries = 6
	functionUpdateBackOff = time.Second
)

// schemaPollInterval is how often a schema's creation is read until it finishes.
const schemaPollInterval = time.Second

// appSyncDetector hotswaps a change to an AppSync resolver's, function's or schema's mapping templates, code or definition, or an API key's expiry: upstream's isHotswappableAppSyncChange.
//
// The resource's deployed properties, with the new values of those that can be hotswapped, are evaluated when the update is applied, each S3 location replaced by the object it names; a resolver is updated with UpdateResolver, a function, found by name with ListFunctions, with UpdateFunction, retried on ConcurrentModificationException, a schema with StartSchemaCreation, waited for until it finishes, and an API key with UpdateApiKey.
// A resource whose physical name can't be found isn't hotswapped, and nor is its change rejected.
func appSyncDetector(ctx context.Context, logicalID string, c *resourceChange, ev *evaluator) ([]operation, []rejection, error) {
	resourceType := c.resourceType()
	switch resourceType {
	case appSyncResolver, appSyncFunction, appSyncSchema, appSyncAPIKey:
	default:
		return nil, nil, nil
	}
	cc := classifyChanges(c, appSyncHotswappable)
	rejected := cc.reportUnhotswappable()
	if len(cc.hotswappable) == 0 {
		return nil, rejected, nil
	}
	var nameInTemplate any
	if resourceType == appSyncFunction {
		nameInTemplate = member(c.diff.New, "Properties", "Name")
	}
	arn, err := ev.establishResourcePhysicalName(ctx, logicalID, nameInTemplate)
	if err != nil {
		return nil, nil, err
	}
	var physicalName string
	if truthy(arn) {
		physicalName = cfntemplate.ToString(arn)
		// A resolver's ARN is arn:<partition>:appsync:<region>:<account>:apis/<api>/types/<type>/resolvers/<field>, named <type>.<field>.
		if resourceType == appSyncResolver {
			physicalName = arnPart(physicalName, "/", 3) + "." + arnPart(physicalName, "/", 5)
		}
	}
	if physicalName == "" {
		return nil, rejected, nil
	}

	op := operation{
		service: "appsync",
		change:  iohost.HotswappableChange{Cause: c.payload(), Resources: []iohost.AffectedResource{{LogicalID: logicalID, ResourceType: resourceType, PhysicalName: physicalName, Metadata: ev.metadataFor(logicalID)}}},
		apply: func(ctx context.Context, cfg aws.Config) error {
			props, err := appSyncProperties(ctx, c, ev, cfg)
			if err != nil {
				return err
			}
			client := appsync.NewFromConfig(cfg)
			switch resourceType {
			case appSyncResolver:
				in := &appsync.UpdateResolverInput{}
				if err := decodeInput(props, in); err != nil {
					return err
				}
				_, err := client.UpdateResolver(ctx, in)
				return err
			case appSyncFunction:
				// A function version applies only to mapping templates, and a runtime only to code.
				if code, _ := props.Get("Code"); truthy(code) {
					props.Delete("FunctionVersion")
				} else {
					props.Delete("Runtime")
				}
				in := &appsync.UpdateFunctionInput{}
				if err := decodeInput(props, in); err != nil {
					return err
				}
				id, err := functionID(ctx, client, in.ApiId, physicalName)
				if err != nil {
					return err
				}
				in.FunctionId = id
				return updateFunction(ctx, client, in)
			case appSyncSchema:
				// The definition is the API's blob, which takes the schema's text as it is rather than as base64.
				definition, hasDefinition := props.Get("Definition")
				props.Delete("Definition")
				in := &appsync.StartSchemaCreationInput{}
				if err := decodeInput(props, in); err != nil {
					return err
				}
				if hasDefinition && definition != nil {
					in.Definition = []byte(cfntemplate.ToString(definition))
				}
				return createSchema(ctx, client, in)
			}
			in := &appsync.UpdateApiKeyInput{}
			if err := decodeInput(props, in); err != nil {
				return err
			}
			// The key's ID is optional in the template but required by the API, so it is taken from the key's ARN, arn:<partition>:appsync:<region>:<account>:apis/<api>/apikeys/<id>.
			if aws.ToString(in.Id) == "" {
				if parts := strings.Split(physicalName, "/"); len(parts) == 4 {
					in.Id = aws.String(parts[3])
				}
			}
			_, err = client.UpdateApiKey(ctx, in)
			return err
		},
	}
	return []operation{op}, rejected, nil
}

// appSyncProperties returns the resource's deployed properties with the new values of those that can be hotswapped, evaluated, each S3 location replaced by the text of the object it names.
func appSyncProperties(ctx context.Context, c *resourceChange, ev *evaluator, cfg aws.Config) (*cfntemplate.Object, error) {
	props := &cfntemplate.Object{}
	if old, ok := member(c.diff.Old, "Properties").(*cfntemplate.Object); ok {
		for _, k := range old.Keys() {
			v, _ := old.Get(k)
			props.Set(k, v)
		}
	}
	for _, name := range appSyncHotswappable {
		props.Delete(name)
		if v := member(c.diff.New, "Properties", name); v != nil {
			props.Set(name, v)
		}
	}
	evaluated, err := ev.evaluate(ctx, props)
	if err != nil {
		return nil, err
	}
	out := evaluated.(*cfntemplate.Object)
	for _, inline := range []string{"RequestMappingTemplate", "ResponseMappingTemplate", "Definition", "Code"} {
		location, _ := out.Get(inline + "S3Location")
		if !truthy(location) {
			continue
		}
		text, err := fetchFromS3(ctx, cfg, cfntemplate.ToString(location))
		if err != nil {
			return nil, err
		}
		out.Set(inline, text)
		out.Delete(inline + "S3Location")
	}
	return out, nil
}

// fetchFromS3 returns the text of the object at an s3://<bucket>/<key> URL.
func fetchFromS3(ctx context.Context, cfg aws.Config, url string) (string, error) {
	parts := strings.Split(url, "/")
	if len(parts) < 3 {
		return "", fmt.Errorf("not an S3 URL: %s", url)
	}
	out, err := s3.NewFromConfig(cfg, awsauth.S3Options).GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(parts[2]), Key: aws.String(strings.Join(parts[3:], "/"))})
	if err != nil {
		return "", err
	}
	defer out.Body.Close()
	b, err := io.ReadAll(out.Body)
	return string(b), err
}

// functionID returns the ID of the API's function named name, from every page of ListFunctions, or nil when there is none.
func functionID(ctx context.Context, client *appsync.Client, apiID *string, name string) (*string, error) {
	pages := appsync.NewListFunctionsPaginator(client, &appsync.ListFunctionsInput{ApiId: apiID})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, f := range page.Functions {
			if aws.ToString(f.Name) == name {
				return f.FunctionId, nil
			}
		}
	}
	return nil, nil
}

// updateFunction updates the function, retrying a ConcurrentModificationException up to 6 times, from 1 s apart, doubling.
func updateFunction(ctx context.Context, client *appsync.Client, in *appsync.UpdateFunctionInput) error {
	backOff := functionUpdateBackOff
	for retries := functionUpdateRetries; ; retries-- {
		_, err := client.UpdateFunction(ctx, in)
		if _, ok := errors.AsType[*appsynctypes.ConcurrentModificationException](err); !ok || retries == 0 {
			return err
		}
		if err := sleep(ctx, backOff); err != nil {
			return err
		}
		backOff *= 2
	}
}

// createSchema starts the schema's creation and reads its status every second until it is neither PROCESSING nor DELETING, failing with Code "SchemaCreationFailed" when it is FAILED.
func createSchema(ctx context.Context, client *appsync.Client, in *appsync.StartSchemaCreationInput) error {
	started, err := client.StartSchemaCreation(ctx, in)
	if err != nil {
		return err
	}
	status, details := started.Status, ""
	for status == appsynctypes.SchemaStatusProcessing || status == appsynctypes.SchemaStatusDeleting {
		if err := sleep(ctx, schemaPollInterval); err != nil {
			return err
		}
		out, err := client.GetSchemaCreationStatus(ctx, &appsync.GetSchemaCreationStatusInput{ApiId: in.ApiId})
		if err != nil {
			return err
		}
		status, details = out.Status, aws.ToString(out.Details)
	}
	if status == appsynctypes.SchemaStatusFailed {
		if details == "" {
			details = "Schema creation has failed."
		}
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "SchemaCreationFailed", Msg: details}
	}
	return nil
}
