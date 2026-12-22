// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cloudassembly

// AssetManifest is an asset manifest, the file an asset manifest artifact names: upstream's AssetManifest.
// It lists the assets a stack needs and where to publish each.
type AssetManifest struct {
	// Version is the schema version the manifest was written with.
	Version string `json:"version"`

	// Files are the file assets, keyed by asset ID, in manifest order.
	Files OrderedMap[FileAsset] `json:"files,omitzero"`

	// DockerImages are the container image assets, keyed by asset ID, in manifest order.
	DockerImages OrderedMap[DockerImageAsset] `json:"dockerImages,omitzero"`
}

// FileAsset is a file asset: a file or a directory to zip, and where to publish it.
type FileAsset struct {
	// DisplayName names the asset in messages.
	DisplayName string `json:"displayName,omitzero"`

	// Source is what to publish.
	Source FileSource `json:"source"`

	// Destinations are where to publish it, keyed by destination ID, in manifest order.
	Destinations OrderedMap[FileDestination] `json:"destinations"`
}

// FileAssetPackaging is how a file asset is packaged.
type FileAssetPackaging string

// The file asset packagings.
const (
	// FileAssetPackagingFile publishes the file as it is.
	FileAssetPackagingFile FileAssetPackaging = "file"

	// FileAssetPackagingZipDirectory publishes the directory as a zip file.
	FileAssetPackagingZipDirectory FileAssetPackaging = "zip"
)

// FileAssetSymlinks is how the symbolic links in a zipped directory are handled.
type FileAssetSymlinks string

// The ways to handle symbolic links.
const (
	// FileAssetSymlinksFollowAll follows every link, since a file in S3 can't be one.
	FileAssetSymlinksFollowAll FileAssetSymlinks = "FOLLOW_ALL"

	// FileAssetSymlinksFollowInternalRejectExternal follows the links that lead inside the directory, and fails on one that leads outside it.
	FileAssetSymlinksFollowInternalRejectExternal FileAssetSymlinks = "FOLLOW_INTERNAL_REJECT_EXTERNAL"
)

// FileSource is the source of a file asset: a path, or a command that produces it.
type FileSource struct {
	// Executable is a command whose standard output is the path of the file to publish.
	Executable []string `json:"executable,omitzero"`

	// Path is the file or directory to publish, relative to the manifest's directory.
	Path string `json:"path,omitzero"`

	// Packaging is how to package Path; upstream publishes the file as it is when it is empty.
	Packaging FileAssetPackaging `json:"packaging,omitzero"`

	// Symlinks is how to handle the symbolic links in Path, which only a [FileAssetPackagingZipDirectory] source may set; empty means [FileAssetSymlinksFollowAll].
	Symlinks FileAssetSymlinks `json:"symlinks,omitzero"`
}

// AWSDestination is the account and role a destination is reached with, common to every kind of destination.
type AWSDestination struct {
	// Region is the destination's region.
	Region string `json:"region,omitzero"`

	// AssumeRoleARN is the role to assume to publish.
	AssumeRoleARN string `json:"assumeRoleArn,omitzero"`

	// AssumeRoleExternalID is the external ID to use when assuming AssumeRoleARN.
	AssumeRoleExternalID string `json:"assumeRoleExternalId,omitzero"`

	// AssumeRoleAdditionalOptions are further options for assuming AssumeRoleARN, as STS AssumeRole parameters.
	AssumeRoleAdditionalOptions map[string]any `json:"assumeRoleAdditionalOptions,omitzero"`
}

// FileDestination is where to publish a file asset: an S3 object.
type FileDestination struct {
	AWSDestination `json:",inline"`

	// BucketName is the S3 bucket.
	BucketName string `json:"bucketName"`

	// ObjectKey is the object's key.
	ObjectKey string `json:"objectKey"`
}

// DockerImageAsset is a container image asset: a Docker build context, or a command that produces an image, and where to publish it.
type DockerImageAsset struct {
	// DisplayName names the asset in messages.
	DisplayName string `json:"displayName,omitzero"`

	// Source is what to build.
	Source DockerImageSource `json:"source"`

	// Destinations are where to publish it, keyed by destination ID, in manifest order.
	Destinations OrderedMap[DockerImageDestination] `json:"destinations"`
}

// DockerImageSource is the source of a container image asset, and how to build it.
// Its fields are the options of docker build.
type DockerImageSource struct {
	// Directory is the build context, relative to the manifest's directory.
	Directory string `json:"directory,omitzero"`

	// Executable is a command whose standard output is the name of an image it built.
	Executable []string `json:"executable,omitzero"`

	DockerFile          string              `json:"dockerFile,omitzero"`
	DockerBuildTarget   string              `json:"dockerBuildTarget,omitzero"`
	DockerBuildArgs     map[string]string   `json:"dockerBuildArgs,omitzero"`
	DockerBuildContexts map[string]string   `json:"dockerBuildContexts,omitzero"`
	DockerBuildSSH      string              `json:"dockerBuildSsh,omitzero"`
	DockerBuildSecrets  map[string]string   `json:"dockerBuildSecrets,omitzero"`
	NetworkMode         string              `json:"networkMode,omitzero"`
	Platform            string              `json:"platform,omitzero"`
	DockerOutputs       []string            `json:"dockerOutputs,omitzero"`
	CacheFrom           []DockerCacheOption `json:"cacheFrom,omitzero"`
	CacheTo             *DockerCacheOption  `json:"cacheTo,omitzero"`
	CacheDisabled       bool                `json:"cacheDisabled,omitzero"`
}

// DockerCacheOption is a Docker build cache import or export: docker build's --cache-from and --cache-to.
type DockerCacheOption struct {
	// Type is the cache's type, such as "registry".
	Type string `json:"type"`

	// Params are the cache's parameters.
	Params map[string]string `json:"params,omitzero"`
}

// DockerImageDestination is where to publish a container image asset: an ECR repository and tag.
type DockerImageDestination struct {
	AWSDestination `json:",inline"`

	// RepositoryName is the ECR repository.
	RepositoryName string `json:"repositoryName"`

	// ImageTag is the tag to push the image with.
	ImageTag string `json:"imageTag"`
}
