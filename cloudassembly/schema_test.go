// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cloudassembly

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The copy of upstream's schemas, refreshed by ./walle upstream schema.
const (
	assemblySchema = "testdata/schema/cloud-assembly.schema.json"
	assetsSchema   = "testdata/schema/assets.schema.json"
	versionFile    = "testdata/schema/version.json"
)

func TestSchemaVersion(t *testing.T) {
	b, err := os.ReadFile(versionFile)
	if err != nil {
		t.Fatal(err)
	}
	var v struct{ Revision int }
	if err := json.Unmarshal(b, &v, json.MatchCaseInsensitiveNames(true)); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("%d.0.0", v.Revision); SchemaVersion != want {
		t.Errorf("SchemaVersion = %q, but upstream's schema is at revision %d (%s); update it with the types", SchemaVersion, v.Revision, want)
	}
}

// goTypes maps each schema definition to the Go type that models it.
// Two definitions can share a Go type: upstream's file and container-image asset metadata entries are one AssetMetadata, told apart by its packaging.
var goTypes = map[string]reflect.Type{
	"AssemblyManifest":                 reflect.TypeFor[Manifest](),
	"ArtifactManifest":                 reflect.TypeFor[ArtifactManifest](),
	"MetadataEntry":                    reflect.TypeFor[MetadataEntry](),
	"FileAssetMetadataEntry":           reflect.TypeFor[AssetMetadata](),
	"ContainerImageAssetMetadataEntry": reflect.TypeFor[AssetMetadata](),
	"ContainerImageAssetCacheOption":   reflect.TypeFor[DockerCacheOption](),
	"Tag":                              reflect.TypeFor[Tag](),
	"AwsCloudFormationStackProperties": reflect.TypeFor[StackProperties](),
	"BootstrapRole":                    reflect.TypeFor[BootstrapRole](),
	"AssetManifestProperties":          reflect.TypeFor[AssetManifestProperties](),
	"TreeArtifactProperties":           reflect.TypeFor[TreeProperties](),
	"NestedCloudAssemblyProperties":    reflect.TypeFor[NestedAssemblyProperties](),
	"FeatureFlagReportProperties":      reflect.TypeFor[FeatureFlagReportProperties](),
	"FeatureFlag":                      reflect.TypeFor[FeatureFlag](),
	"UnconfiguredBehavesLike":          reflect.TypeFor[UnconfiguredBehavesLike](),
	"MissingContext":                   reflect.TypeFor[MissingContext](),
	"RuntimeInfo":                      reflect.TypeFor[RuntimeInfo](),

	"AssetManifest":          reflect.TypeFor[AssetManifest](),
	"FileAsset":              reflect.TypeFor[FileAsset](),
	"FileSource":             reflect.TypeFor[FileSource](),
	"FileDestination":        reflect.TypeFor[FileDestination](),
	"DockerImageAsset":       reflect.TypeFor[DockerImageAsset](),
	"DockerImageSource":      reflect.TypeFor[DockerImageSource](),
	"DockerCacheOption":      reflect.TypeFor[DockerCacheOption](),
	"DockerImageDestination": reflect.TypeFor[DockerImageDestination](),
}

// notModelled are the schema definitions with properties that have no Go type yet, and why.
var notModelled = map[string]string{
	"PropertyMutationMetadataEntry":                "read by source tracing, which diagnosis (G.9, G.12) ports",
	"AmiContextQuery":                              "a context query, which its provider decodes (Epic C)",
	"AvailabilityZonesContextQuery":                "a context query, which its provider decodes (Epic C)",
	"HostedZoneContextQuery":                       "a context query, which its provider decodes (Epic C)",
	"SSMParameterContextQuery":                     "a context query, which its provider decodes (Epic C)",
	"VpcContextQuery":                              "a context query, which its provider decodes (Epic C)",
	"EndpointServiceAvailabilityZonesContextQuery": "a context query, which its provider decodes (Epic C)",
	"LoadBalancerContextQuery":                     "a context query, which its provider decodes (Epic C)",
	"LoadBalancerListenerContextQuery":             "a context query, which its provider decodes (Epic C)",
	"SecurityGroupContextQuery":                    "a context query, which its provider decodes (Epic C)",
	"KeyContextQuery":                              "a context query, which its provider decodes (Epic C)",
	"CcApiContextQuery":                            "a context query, which its provider decodes (Epic C)",
	"PluginContextQuery":                           "a context query, which its provider decodes (Epic C)",
}

type schemaDefinition struct {
	Properties map[string]any `json:"properties"`
	Required   []string       `json:"required"`
}

// TestSchemaCoverage checks the Go types against upstream's JSON Schemas, in both directions.
//
//   - Every property of every definition has a Go field with its JSON name, and every Go field is a property of a definition it models.
//   - A required property is always encoded, and an optional one is left out when it is the zero value (omitzero).
//     This is checked only for a Go type that models a single definition; AssetMetadata is required by one and optional by the other.
//
// When upstream's schema changes, the failures list what to add or change.
func TestSchemaCoverage(t *testing.T) {
	defs := map[string]schemaDefinition{}
	for _, file := range []string{assemblySchema, assetsSchema} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Definitions map[string]schemaDefinition `json:"definitions"`
		}
		if err := json.Unmarshal(b, &schema); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		for name, def := range schema.Definitions {
			if _, dup := defs[name]; dup {
				t.Fatalf("definition %s is in both schemas", name)
			}
			defs[name] = def
		}
	}

	models := map[reflect.Type]int{} // how many definitions each Go type models
	for _, typ := range goTypes {
		models[typ]++
	}
	schemaProps := map[reflect.Type]map[string]bool{} // every property of every definition a Go type models
	for name, def := range defs {
		if len(def.Properties) == 0 {
			continue // an enum, a union or a free-form object: no Go struct
		}
		typ, ok := goTypes[name]
		if !ok {
			if _, ok := notModelled[name]; !ok {
				t.Errorf("schema definition %s has no Go type; add one, or list it in notModelled with the reason", name)
			}
			continue
		}
		fields := jsonFields(typ)
		if schemaProps[typ] == nil {
			schemaProps[typ] = map[string]bool{}
		}
		for prop := range def.Properties {
			schemaProps[typ][prop] = true
			tag, ok := fields[prop]
			if !ok {
				t.Errorf("%s.%s has no field in %v", name, prop, typ)
				continue
			}
			optional := strings.Contains(tag, ",omitzero")
			if required := slices.Contains(def.Required, prop); models[typ] == 1 && required == optional {
				t.Errorf("%v field %q: required %v in %s, but its tag is %q", typ, prop, required, name, tag)
			}
		}
	}
	for name := range notModelled {
		if _, ok := defs[name]; !ok {
			t.Errorf("notModelled lists %s, which is not in the schemas", name)
		}
	}
	for typ, props := range schemaProps {
		for field := range jsonFields(typ) {
			if !props[field] {
				t.Errorf("%v has a field %q that no schema definition it models has", typ, field)
			}
		}
	}
}

// jsonFields returns the JSON member names of a struct type's fields and their tags, following inlined embedded structs.
func jsonFields(typ reflect.Type) map[string]string {
	fields := map[string]string{}
	for f := range typ.Fields() {
		tag := f.Tag.Get("json")
		if strings.Contains(tag, ",inline") {
			for name, tag := range jsonFields(f.Type) {
				fields[name] = tag
			}
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		fields[name] = tag
	}
	return fields
}
