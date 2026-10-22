// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package assets

import (
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
)

// Manifest collects the file assets a deployment adds before it creates its change set, such as a template too large to pass to CloudFormation, which F.3 uploads: upstream's AssetManifestBuilder.
// It satisfies cfnstack.AssetManifest.
// Its zero value is an empty manifest.
type Manifest struct {
	m cloudassembly.AssetManifest
}

// AddFileAsset adds a file asset with id, to publish source to destination, as the asset's one destination, "current", as upstream's builder names it.
// An asset added again with the same id replaces the first.
func (m *Manifest) AddFileAsset(id string, source cloudassembly.FileSource, destination cloudassembly.FileDestination) {
	var dests cloudassembly.OrderedMap[cloudassembly.FileDestination]
	dests.Set("current", destination)
	m.m.Files.Set(id, cloudassembly.FileAsset{Source: source, Destinations: dests})
}

// Entries returns an entry for each asset added, in the order added.
func (m *Manifest) Entries() []cloudassembly.AssetEntry {
	return m.m.Entries()
}
