// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cloudassembly

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
)

// SchemaVersion is the cloud assembly schema version this package reads: the version of upstream's schema at the pinned commit, as it appears in a manifest's version field.
// Every change to the schema increments the major version.
const SchemaVersion = "55.0.0"

// Manifest is a cloud assembly's manifest.json, exactly as it is on disk: upstream's AssemblyManifest.
type Manifest struct {
	// Version is the schema version the assembly was written with, such as "54.0.0".
	Version string `json:"version"`

	// MinimumCLIVersion is the lowest version of upstream's TypeScript CDK CLI that can read the assembly.
	MinimumCLIVersion string `json:"minimumCliVersion,omitzero"`

	// Artifacts are the assembly's artifacts, keyed by artifact ID, in manifest order.
	Artifacts OrderedMap[ArtifactManifest] `json:"artifacts,omitzero"`

	// Missing are the context values synthesis needed but did not have.
	Missing []MissingContext `json:"missing,omitzero"`

	// Runtime describes the libraries the app was synthesized with.
	Runtime *RuntimeInfo `json:"runtime,omitzero"`
}

// RuntimeInfo describes the libraries an app was synthesized with.
type RuntimeInfo struct {
	// Libraries maps each library's name to its version.
	Libraries map[string]string `json:"libraries"`
}

// ArtifactType is the type of an artifact.
type ArtifactType string

// The artifact types.
const (
	// ArtifactTypeNone exists only because of a jsii limitation upstream; no artifact has it.
	ArtifactTypeNone ArtifactType = "none"

	// ArtifactTypeStack is a CloudFormation stack; its properties are [StackProperties].
	ArtifactTypeStack ArtifactType = "aws:cloudformation:stack"

	// ArtifactTypeTree is the construct tree; its properties are [TreeProperties].
	ArtifactTypeTree ArtifactType = "cdk:tree"

	// ArtifactTypeAssetManifest is an asset manifest; its properties are [AssetManifestProperties].
	ArtifactTypeAssetManifest ArtifactType = "cdk:asset-manifest"

	// ArtifactTypeNestedAssembly is a nested cloud assembly, such as a Stage; its properties are [NestedAssemblyProperties].
	ArtifactTypeNestedAssembly ArtifactType = "cdk:cloud-assembly"

	// ArtifactTypeFeatureFlagReport is the report of the app's feature flags; its properties are [FeatureFlagReportProperties].
	ArtifactTypeFeatureFlagReport ArtifactType = "cdk:feature-flag-report"
)

// ArtifactManifest is one artifact in a [Manifest].
type ArtifactManifest struct {
	// Type is the artifact's type, which determines what its Properties are.
	Type ArtifactType `json:"type"`

	// Environment is the environment the artifact belongs to, in the form aws://account/region.
	Environment string `json:"environment,omitzero"`

	// Metadata are the metadata entries of the artifact's constructs, keyed by construct path, in manifest order.
	// Entries may also be in the file AdditionalMetadataFile names; the loaded model merges the two.
	Metadata OrderedMap[[]MetadataEntry] `json:"metadata,omitzero"`

	// AdditionalMetadataFile is a file in the assembly directory holding more metadata entries, in the same form as Metadata.
	AdditionalMetadataFile string `json:"additionalMetadataFile,omitzero"`

	// Dependencies are the IDs of the artifacts this one depends on.
	Dependencies []string `json:"dependencies,omitzero"`

	// Properties are the type-specific properties, as raw JSON.
	// Decode them with the accessor for the artifact's Type, such as [ArtifactManifest.StackProperties].
	Properties jsontext.Value `json:"properties,omitzero"`

	// DisplayName is the artifact's display name, which upstream calls its hierarchical ID when set.
	DisplayName string `json:"displayName,omitzero"`
}

// StackProperties decodes the properties of an [ArtifactTypeStack] artifact.
// Like upstream, it does not check the artifact's type, and an artifact without properties has the zero value.
func (a ArtifactManifest) StackProperties() (StackProperties, error) {
	return decodeProperties[StackProperties](a.Properties)
}

// AssetManifestProperties decodes the properties of an [ArtifactTypeAssetManifest] artifact, as [ArtifactManifest.StackProperties] does.
func (a ArtifactManifest) AssetManifestProperties() (AssetManifestProperties, error) {
	return decodeProperties[AssetManifestProperties](a.Properties)
}

// TreeProperties decodes the properties of an [ArtifactTypeTree] artifact, as [ArtifactManifest.StackProperties] does.
func (a ArtifactManifest) TreeProperties() (TreeProperties, error) {
	return decodeProperties[TreeProperties](a.Properties)
}

// NestedAssemblyProperties decodes the properties of an [ArtifactTypeNestedAssembly] artifact, as [ArtifactManifest.StackProperties] does.
func (a ArtifactManifest) NestedAssemblyProperties() (NestedAssemblyProperties, error) {
	return decodeProperties[NestedAssemblyProperties](a.Properties)
}

// FeatureFlagReportProperties decodes the properties of an [ArtifactTypeFeatureFlagReport] artifact, as [ArtifactManifest.StackProperties] does.
func (a ArtifactManifest) FeatureFlagReportProperties() (FeatureFlagReportProperties, error) {
	return decodeProperties[FeatureFlagReportProperties](a.Properties)
}

func decodeProperties[P any](raw jsontext.Value) (P, error) {
	var p P
	if len(raw) == 0 {
		return p, nil
	}
	err := json.Unmarshal(raw, &p)
	return p, err
}

// StackProperties are the properties of a CloudFormation stack artifact: upstream's AwsCloudFormationStackProperties.
type StackProperties struct {
	// TemplateFile is the stack's template, a file in the assembly directory.
	TemplateFile string `json:"templateFile"`

	// Parameters are the values of the template's parameters.
	Parameters map[string]string `json:"parameters,omitzero"`

	// Tags are the tags to apply to the stack.
	Tags map[string]string `json:"tags,omitzero"`

	// NotificationARNs are the SNS topics to notify of stack events.
	// Absent and empty differ: upstream sends an empty list to CloudFormation, clearing the stack's topics, but sends nothing when the field is absent.
	NotificationARNs []string `json:"notificationArns,omitzero"`

	// StackName is the name of the stack; upstream uses the artifact ID when it is empty.
	StackName string `json:"stackName,omitzero"`

	// TerminationProtection reports whether to turn on termination protection.
	TerminationProtection bool `json:"terminationProtection,omitzero"`

	// AssumeRoleARN is the role to assume to deploy the stack.
	AssumeRoleARN string `json:"assumeRoleArn,omitzero"`

	// AssumeRoleExternalID is the external ID to use when assuming AssumeRoleARN.
	AssumeRoleExternalID string `json:"assumeRoleExternalId,omitzero"`

	// AssumeRoleAdditionalOptions are further options for assuming AssumeRoleARN, as STS AssumeRole parameters.
	AssumeRoleAdditionalOptions map[string]any `json:"assumeRoleAdditionalOptions,omitzero"`

	// CloudFormationExecutionRoleARN is the role CloudFormation assumes to deploy the stack.
	CloudFormationExecutionRoleARN string `json:"cloudFormationExecutionRoleArn,omitzero"`

	// LookupRole is the role to assume for context lookups in the stack's environment.
	LookupRole *BootstrapRole `json:"lookupRole,omitzero"`

	// StackTemplateAssetObjectURL is where the template is published as an asset, as an S3 URL.
	StackTemplateAssetObjectURL string `json:"stackTemplateAssetObjectUrl,omitzero"`

	// RequiresBootstrapStackVersion is the lowest bootstrap stack version the stack can deploy with.
	RequiresBootstrapStackVersion int `json:"requiresBootstrapStackVersion,omitzero"`

	// BootstrapStackVersionSSMParameter is the SSM parameter that holds the bootstrap stack version.
	BootstrapStackVersionSSMParameter string `json:"bootstrapStackVersionSsmParameter,omitzero"`

	// ValidateOnSynth reports whether to validate the template when the app is synthesized.
	ValidateOnSynth bool `json:"validateOnSynth,omitzero"`
}

// BootstrapRole is a role from the bootstrap stack.
type BootstrapRole struct {
	// ARN is the role's ARN.
	ARN string `json:"arn"`

	// AssumeRoleExternalID is the external ID to use when assuming the role.
	AssumeRoleExternalID string `json:"assumeRoleExternalId,omitzero"`

	// AssumeRoleAdditionalOptions are further options for assuming the role, as STS AssumeRole parameters.
	AssumeRoleAdditionalOptions map[string]any `json:"assumeRoleAdditionalOptions,omitzero"`

	// RequiresBootstrapStackVersion is the lowest bootstrap stack version that has the role.
	RequiresBootstrapStackVersion int `json:"requiresBootstrapStackVersion,omitzero"`

	// BootstrapStackVersionSSMParameter is the SSM parameter that holds the bootstrap stack version.
	BootstrapStackVersionSSMParameter string `json:"bootstrapStackVersionSsmParameter,omitzero"`
}

// AssetManifestProperties are the properties of an asset manifest artifact.
type AssetManifestProperties struct {
	// File is the asset manifest, a file in the assembly directory.
	File string `json:"file"`

	// RequiresBootstrapStackVersion is the lowest bootstrap stack version the assets can be published with.
	RequiresBootstrapStackVersion int `json:"requiresBootstrapStackVersion,omitzero"`

	// BootstrapStackVersionSSMParameter is the SSM parameter that holds the bootstrap stack version.
	BootstrapStackVersionSSMParameter string `json:"bootstrapStackVersionSsmParameter,omitzero"`
}

// TreeProperties are the properties of a construct tree artifact.
type TreeProperties struct {
	// File is the construct tree, a file in the assembly directory.
	File string `json:"file"`
}

// NestedAssemblyProperties are the properties of a nested cloud assembly artifact.
type NestedAssemblyProperties struct {
	// DirectoryName is the nested assembly's directory, relative to this assembly's.
	DirectoryName string `json:"directoryName"`

	// DisplayName is the nested assembly's display name.
	DisplayName string `json:"displayName,omitzero"`
}

// FeatureFlagReportProperties are the properties of a feature flag report artifact.
type FeatureFlagReportProperties struct {
	// Module is the library whose feature flags these are, such as "aws-cdk-lib".
	Module string `json:"module"`

	// Flags maps each feature flag's name to its details, in manifest order, which upstream returns them in.
	Flags OrderedMap[FeatureFlag] `json:"flags"`
}

// FeatureFlag describes one feature flag in a feature flag report.
// Its values are raw JSON, because a flag can take any JSON value.
type FeatureFlag struct {
	// RecommendedValue is the value upstream recommends.
	RecommendedValue jsontext.Value `json:"recommendedValue,omitzero"`

	// UserValue is the value the app configured.
	UserValue jsontext.Value `json:"userValue,omitzero"`

	// Explanation describes the flag.
	Explanation string `json:"explanation,omitzero"`

	// UnconfiguredBehavesLike is how the flag behaves when the app does not configure it.
	UnconfiguredBehavesLike *UnconfiguredBehavesLike `json:"unconfiguredBehavesLike,omitzero"`
}

// UnconfiguredBehavesLike is how an unconfigured feature flag behaves, in each major version of the library.
type UnconfiguredBehavesLike struct {
	// V1 is the behaviour in version 1.
	V1 jsontext.Value `json:"v1,omitzero"`

	// V2 is the behaviour in version 2.
	V2 jsontext.Value `json:"v2,omitzero"`
}

// MissingContext is a context value synthesis needed but did not have, which a context provider can look up.
type MissingContext struct {
	// Key is the context key the value belongs under.
	Key string `json:"key"`

	// Provider is the context provider that can look it up.
	Provider ContextProvider `json:"provider"`

	// Props is the provider's query, as raw JSON; each provider decodes its own.
	Props jsontext.Value `json:"props"`
}

// ContextProvider names a context provider.
type ContextProvider string

// The context providers.
const (
	ContextProviderAMI                              ContextProvider = "ami"
	ContextProviderAvailabilityZones                ContextProvider = "availability-zones"
	ContextProviderHostedZone                       ContextProvider = "hosted-zone"
	ContextProviderSSMParameter                     ContextProvider = "ssm"
	ContextProviderVPC                              ContextProvider = "vpc-provider"
	ContextProviderEndpointServiceAvailabilityZones ContextProvider = "endpoint-service-availability-zones"
	ContextProviderLoadBalancer                     ContextProvider = "load-balancer"
	ContextProviderLoadBalancerListener             ContextProvider = "load-balancer-listener"
	ContextProviderSecurityGroup                    ContextProvider = "security-group"
	ContextProviderKey                              ContextProvider = "key-provider"
	ContextProviderCloudControlAPI                  ContextProvider = "cc-api-provider"
	ContextProviderPlugin                           ContextProvider = "plugin"
)
