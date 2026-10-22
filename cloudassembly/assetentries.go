// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cloudassembly

import (
	"context"
)

// AssetDestinationID identifies an asset and one of its destinations: upstream's DestinationIdentifier.
// It doesn't identify an entry across manifests: two manifests can give the same asset and destination IDs different buckets, so the work graph keys its nodes on a hash of the source and destination instead (I.1-D2).
type AssetDestinationID struct {
	// AssetID identifies the asset; destinations of the same asset share it, and the asset is built once for all of them.
	AssetID string

	// DestinationID identifies the destination within the asset.
	DestinationID string
}

// String returns the ID as upstream writes it: "assetID:destinationID", or the asset ID alone when the destination ID is empty.
func (id AssetDestinationID) String() string {
	if id.DestinationID == "" {
		return id.AssetID
	}
	return id.AssetID + ":" + id.DestinationID
}

// AssetEntry is one asset with one of its destinations, as an asset manifest lists them: upstream's IManifestEntry.
// It is a [*FileAssetEntry] or a [*DockerImageAssetEntry]; use a type switch to tell them apart.
type AssetEntry interface {
	// Identifier returns the entry's asset and destination.
	Identifier() AssetDestinationID

	// Label returns a name for the entry in messages: upstream's displayName.
	// With withDestination, it names the destination too, for messages about publishing to it; without, it names only the asset, for messages about building it, or about publishing it everywhere.
	Label(withDestination bool) string

	isAssetEntry()
}

// FileAssetEntry is a file asset with one of its destinations: upstream's FileManifestEntry.
type FileAssetEntry struct {
	ID AssetDestinationID

	// DisplayName is the asset's display name, if it has one.
	DisplayName string

	Source      FileSource
	Destination FileDestination
}

// DockerImageAssetEntry is a container image asset with one of its destinations: upstream's DockerImageManifestEntry.
type DockerImageAssetEntry struct {
	ID AssetDestinationID

	// DisplayName is the asset's display name, if it has one.
	DisplayName string

	Source      DockerImageSource
	Destination DockerImageDestination
}

func (e *FileAssetEntry) Identifier() AssetDestinationID        { return e.ID }
func (e *DockerImageAssetEntry) Identifier() AssetDestinationID { return e.ID }

func (e *FileAssetEntry) Label(withDestination bool) string {
	return entryLabel(e.ID, e.DisplayName, withDestination)
}

func (e *DockerImageAssetEntry) Label(withDestination bool) string {
	return entryLabel(e.ID, e.DisplayName, withDestination)
}

func (*FileAssetEntry) isAssetEntry()        {}
func (*DockerImageAssetEntry) isAssetEntry() {}

// entryLabel is upstream's displayName: with the destination, the display name and the destination ID in brackets, or the ID; without it, the display name, or the asset ID.
func entryLabel(id AssetDestinationID, displayName string, withDestination bool) string {
	switch {
	case withDestination && displayName != "":
		return displayName + " (" + id.DestinationID + ")"
	case withDestination:
		return id.String()
	case displayName != "":
		return displayName
	}
	return id.AssetID
}

// Entries returns one entry for each asset and destination in the manifest: the file assets first, then the container images, each in manifest order, as upstream's AssetManifest.entries does.
// Each call returns new entries.
func (m AssetManifest) Entries() []AssetEntry {
	var out []AssetEntry
	for assetID, a := range m.Files.All() {
		for destID, d := range a.Destinations.All() {
			out = append(out, &FileAssetEntry{ID: AssetDestinationID{assetID, destID}, DisplayName: a.DisplayName, Source: a.Source, Destination: d})
		}
	}
	for assetID, a := range m.DockerImages.All() {
		for destID, d := range a.Destinations.All() {
			out = append(out, &DockerImageAssetEntry{ID: AssetDestinationID{assetID, destID}, DisplayName: a.DisplayName, Source: a.Source, Destination: d})
		}
	}
	return out
}

// Resolve returns d with the placeholders in its strings replaced, as upstream's replaceAwsPlaceholders does before publishing: d's own region, when it has one, stands for ${AWS::Region}, and r gives the rest.
// It looks up only the values d needs, once each.
//
// Upstream's publisher resolves ${AWS::AccountId} in a destination to the base credentials' default account, though role ARNs resolve it to the stack's environment; the toolkit passes the stack's environment's resolver for both, which agrees wherever the CDK writes the placeholder, in the destinations of environment-agnostic stacks (H.1-D3).
func (d FileDestination) Resolve(ctx context.Context, r PlaceholderResolver) (FileDestination, error) {
	common, rest, err := d.AWSDestination.resolve(ctx, r, d.BucketName, d.ObjectKey)
	if err != nil {
		return d, err
	}
	d.AWSDestination, d.BucketName, d.ObjectKey = common, rest[0], rest[1]
	return d, nil
}

// Resolve returns d with the placeholders in its strings replaced, as [FileDestination.Resolve] does.
func (d DockerImageDestination) Resolve(ctx context.Context, r PlaceholderResolver) (DockerImageDestination, error) {
	common, rest, err := d.AWSDestination.resolve(ctx, r, d.RepositoryName, d.ImageTag)
	if err != nil {
		return d, err
	}
	d.AWSDestination, d.RepositoryName, d.ImageTag = common, rest[0], rest[1]
	return d, nil
}

// resolve returns a and rest with their placeholders replaced, resolving them all together so that each value is looked up once.
func (a AWSDestination) resolve(ctx context.Context, r PlaceholderResolver, rest ...string) (AWSDestination, []string, error) {
	if a.Region != "" {
		r = regionOverride{r, a.Region}
	}
	v := map[string]any{"region": a.Region, "role": a.AssumeRoleARN, "externalID": a.AssumeRoleExternalID, "rest": toAny(rest)}
	if a.AssumeRoleAdditionalOptions != nil {
		v["options"] = a.AssumeRoleAdditionalOptions
	}
	out, err := ResolvePlaceholders(ctx, v, r)
	if err != nil {
		return a, nil, err
	}
	a.Region, a.AssumeRoleARN, a.AssumeRoleExternalID = out["region"].(string), out["role"].(string), out["externalID"].(string)
	if o, ok := out["options"]; ok {
		a.AssumeRoleAdditionalOptions = o.(map[string]any)
	}
	resolved := make([]string, len(rest))
	for i, s := range out["rest"].([]any) {
		resolved[i] = s.(string)
	}
	return a, resolved, nil
}

func toAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

// regionOverride is a resolver whose region is a destination's own.
type regionOverride struct {
	PlaceholderResolver
	region string
}

func (r regionOverride) Region(context.Context) (string, error) { return r.region, nil }
