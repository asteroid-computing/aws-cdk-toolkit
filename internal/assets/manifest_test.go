// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package assets

import (
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
)

var _ cfnstack.AssetManifest = (*Manifest)(nil)

func TestManifest(t *testing.T) {
	var m Manifest
	if len(m.Entries()) != 0 {
		t.Fatal("a new manifest has entries")
	}
	d := dest()
	m.AddFileAsset("first", cloudassembly.FileSource{Path: "a.yaml"}, d)
	m.AddFileAsset("second", cloudassembly.FileSource{Path: "b.yaml"}, d)
	m.AddFileAsset("first", cloudassembly.FileSource{Path: "c.yaml"}, d)
	entries := m.Entries()
	if len(entries) != 2 {
		t.Fatalf("%d entries, want 2", len(entries))
	}
	for i, want := range []struct{ id, path string }{{"first", "c.yaml"}, {"second", "b.yaml"}} {
		e := entries[i].(*cloudassembly.FileAssetEntry)
		if e.ID != (cloudassembly.AssetDestinationID{AssetID: want.id, DestinationID: "current"}) || e.Source.Path != want.path || e.Destination.BucketName != d.BucketName || e.Destination.AssumeRoleARN != d.AssumeRoleARN {
			t.Errorf("entry %d = %+v, want %s with %s to the current destination", i, e, want.id, want.path)
		}
	}
}
