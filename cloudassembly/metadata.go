// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cloudassembly

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
)

// The metadata entry types upstream defines.
// Constructs may add entries of any other type.
const (
	// MetadataTypeAsset is an asset the stack uses; [MetadataEntry.Asset] decodes it.
	MetadataTypeAsset = "aws:cdk:asset"

	// MetadataTypeInfo is an informational annotation; [MetadataEntry.Message] decodes it.
	MetadataTypeInfo = "aws:cdk:info"

	// MetadataTypeWarning is a warning annotation; [MetadataEntry.Message] decodes it.
	MetadataTypeWarning = "aws:cdk:warning"

	// MetadataTypeError is an error annotation, which fails synthesis; [MetadataEntry.Message] decodes it.
	MetadataTypeError = "aws:cdk:error"

	// MetadataTypeLogicalID is the logical ID of the construct's CloudFormation resource; [MetadataEntry.LogicalID] decodes it.
	MetadataTypeLogicalID = "aws:cdk:logicalId"

	// MetadataTypeStackTags are tags for the stack; [MetadataEntry.StackTags] decodes them.
	// Stack tags are now in the stack's properties, and upstream no longer reads these.
	MetadataTypeStackTags = "aws:cdk:stack-tags"

	// MetadataTypeDoNotRefactor marks a resource that refactoring must leave alone.
	MetadataTypeDoNotRefactor = "aws:cdk:do-not-refactor"

	// MetadataTypeCreationStack is the stack trace of the code that created the construct.
	MetadataTypeCreationStack = "aws:cdk:creationStack"

	// MetadataTypePropertyAssignment is the stack trace of the code that set one of the construct's properties.
	MetadataTypePropertyAssignment = "aws:cdk:propertyAssignment"
)

// MetadataEntry is one metadata entry of a construct.
type MetadataEntry struct {
	// Type is the entry's type, which determines what its Data is: one of the MetadataType constants, or a type a construct library defines.
	Type string `json:"type"`

	// Data is the entry's data, as raw JSON.
	// Decode it with the accessor for the entry's Type, such as [MetadataEntry.Message].
	Data jsontext.Value `json:"data,omitzero"`

	// Trace is the stack trace of the code that added the entry.
	Trace []string `json:"trace,omitzero"`
}

// Message decodes the data of a [MetadataTypeInfo], [MetadataTypeWarning] or [MetadataTypeError] entry: the annotation's text.
func (e MetadataEntry) Message() (string, error) {
	return decodeData[string](e)
}

// LogicalID decodes the data of a [MetadataTypeLogicalID] entry.
func (e MetadataEntry) LogicalID() (string, error) {
	return decodeData[string](e)
}

// Asset decodes the data of a [MetadataTypeAsset] entry.
func (e MetadataEntry) Asset() (AssetMetadata, error) {
	return decodeData[AssetMetadata](e)
}

// StackTags decodes the data of a [MetadataTypeStackTags] entry.
// Early versions of the CDK wrote each tag as {"Key", "Value"}, so it accepts either casing, as upstream does when it reads a manifest.
func (e MetadataEntry) StackTags() ([]Tag, error) {
	var tags []Tag
	if err := json.Unmarshal(e.Data, &tags, json.MatchCaseInsensitiveNames(true)); err != nil {
		return nil, fmt.Errorf("metadata entry %s: %w", e.Type, err)
	}
	return tags, nil
}

func decodeData[D any](e MetadataEntry) (D, error) {
	var d D
	if err := json.Unmarshal(e.Data, &d); err != nil {
		return d, fmt.Errorf("metadata entry %s: %w", e.Type, err)
	}
	return d, nil
}

// Tag is a stack tag.
type Tag struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// AssetMetadata is the data of an asset metadata entry: upstream's FileAssetMetadataEntry or ContainerImageAssetMetadataEntry, told apart by Packaging.
// These entries are how assemblies described assets before asset manifests; the toolkit still reads them from stacks that have them.
type AssetMetadata struct {
	// Packaging is how the asset is packaged: "file" or "zip" for a file asset, or "container-image" for an image.
	Packaging string `json:"packaging"`

	// ID is the asset's logical identifier.
	ID string `json:"id"`

	// SourceHash is the hash of the asset's source.
	SourceHash string `json:"sourceHash"`

	// Path is the asset's source, relative to the assembly directory.
	Path string `json:"path"`

	// S3BucketParameter, S3KeyParameter and ArtifactHashParameter name the template parameters that receive a file asset's bucket, key and hash.
	S3BucketParameter     string `json:"s3BucketParameter,omitzero"`
	S3KeyParameter        string `json:"s3KeyParameter,omitzero"`
	ArtifactHashParameter string `json:"artifactHashParameter,omitzero"`

	// The fields below are for a container image asset, and mirror [DockerImageSource] and [DockerImageDestination].

	// ImageNameParameter names the template parameter that receives the image's name.
	ImageNameParameter string `json:"imageNameParameter,omitzero"`

	// RepositoryName is the ECR repository to push the image to.
	RepositoryName string `json:"repositoryName,omitzero"`

	// ImageTag is the tag to push the image with.
	ImageTag string `json:"imageTag,omitzero"`

	BuildArgs     map[string]string   `json:"buildArgs,omitzero"`
	BuildContexts map[string]string   `json:"buildContexts,omitzero"`
	BuildSSH      string              `json:"buildSsh,omitzero"`
	BuildSecrets  map[string]string   `json:"buildSecrets,omitzero"`
	Target        string              `json:"target,omitzero"`
	File          string              `json:"file,omitzero"`
	NetworkMode   string              `json:"networkMode,omitzero"`
	Platform      string              `json:"platform,omitzero"`
	Outputs       []string            `json:"outputs,omitzero"`
	CacheFrom     []DockerCacheOption `json:"cacheFrom,omitzero"`
	CacheTo       *DockerCacheOption  `json:"cacheTo,omitzero"`
	CacheDisabled bool                `json:"cacheDisabled,omitzero"`
}
