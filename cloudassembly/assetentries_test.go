// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cloudassembly

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
)

// goldenEntry is an entry as expand.mjs writes it, from upstream's expansion.
type goldenEntry struct {
	ID                   string `json:"id"`
	AssetID              string `json:"assetId"`
	DestinationID        string `json:"destinationId"`
	Type                 string `json:"type"`
	Label                string `json:"label"`
	LabelWithDestination string `json:"labelWithDestination"`
	Source               any    `json:"source"`
	Destination          any    `json:"destination"`
}

// asJSON returns v encoded and decoded again, as a JSON-shaped value.
func asJSON(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// Every asset manifest in the corpus expands as upstream expands it (H.1-D6); regenerate the golden file with expand.mjs.
func TestEntriesMatchUpstream(t *testing.T) {
	b, err := os.ReadFile("testdata/asset-entries/entries.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden map[string][]goldenEntry
	if err := json.Unmarshal(b, &golden); err != nil {
		t.Fatal(err)
	}
	manifests := fixtures.AssetManifests(t)
	if got, want := len(manifests), len(golden); got != want {
		t.Errorf("the corpus has %d asset manifests, the golden file %d; regenerate it", got, want)
	}
	for name, data := range manifests {
		t.Run(name, func(t *testing.T) {
			var m AssetManifest
			if err := json.Unmarshal(data, &m); err != nil {
				t.Fatal(err)
			}
			var got []goldenEntry
			for _, e := range m.Entries() {
				g := goldenEntry{ID: e.Identifier().String(), AssetID: e.Identifier().AssetID, DestinationID: e.Identifier().DestinationID, Label: e.Label(false), LabelWithDestination: e.Label(true)}
				switch e := e.(type) {
				case *FileAssetEntry:
					g.Type, g.Source, g.Destination = "file", asJSON(t, e.Source), asJSON(t, e.Destination)
				case *DockerImageAssetEntry:
					g.Type, g.Source, g.Destination = "docker-image", asJSON(t, e.Source), asJSON(t, e.Destination)
				}
				got = append(got, g)
			}
			if want := golden[name]; !reflect.DeepEqual(got, want) {
				t.Errorf("entries = %+v\nwant %+v", got, want)
			}
		})
	}
}

// Upstream's ".entries() iterates over all destinations".
func TestEntries(t *testing.T) {
	var m AssetManifest
	if err := json.Unmarshal([]byte(`{
		"version": "48.0.0",
		"dockerImages": {"asset2": {"source": {"directory": "S2"}, "destinations": {"dest1": {"repositoryName": "D3", "imageTag": "X"}, "dest2": {"repositoryName": "D4", "imageTag": "X"}}}},
		"files": {"asset1": {"source": {"path": "S1"}, "destinations": {"dest1": {"bucketName": "D1", "objectKey": "X"}, "dest2": {"bucketName": "D2", "objectKey": "X"}}}}
	}`), &m); err != nil {
		t.Fatal(err)
	}
	want := []AssetEntry{
		&FileAssetEntry{ID: AssetDestinationID{"asset1", "dest1"}, Source: FileSource{Path: "S1"}, Destination: FileDestination{BucketName: "D1", ObjectKey: "X"}},
		&FileAssetEntry{ID: AssetDestinationID{"asset1", "dest2"}, Source: FileSource{Path: "S1"}, Destination: FileDestination{BucketName: "D2", ObjectKey: "X"}},
		&DockerImageAssetEntry{ID: AssetDestinationID{"asset2", "dest1"}, Source: DockerImageSource{Directory: "S2"}, Destination: DockerImageDestination{RepositoryName: "D3", ImageTag: "X"}},
		&DockerImageAssetEntry{ID: AssetDestinationID{"asset2", "dest2"}, Source: DockerImageSource{Directory: "S2"}, Destination: DockerImageDestination{RepositoryName: "D4", ImageTag: "X"}},
	}
	if got := m.Entries(); !reflect.DeepEqual(got, want) {
		t.Errorf("Entries() = %+v, want %+v", got, want)
	}
	if got := (AssetManifest{}).Entries(); got != nil {
		t.Errorf("an empty manifest's entries = %v, want none", got)
	}
}

func TestEntryLabel(t *testing.T) {
	tests := []struct {
		id                    AssetDestinationID
		displayName           string
		without, withDestName string
	}{
		{AssetDestinationID{"abc", "dest"}, "", "abc", "abc:dest"},
		{AssetDestinationID{"abc", "dest"}, "Site", "Site", "Site (dest)"},
		{AssetDestinationID{"abc", ""}, "", "abc", "abc"},
	}
	for _, tt := range tests {
		e := &FileAssetEntry{ID: tt.id, DisplayName: tt.displayName}
		if got := e.Label(false); got != tt.without {
			t.Errorf("%v, %q: Label(false) = %q, want %q", tt.id, tt.displayName, got, tt.without)
		}
		if got := e.Label(true); got != tt.withDestName {
			t.Errorf("%v, %q: Label(true) = %q, want %q", tt.id, tt.displayName, got, tt.withDestName)
		}
	}
}

// countingResolver resolves placeholders to fixed values and counts its lookups.
type countingResolver struct {
	calls []string
	err   error
}

func (r *countingResolver) Region(context.Context) (string, error) {
	r.calls = append(r.calls, "region")
	return "current_region", r.err
}

func (r *countingResolver) AccountID(context.Context) (string, error) {
	r.calls = append(r.calls, "account")
	return "current_account", r.err
}

func (r *countingResolver) Partition(context.Context) (string, error) {
	r.calls = append(r.calls, "partition")
	return "aws", r.err
}

// The destinations of upstream's "correct calls are made": one without a region, one with its own.
func TestDestinationResolve(t *testing.T) {
	r := &countingResolver{}
	file, err := FileDestination{
		AWSDestination: AWSDestination{AssumeRoleARN: "arn:${AWS::Partition}:role-${AWS::AccountId}", AssumeRoleAdditionalOptions: map[string]any{"Tags": []any{map[string]any{"Key": "k", "Value": "${AWS::Region}"}}}},
		BucketName:     "some_bucket-${AWS::AccountId}-${AWS::Region}",
		ObjectKey:      "some_key-${AWS::AccountId}-${AWS::Region}",
	}.Resolve(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	wantFile := FileDestination{
		AWSDestination: AWSDestination{AssumeRoleARN: "arn:aws:role-current_account", AssumeRoleAdditionalOptions: map[string]any{"Tags": []any{map[string]any{"Key": "k", "Value": "current_region"}}}},
		BucketName:     "some_bucket-current_account-current_region",
		ObjectKey:      "some_key-current_account-current_region",
	}
	if !reflect.DeepEqual(file, wantFile) {
		t.Errorf("file destination = %+v, want %+v", file, wantFile)
	}
	if want := []string{"region", "account", "partition"}; !slices.Equal(r.calls, want) {
		t.Errorf("lookups = %v, want each once: %v", r.calls, want)
	}

	r = &countingResolver{}
	image, err := DockerImageDestination{
		AWSDestination: AWSDestination{Region: "explicit_region", AssumeRoleARN: "arn:aws:role-${AWS::AccountId}"},
		RepositoryName: "repo-${AWS::AccountId}-${AWS::Region}",
		ImageTag:       "abcdef",
	}.Resolve(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	wantImage := DockerImageDestination{
		AWSDestination: AWSDestination{Region: "explicit_region", AssumeRoleARN: "arn:aws:role-current_account"},
		RepositoryName: "repo-current_account-explicit_region",
		ImageTag:       "abcdef",
	}
	if !reflect.DeepEqual(image, wantImage) {
		t.Errorf("image destination = %+v, want %+v", image, wantImage)
	}
	if want := []string{"account"}; !slices.Equal(r.calls, want) {
		t.Errorf("lookups = %v, want %v: the destination's own region needs no lookup", r.calls, want)
	}
}

func TestDestinationResolveError(t *testing.T) {
	boom := errors.New("no credentials")
	d := FileDestination{BucketName: "b-${AWS::AccountId}"}
	got, err := d.Resolve(t.Context(), &countingResolver{err: boom})
	if !errors.Is(err, boom) || !reflect.DeepEqual(got, d) {
		t.Errorf("Resolve() = %+v, %v; want d unchanged and the resolver's error", got, err)
	}
}
