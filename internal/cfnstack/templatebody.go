// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfnstack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
)

// LargeTemplateSize is the size, in bytes, of the largest template [BodyParameter] passes as a body; a larger one is uploaded to S3 and passed by URL.
// It is CloudFormation's limit for TemplateBody.
const LargeTemplateSize = 50 * 1024

// EndpointForCloudFormationEnv names the environment variable that sets the S3 endpoint [RestURL] writes into a template URL, for a CloudFormation that needs one other than AWS's, such as LocalStack's.
// It is one of the process globals the library reads (F.3-D4).
const EndpointForCloudFormationEnv = "AWS_ENDPOINT_URL_S3_FOR_CLOUDFORMATION"

// TemplateBody is how a template is passed to CloudFormation: as the template itself, Body, or as the URL of its copy in S3, URL.
// Exactly one is set.
// It is upstream's TemplateBodyParameter.
type TemplateBody struct {
	Body string
	URL  string
}

// ToolkitInfo is the bootstrap stack of an environment, which [BodyParameter] uploads large templates to.
// *bootstrap.ToolkitInfo satisfies it.
type ToolkitInfo interface {
	// Found reports whether the environment is bootstrapped.
	Found() bool

	// BucketName returns the name of the bootstrap stack's staging bucket.
	BucketName() (string, error)

	// BucketURL returns the staging bucket's URL.
	BucketURL() (string, error)
}

// AssetManifest is the manifest of the assets a deployment publishes before it creates its change set: upstream's AssetManifestBuilder.
type AssetManifest interface {
	// AddFileAsset adds a file asset to publish to one destination, with the given ID.
	// The source's path is relative to the assembly directory.
	AddFileAsset(id string, source cloudassembly.FileSource, destination cloudassembly.FileDestination)
}

// BodyParameter returns how to pass the stack's template to CloudFormation: upstream's makeBodyParameter.
//
//   - A template the assembly has already published, the stack's StackTemplateAssetObjectURL, is passed by its URL, from [RestURL], unless override is set.
//   - Otherwise the template, or override when it is set, is written as YAML, as upstream's toYAML writes it, and passed as the body when it is at most [LargeTemplateSize] bytes.
//   - A larger template is added to manifest, to be uploaded to the bootstrap stack's staging bucket with the key cdk/<stack artifact ID>/<SHA-256 of the YAML>.yml, as the CLI uploads it, and passed by its URL in the bucket.
//     It is published with the role and region of the stack's own template asset, if the assembly publishes one.
//     An override is first written to the assembly directory, beside the stack's template, as <template file>-<SHA-256>.yaml, so that the manifest can name it.
//
// toolkit looks up the environment's bootstrap stack; it is called only for a template too large to pass as a body.
// When the environment isn't bootstrapped, BodyParameter sends an error message saying to bootstrap it and fails with a [cdkerr.KindToolkit] error with code "TemplateTooLargeToDeploy".
// It fails with code "PartitionPlaceholderNotSupported" as [RestURL] does.
//
// Upstream compares the length of the YAML in UTF-16 code units with the limit, so a template with enough characters outside ASCII passes as a body and CloudFormation then rejects it.
// This measures bytes, as CloudFormation does (F.3-D2).
func BodyParameter(ctx context.Context, io *iohelper.Helper, stack *cloudassembly.Stack, env cloudassembly.Environment, manifest AssetManifest, toolkit func(context.Context) (ToolkitInfo, error), override *cfntemplate.Object) (TemplateBody, error) {
	if stack.StackTemplateAssetObjectURL != "" && override == nil {
		u, err := RestURL(stack.StackTemplateAssetObjectURL, env)
		if err != nil {
			return TemplateBody{}, err
		}
		return TemplateBody{URL: u}, nil
	}

	var template any = override
	if override == nil {
		t, err := cfntemplate.ReadTemplateFile(stack.TemplatePath())
		if err != nil {
			return TemplateBody{}, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: fmt.Sprintf("reading the template of stack %s", stack.DisplayName), Err: err}
		}
		template = t
	}
	b, err := cfntemplate.FormatYAML(template)
	if err != nil {
		return TemplateBody{}, fmt.Errorf("writing the template of stack %s as YAML: %w", stack.DisplayName, err)
	}
	if len(b) <= LargeTemplateSize {
		return TemplateBody{Body: string(b)}, nil
	}

	info, err := toolkit(ctx)
	if err != nil {
		return TemplateBody{}, err
	}
	if !info.Found() {
		// Upstream's util.format joins its two arguments with a space.
		if err := io.Errorf(ctx, "The template for stack %q is %dKiB. Templates larger than %dKiB must be uploaded to S3.\nRun the following command in order to setup an S3 bucket in this environment, and then re-deploy:\n\n \t$ cdk bootstrap %s\n", stack.DisplayName, int(math.Round(float64(len(b))/1024)), LargeTemplateSize/1024, env.Name); err != nil {
			return TemplateBody{}, err
		}
		return TemplateBody{}, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "TemplateTooLargeToDeploy", Msg: `Template too large to deploy ("cdk bootstrap" is required)`}
	}
	bucket, err := info.BucketName()
	if err != nil {
		return TemplateBody{}, err
	}
	bucketURL, err := info.BucketURL()
	if err != nil {
		return TemplateBody{}, err
	}

	sum := sha256.Sum256(b)
	hash := hex.EncodeToString(sum[:])
	key := "cdk/" + stack.ID + "/" + hash + ".yml"

	file := stack.TemplateFile
	if override != nil {
		file = stack.TemplateFile + "-" + hash + ".yaml"
		if err := os.WriteFile(filepath.Join(stack.Assembly.Dir, file), b, 0o644); err != nil {
			return TemplateBody{}, fmt.Errorf("writing the template of stack %s: %w", stack.DisplayName, err)
		}
	}

	role, err := templateAssetDestination(stack)
	if err != nil {
		return TemplateBody{}, err
	}
	dest := cloudassembly.FileDestination{AWSDestination: role, BucketName: bucket, ObjectKey: key}
	manifest.AddFileAsset(hash, cloudassembly.FileSource{Path: file}, dest)

	u := bucketURL + "/" + key
	if err := io.Debugf(ctx, "Storing template in S3 at: %s", u); err != nil {
		return TemplateBody{}, err
	}
	return TemplateBody{URL: u}, nil
}

// templateAssetDestination returns the role and region of the first destination of the stack's own template asset, in the asset manifests the stack depends on, or none when the assembly doesn't publish its template: upstream's templateAssetPublishingDestination.
// Placeholders are kept, for the asset publisher to replace.
func templateAssetDestination(stack *cloudassembly.Stack) (cloudassembly.AWSDestination, error) {
	for _, dep := range stack.Dependencies {
		a, ok := dep.(*cloudassembly.AssetManifestArtifact)
		if !ok {
			continue
		}
		m, err := a.ReadManifest()
		if err != nil {
			return cloudassembly.AWSDestination{}, err
		}
		for _, asset := range m.Files.All() {
			if asset.Source.Path != stack.TemplateFile {
				continue
			}
			for _, d := range asset.Destinations.All() {
				return d.AWSDestination, nil
			}
			return cloudassembly.AWSDestination{}, nil
		}
	}
	return cloudassembly.AWSDestination{}, nil
}

var s3URLPattern = regexp.MustCompile(`s3://([^/]+)/(.*)$`)

// RestURL returns the URL of a template published to S3, as CloudFormation takes it: upstream's restUrlFromManifest.
//
// The account and region placeholders in u are replaced with env's.
// An s3://bucket/key URL becomes https://<S3 endpoint for env's region>/bucket/key, in the region's partition, and any other URL is returned as it is.
//
// The endpoint is AWS's, from the SDK's endpoint rules, even when AWS_ENDPOINT_URL_S3 sets another, because CloudFormation is unlikely to reach it.
// [EndpointForCloudFormationEnv] sets the endpoint instead, for a CloudFormation that can.
//
// Upstream means to ignore every configured endpoint, as its comment says, but it sets aside only AWS_ENDPOINT_URL_S3, so the JavaScript SDK still applies AWS_ENDPOINT_URL and the profile's endpoint_url.
// This ignores those too.
//
// A partition placeholder isn't supported, and fails with a [cdkerr.KindToolkit] error with code "PartitionPlaceholderNotSupported".
func RestURL(u string, env cloudassembly.Environment) (string, error) {
	if strings.Contains(u, cloudassembly.PlaceholderPartition) {
		return "", &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "PartitionPlaceholderNotSupported", Msg: "Cannot use '${AWS::Partition}' in the 'stackTemplateAssetObjectUrl' field"}
	}
	u = cloudassembly.ReplacePlaceholders(u, cloudassembly.PlaceholderValues{AccountID: env.Account, Region: env.Region})
	m := s3URLPattern.FindStringSubmatch(u)
	if m == nil {
		return u, nil
	}

	params := s3.EndpointParameters{Region: aws.String(env.Region)}
	if e := os.Getenv(EndpointForCloudFormationEnv); e != "" {
		params.Endpoint = aws.String(e)
	}
	endpoint, err := s3.NewDefaultEndpointResolverV2().ResolveEndpoint(context.Background(), params)
	if err != nil {
		return "", fmt.Errorf("resolving the S3 endpoint for region %s: %w", env.Region, err)
	}
	origin := url.URL{Scheme: endpoint.URI.Scheme, Host: endpoint.URI.Host}
	return origin.String() + "/" + m[1] + "/" + m[2], nil
}
