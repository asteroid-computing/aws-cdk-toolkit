// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cloudassembly

import (
	"encoding/json/v2"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
)

// TestRoundTrip decodes every manifest, asset manifest and metadata file of every fixture, encodes it again, and checks that nothing was lost or changed.
// The comparison ignores members whose value is the zero value, which upstream treats as absent (see the package doc), and members upstream's schema does not define (outsideSchema).
func TestRoundTrip(t *testing.T) {
	for _, name := range fixtures.Assemblies() {
		t.Run(name, func(t *testing.T) {
			if reason, ok := schemaViolations[name]; ok {
				t.Skipf("the fixture violates the schema: %s; TestSchemaViolations covers it", reason)
			}
			dir := fixtures.CloudAssembly(t, name)
			checked := 0
			err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.IsDir() && strings.HasPrefix(d.Name(), "asset.") {
					return fs.SkipDir // a staged asset's own files
				}
				switch n := d.Name(); {
				case n == "manifest.json":
					roundTrip[Manifest](t, dir, path)
				case strings.HasSuffix(n, ".assets.json"):
					roundTrip[AssetManifest](t, dir, path)
				case strings.HasSuffix(n, ".metadata.json"):
					roundTrip[OrderedMap[[]MetadataEntry]](t, dir, path)
				default:
					return nil
				}
				checked++
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if checked == 0 {
				t.Error("no manifests found")
			}
		})
	}
}

// schemaViolations are the fixtures whose manifests break upstream's schema in a way the Go types reject, with how.
// Upstream loads them, because it never validates a manifest in production, but it would fail on the bad value as soon as it used it.
var schemaViolations = map[string]string{
	"cloud-assembly-api/logical-id-map": "a metadata entry's trace is a string, not an array of strings",
}

// TestSchemaViolations checks that decoding rejects each of the schemaViolations, rather than guessing what the value meant.
func TestSchemaViolations(t *testing.T) {
	for name := range schemaViolations {
		b, err := os.ReadFile(filepath.Join(fixtures.CloudAssembly(t, name), "manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		var m Manifest
		if err := json.Unmarshal(b, &m); err == nil {
			t.Errorf("%s: decoded without error; if the Go types now accept it, remove it from schemaViolations", name)
		}
	}
}

// outsideSchema are the members aws-cdk-lib writes that upstream's schema does not define and upstream's toolkit never reads, so the Go types leave them out too.
var outsideSchema = []string{
	"additionalDependencies", // in stack properties
}

func roundTrip[T any](t *testing.T, dir, path string) {
	t.Helper()
	rel, _ := filepath.Rel(dir, path)
	in, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var v T
	if err := json.Unmarshal(in, &v); err != nil {
		t.Errorf("%s: decoding: %v", rel, err)
		return
	}
	out, err := json.Marshal(&v)
	if err != nil {
		t.Errorf("%s: encoding: %v", rel, err)
		return
	}
	var want, got any
	if err := json.Unmarshal(in, &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if diff := firstDifference("", normalize(want), normalize(got)); diff != "" {
		t.Errorf("%s: round trip changed %s", rel, diff)
	}
}

// normalize drops the members of every object in v whose value is the zero value (false, 0, "" or null), and the members named in outsideSchema.
func normalize(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, e := range v {
			if e == nil || e == false || e == 0.0 || e == "" || slices.Contains(outsideSchema, k) {
				continue
			}
			out[k] = normalize(e)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = normalize(e)
		}
		return out
	}
	return v
}

// firstDifference describes the first place two decoded JSON values differ, or returns "" if they are equal.
func firstDifference(path string, want, got any) string {
	wm, wok := want.(map[string]any)
	gm, gok := got.(map[string]any)
	if wok && gok {
		for _, k := range slices.Sorted(func(yield func(string) bool) {
			for k := range wm {
				if !yield(k) {
					return
				}
			}
			for k := range gm {
				if _, ok := wm[k]; !ok && !yield(k) {
					return
				}
			}
		}) {
			if d := firstDifference(path+"/"+k, wm[k], gm[k]); d != "" {
				return d
			}
		}
		return ""
	}
	ws, wok := want.([]any)
	gs, gok := got.([]any)
	if wok && gok && len(ws) == len(gs) {
		for i := range ws {
			if d := firstDifference(fmt.Sprintf("%s/%d", path, i), ws[i], gs[i]); d != "" {
				return d
			}
		}
		return ""
	}
	if reflect.DeepEqual(want, got) {
		return ""
	}
	return fmt.Sprintf("%s: was %v, now %v", path, want, got)
}

// readManifest decodes the manifest of the named fixture.
func readManifest(t *testing.T, fixture string) Manifest {
	t.Helper()
	return readJSON[Manifest](t, filepath.Join(fixtures.CloudAssembly(t, fixture), "manifest.json"))
}

func readJSON[T any](t *testing.T, path string) T {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return v
}

func artifact(t *testing.T, m Manifest, id string) ArtifactManifest {
	t.Helper()
	a, ok := m.Artifacts.Get(id)
	if !ok {
		t.Fatalf("no artifact %q; have %q", id, slices.Collect(m.Artifacts.Keys()))
	}
	return a
}

func TestArtifactOrder(t *testing.T) {
	m := readManifest(t, "cross-stack-references")
	want := []string{"Producer.assets", "Producer", "Consumer.assets", "Consumer", "Tree", "aws-cdk-lib/feature-flag-report"}
	if got := slices.Collect(m.Artifacts.Keys()); !slices.Equal(got, want) {
		t.Errorf("artifacts = %q, want manifest order %q", got, want)
	}
}

func TestStackProperties(t *testing.T) {
	m := readManifest(t, "cross-stack-references")
	a := artifact(t, m, "Consumer")
	if a.Type != ArtifactTypeStack || a.Environment != "aws://123456789012/us-east-1" || a.AdditionalMetadataFile != "Consumer.metadata.json" {
		t.Errorf("Consumer = type %q, environment %q, metadata file %q", a.Type, a.Environment, a.AdditionalMetadataFile)
	}
	if want := []string{"Producer", "Consumer.assets"}; !slices.Equal(a.Dependencies, want) {
		t.Errorf("dependencies = %q, want %q", a.Dependencies, want)
	}
	p, err := a.StackProperties()
	if err != nil {
		t.Fatal(err)
	}
	want := StackProperties{
		TemplateFile:                      "Consumer.template.json",
		StackName:                         "consumer-with-its-own-name",
		AssumeRoleARN:                     "arn:${AWS::Partition}:iam::123456789012:role/cdk-hnb659fds-deploy-role-123456789012-us-east-1",
		CloudFormationExecutionRoleARN:    "arn:${AWS::Partition}:iam::123456789012:role/cdk-hnb659fds-cfn-exec-role-123456789012-us-east-1",
		StackTemplateAssetObjectURL:       "s3://cdk-hnb659fds-assets-123456789012-us-east-1/b1752fd765534cd349a17bbfd4eec401451e867e9707f5305327ad65d411a64d.json",
		RequiresBootstrapStackVersion:     6,
		BootstrapStackVersionSSMParameter: "/cdk-bootstrap/hnb659fds/version",
		LookupRole: &BootstrapRole{
			ARN:                               "arn:${AWS::Partition}:iam::123456789012:role/cdk-hnb659fds-lookup-role-123456789012-us-east-1",
			RequiresBootstrapStackVersion:     8,
			BootstrapStackVersionSSMParameter: "/cdk-bootstrap/hnb659fds/version",
		},
	}
	if !reflect.DeepEqual(p, want) {
		t.Errorf("StackProperties() =\n%+v\nwant\n%+v", p, want)
	}
}

// TestNotificationARNs checks that an absent list and an empty one stay distinct, because upstream treats them differently.
func TestNotificationARNs(t *testing.T) {
	for _, in := range []string{
		`{"templateFile":"t.json"}`,
		`{"templateFile":"t.json","notificationArns":[]}`,
		`{"templateFile":"t.json","notificationArns":["arn:aws:sns:us-east-1:123456789012:topic"]}`,
	} {
		var p StackProperties
		if err := json.Unmarshal([]byte(in), &p); err != nil {
			t.Fatal(err)
		}
		out, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if string(out) != in {
			t.Errorf("round trip of %s = %s", in, out)
		}
	}

	p, err := artifact(t, readManifest(t, "stack-with-notification-arns"), "Stack1").StackProperties()
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"arn:aws:sns:us-east-1:1111111111:resource", "arn:aws:sns:us-east-1:1111111111:other-resource"}; !slices.Equal(p.NotificationARNs, want) {
		t.Errorf("stack-with-notification-arns: NotificationARNs = %q, want %q", p.NotificationARNs, want)
	}
}

func TestOtherProperties(t *testing.T) {
	m := readManifest(t, "stages")
	nested, err := artifact(t, m, "assembly-Dev").NestedAssemblyProperties()
	if err != nil || nested.DirectoryName != "assembly-Dev" || nested.DisplayName != "Dev" {
		t.Errorf("NestedAssemblyProperties() = %+v, %v; want directory assembly-Dev, display name Dev", nested, err)
	}
	tree, err := artifact(t, m, "Tree").TreeProperties()
	if err != nil || tree.File != "tree.json" {
		t.Errorf("TreeProperties() = %+v, %v; want file tree.json", tree, err)
	}
	report, err := artifact(t, m, "aws-cdk-lib/feature-flag-report").FeatureFlagReportProperties()
	if err != nil || report.Module != "aws-cdk-lib" || report.Flags.Len() == 0 {
		t.Errorf("FeatureFlagReportProperties() = module %q with %d flags, %v; want aws-cdk-lib's flags", report.Module, report.Flags.Len(), err)
	}

	assets, err := artifact(t, readManifest(t, "cross-stack-references"), "Producer.assets").AssetManifestProperties()
	if err != nil || assets.File != "Producer.assets.json" || assets.RequiresBootstrapStackVersion != 6 {
		t.Errorf("AssetManifestProperties() = %+v, %v", assets, err)
	}

	// An artifact without properties decodes to the zero value, as upstream's `properties || {}` does.
	if p, err := (ArtifactManifest{Type: ArtifactTypeStack}).StackProperties(); err != nil || !reflect.DeepEqual(p, StackProperties{}) {
		t.Errorf("StackProperties() of an artifact without properties = %+v, %v", p, err)
	}
}

func TestAssetManifest(t *testing.T) {
	dir := fixtures.CloudAssembly(t, "stack-with-file-and-image-assets")
	m := readJSON[AssetManifest](t, filepath.Join(dir, "Assets.assets.json"))
	// The files are the template, published as it is, and the zipped directory.
	if m.Files.Len() != 2 || m.DockerImages.Len() != 1 {
		t.Fatalf("asset manifest has %d files and %d images, want two and one", m.Files.Len(), m.DockerImages.Len())
	}
	var sources []FileSource
	for _, f := range m.Files.All() {
		sources = append(sources, f.Source)
		for _, d := range f.Destinations.All() {
			if d.BucketName != "cdk-hnb659fds-assets-123456789012-us-east-1" || d.AssumeRoleARN == "" {
				t.Errorf("file destination = %+v, want the bootstrap bucket and the publishing role", d)
			}
		}
	}
	zipped := slices.ContainsFunc(sources, func(s FileSource) bool {
		return s.Packaging == FileAssetPackagingZipDirectory && strings.HasPrefix(s.Path, "asset.")
	})
	template := slices.ContainsFunc(sources, func(s FileSource) bool {
		return s.Packaging == FileAssetPackagingFile && s.Path == "Assets.template.json"
	})
	if !zipped || !template {
		t.Errorf("file asset sources = %+v, want the zipped directory and the template", sources)
	}
	for _, img := range m.DockerImages.All() {
		if !strings.HasPrefix(img.Source.Directory, "asset.") {
			t.Errorf("image asset source = %+v, want a staged directory", img.Source)
		}
		for _, d := range img.Destinations.All() {
			if d.RepositoryName != "cdk-hnb659fds-container-assets-123456789012-us-east-1" || d.ImageTag == "" || d.Region != "us-east-1" {
				t.Errorf("image destination = %+v, want the bootstrap repository", d)
			}
		}
	}
}

func TestMissingContext(t *testing.T) {
	m := readManifest(t, "assembly-missing-context")
	if len(m.Missing) != 1 {
		t.Fatalf("missing = %+v, want one entry", m.Missing)
	}
	got := m.Missing[0]
	if got.Provider != ContextProviderVPC || !strings.HasPrefix(got.Key, "vpc-provider:") {
		t.Errorf("missing context = key %q, provider %q", got.Key, got.Provider)
	}
	var props struct {
		Account string `json:"account"`
		Region  string `json:"region"`
	}
	if err := json.Unmarshal(got.Props, &props); err != nil || props.Account != "123456789012" || props.Region != "us-east-2" {
		t.Errorf("props = %s, %v", got.Props, err)
	}
}

func TestMetadataMessages(t *testing.T) {
	a := artifact(t, readManifest(t, "cloud-assembly-api/messages"), "MyStackName")
	var got []string
	for path, entries := range a.Metadata.All() {
		for _, e := range entries {
			switch e.Type {
			case MetadataTypeInfo, MetadataTypeWarning, MetadataTypeError:
				msg, err := e.Message()
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, path+" "+e.Type+" "+msg)
			}
		}
	}
	want := []string{"foo aws:cdk:warning boom", "foo aws:cdk:error error!!", "bar aws:cdk:info info?"}
	if !slices.Equal(got, want) {
		t.Errorf("messages = %q, want %q in manifest order", got, want)
	}
}

func TestMetadataLogicalID(t *testing.T) {
	dir := fixtures.CloudAssembly(t, "multiple-environments")
	metadata := readJSON[OrderedMap[[]MetadataEntry]](t, filepath.Join(dir, "Stack1.metadata.json"))
	entries, ok := metadata.Get("/Stack1/NewBucketNameInStack1/Resource")
	if !ok {
		t.Fatalf("no metadata for the bucket; have %q", slices.Collect(metadata.Keys()))
	}
	i := slices.IndexFunc(entries, func(e MetadataEntry) bool { return e.Type == MetadataTypeLogicalID })
	if i < 0 {
		t.Fatal("no logical ID entry")
	}
	if id, err := entries[i].LogicalID(); err != nil || id != "NewBucketNameInStack180C24969" {
		t.Errorf("LogicalID() = %q, %v", id, err)
	}
}

// TestLegacyMetadata reads cloud-assembly-schema's fixture of old-style stack tags and asset metadata.
func TestLegacyMetadata(t *testing.T) {
	entries, _ := artifact(t, readManifest(t, "cloud-assembly-schema/with-stack-tags"), "stack").Metadata.Get("AwsCdkPlaygroundBatch")
	if len(entries) != 2 {
		t.Fatalf("entries = %+v, want two", entries)
	}
	tags, err := entries[0].StackTags()
	if err != nil || !slices.Equal(tags, []Tag{{Key: "hello", Value: "world"}}) {
		t.Errorf("StackTags() of {Key, Value} tags = %+v, %v", tags, err)
	}
	asset, err := entries[1].Asset()
	want := AssetMetadata{Packaging: "container-image", ID: "id", SourceHash: "hash", Path: "path", RepositoryName: "repo", ImageTag: "tag"}
	if err != nil || !reflect.DeepEqual(asset, want) {
		t.Errorf("Asset() = %+v, %v; want %+v", asset, err, want)
	}
	if _, err := entries[0].Message(); err == nil {
		t.Error("Message() of a stack-tags entry succeeded, want an error naming the type")
	}
}

// TestSchemaFixtures reads the cloud-assembly-schema fixtures that test decoding.
func TestSchemaFixtures(t *testing.T) {
	// Metadata of types this package does not know survives a round trip untouched.
	dir := fixtures.CloudAssembly(t, "cloud-assembly-schema/random-metadata")
	roundTrip[Manifest](t, dir, filepath.Join(dir, "manifest.json"))

	// An unknown member is ignored, as encoding/json/v2 does by default.
	if m := readManifest(t, "cloud-assembly-schema/unknown-property"); m.Version != "0.0.0" {
		t.Errorf("unknown-property: version = %q", m.Version)
	}

	for _, name := range []string{"invalid-nested-property", "high-version-with-cli"} {
		b, err := os.ReadFile(filepath.Join(fixtures.CloudAssembly(t, "cloud-assembly-schema/"+name), "manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		var m Manifest
		if err := json.Unmarshal(b, &m); err == nil {
			t.Errorf("%s: decoded without error, want one", name)
		}
	}
}
