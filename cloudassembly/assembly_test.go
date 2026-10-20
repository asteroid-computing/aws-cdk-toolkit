// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cloudassembly

import (
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
)

// loadFixture loads the named fixture's assembly.
func loadFixture(t *testing.T, name string) *Assembly {
	t.Helper()
	a, err := Load(fixtures.CloudAssembly(t, name), LoadOptions{})
	if err != nil {
		t.Fatalf("Load(%s): %v", name, err)
	}
	return a
}

// loadFixtureErr loads the named fixture's assembly, which must fail with an error of the given kind whose message contains want.
func loadFixtureErr(t *testing.T, name string, kind cdkerr.Kind, want string) error {
	t.Helper()
	_, err := Load(fixtures.CloudAssembly(t, name), LoadOptions{})
	var e *cdkerr.Error
	if !errors.As(err, &e) || e.Kind != kind || !strings.Contains(err.Error(), want) {
		t.Errorf("Load(%s) error = %v, want a %s error containing %q", name, err, kind, want)
	}
	return err
}

func ids[T Artifact](arts []T) []string {
	var out []string
	for _, a := range arts {
		out = append(out, a.Info().ID)
	}
	return out
}

// badFixtures are the fixtures Load rejects, with the kind of error and part of its message.
var badFixtures = map[string]struct {
	kind cdkerr.Kind
	want string
}{
	"cloud-assembly-api/invalid-depends":                      {cdkerr.KindAssembly, "artifact StackC depends on non-existing artifact StackX"},
	"cloud-assembly-api/invalid-manifest-type-cloudformation": {cdkerr.KindAssembly, "missing environment"},
	"cloud-assembly-api/invalid-manifest-type-tree":           {cdkerr.KindAssembly, "multiple artifacts of type cdk:tree"},
	"cloud-assembly-api/stack-without-params":                 {cdkerr.KindAssembly, `missing "templateFile" property in cloud assembly manifest`},
	"cloud-assembly-api/tree-no-file-property":                {cdkerr.KindAssembly, `missing "file" property`},
	"cloud-assembly-api/logical-id-map":                       {cdkerr.KindAssembly, "JSON string into Go []string"},
	"cloud-assembly-api/invalid-env-format":                   {cdkerr.KindAssembly, `unable to parse environment specification "awsx://37736633/us-region-1"`},
	"manifest-from-the-future":                                {cdkerr.KindToolkit, "schema version mismatch"},
}

// TestLoadFixtures loads every well-formed fixture, and checks each bad one fails as it should.
func TestLoadFixtures(t *testing.T) {
	for _, name := range fixtures.Assemblies() {
		t.Run(name, func(t *testing.T) {
			if bad, ok := badFixtures[name]; ok {
				loadFixtureErr(t, name, bad.kind, bad.want)
				return
			}
			loadFixture(t, name)
		})
	}
}

func TestEmptyAssembly(t *testing.T) {
	a := loadFixture(t, "cloud-assembly-api/empty")
	if len(a.Artifacts) != 0 || len(a.Stacks()) != 0 || a.Tree() != nil || a.Manifest.Version != "0.0.0" {
		t.Errorf("empty assembly = %+v", a)
	}
	if a.Runtime.Libraries == nil || len(a.Runtime.Libraries) != 0 {
		t.Errorf("Runtime = %+v, want empty libraries, as upstream defaults them", a.Runtime)
	}
}

func TestSingleStack(t *testing.T) {
	a := loadFixture(t, "cloud-assembly-api/single-stack")
	if len(a.Artifacts) != 2 || len(a.Stacks()) != 1 || a.Manifest.Missing != nil {
		t.Fatalf("artifacts %q, stacks %q, missing %v", ids(a.Artifacts), ids(a.Stacks()), a.Manifest.Missing)
	}
	s := a.Stacks()[0]
	if s.ID != "MyStackName" || s.StackName != "MyStackName" || s.HierarchicalID() != "MyStackName" || s.TemplateFile != "template.json" {
		t.Errorf("stack = ID %q, name %q, hierarchical ID %q, template %q", s.ID, s.StackName, s.HierarchicalID(), s.TemplateFile)
	}
	if len(s.Dependencies) != 0 || len(s.Messages) != 0 || s.Metadata.Len() != 0 {
		t.Errorf("stack has dependencies %v, messages %v, %d metadata paths; want none", s.Dependencies, s.Messages, s.Metadata.Len())
	}
	if s.Assembly != a {
		t.Error("stack's Assembly is not the assembly it was loaded from")
	}
	if tree := a.Tree(); tree == nil || tree.File != "foo.tree.json" {
		t.Errorf("Tree() = %+v, want foo.tree.json", tree)
	}
}

// TestArtifactOrderAndDependencies checks that artifacts keep the manifest's order, as toolkit-lib loads them (topoSort: false), and that dependencies resolve.
// Upstream's own test of this fixture sorts topologically, which the toolkit never does.
func TestArtifactOrderAndDependencies(t *testing.T) {
	a := loadFixture(t, "cloud-assembly-api/depends")
	var manifestOrder []string
	for id := range a.Manifest.Artifacts.Keys() {
		manifestOrder = append(manifestOrder, id)
	}
	if got := ids(a.Artifacts); !slices.Equal(got, manifestOrder) {
		t.Errorf("artifacts = %q, want manifest order %q", got, manifestOrder)
	}
	want := map[string][]string{"StackA": nil, "StackB": {"StackC", "StackD"}, "StackC": {"StackD"}, "StackD": nil}
	for _, s := range a.Stacks() {
		if got := ids(s.Dependencies); !slices.Equal(got, want[s.ID]) {
			t.Errorf("%s depends on %q, want %q", s.ID, got, want[s.ID])
		}
	}
}

// TestArrayIndexIDsFirst checks upstream's JavaScript object order: IDs that are array indexes come first, in ascending numeric order.
func TestArrayIndexIDsFirst(t *testing.T) {
	m := Manifest{Version: SchemaVersion}
	for _, id := range []string{"b", "10", "a", "2", "01", "4294967295"} {
		m.Artifacts.Set(id, ArtifactManifest{Type: ArtifactTypeAssetManifest, Properties: []byte(`{"file":"assets.json"}`)})
	}
	a, err := Load(writeAssembly(t, m), LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// 01 and 4294967295 are not array indexes: one has a leading zero, and the other is past the largest index.
	if got, want := ids(a.Artifacts), []string{"2", "10", "b", "a", "01", "4294967295"}; !slices.Equal(got, want) {
		t.Errorf("artifacts = %q, want %q", got, want)
	}
}

// writeAssembly writes m as the manifest of a new assembly directory and returns the directory.
func writeAssembly(t *testing.T, m Manifest, files ...string) string {
	t.Helper()
	dir := t.TempDir()
	b, err := json.Marshal(&m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ManifestFile), b, 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(files); i += 2 {
		if err := os.WriteFile(filepath.Join(dir, files[i]), []byte(files[i+1]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestUnknownArtifactTypesAreDropped(t *testing.T) {
	a := loadFixture(t, "cross-stack-references")
	if _, ok := a.Manifest.Artifacts.Get("aws-cdk-lib/feature-flag-report"); !ok {
		t.Fatal("fixture has no feature flag report")
	}
	if _, ok := a.Artifact("aws-cdk-lib/feature-flag-report"); ok {
		t.Error("the feature flag report is an artifact; upstream drops it")
	}
	if got, want := ids(a.Artifacts), []string{"Producer.assets", "Producer", "Consumer.assets", "Consumer", "Tree"}; !slices.Equal(got, want) {
		t.Errorf("artifacts = %q, want %q", got, want)
	}
	consumer, err := a.StackByName("consumer-with-its-own-name")
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(consumer.Dependencies); !slices.Equal(got, []string{"Producer", "Consumer.assets"}) {
		t.Errorf("Consumer depends on %q", got)
	}
}

func TestMessages(t *testing.T) {
	s := loadFixture(t, "cloud-assembly-api/messages").Stacks()[0]
	var got []string
	for _, m := range s.Messages {
		text, err := m.Entry.Message()
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, string(m.Level)+" "+m.ID+" "+text)
	}
	// The aws:foo entry is not an annotation.
	want := []string{"warning foo boom", "error foo error!!", "info bar info?"}
	if !slices.Equal(got, want) {
		t.Errorf("messages = %q, want %q", got, want)
	}
}

// TestAdditionalMetadata checks that entries in the additional metadata file come first, then the manifest's own, merged by path.
func TestAdditionalMetadata(t *testing.T) {
	var m Manifest
	m.Version = SchemaVersion
	stack := ArtifactManifest{
		Type:                   ArtifactTypeStack,
		Environment:            "aws://123456789012/us-east-1",
		Properties:             []byte(`{"templateFile":"t.json"}`),
		AdditionalMetadataFile: "Stack.metadata.json",
	}
	stack.Metadata.Set("/Stack/B", []MetadataEntry{{Type: MetadataTypeWarning, Data: []byte(`"from the manifest"`)}})
	stack.Metadata.Set("/Stack/C", []MetadataEntry{{Type: MetadataTypeInfo, Data: []byte(`"only in the manifest"`)}})
	m.Artifacts.Set("Stack", stack)
	dir := writeAssembly(t, m, "Stack.metadata.json", `{
		"/Stack/A": [{"type": "aws:cdk:logicalId", "data": "A"}],
		"/Stack/B": [{"type": "aws:cdk:error", "data": "from the file"}]
	}`)

	a, err := Load(dir, LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s := a.Stacks()[0]
	if got := slices.Collect(s.Metadata.Keys()); !slices.Equal(got, []string{"/Stack/A", "/Stack/B", "/Stack/C"}) {
		t.Errorf("metadata paths = %q", got)
	}
	var got []string
	for _, msg := range s.Messages {
		text, _ := msg.Entry.Message()
		got = append(got, msg.ID+" "+text)
	}
	if want := []string{"/Stack/B from the file", "/Stack/B from the manifest", "/Stack/C only in the manifest"}; !slices.Equal(got, want) {
		t.Errorf("messages = %q, want %q", got, want)
	}

	// A synthesized stack keeps all its metadata in the file.
	s = loadFixture(t, "multiple-environments").Stacks()[0]
	if _, ok := s.Metadata.Get("/Stack1/NewBucketNameInStack1/Resource"); !ok || s.Manifest.Metadata.Len() != 0 {
		t.Errorf("multiple-environments Stack1: metadata paths %q, manifest has %d", slices.Collect(s.Metadata.Keys()), s.Manifest.Metadata.Len())
	}
}

func TestStackLookups(t *testing.T) {
	a := loadFixture(t, "cloud-assembly-api/multiple-stacks-same-name")
	for _, id := range []string{"stack1", "stack2"} {
		s, err := a.StackByID(id)
		if err != nil || s.ID != id || s.StackName != "the-physical-name-of-the-stack" {
			t.Errorf("StackByID(%s) = %+v, %v", id, s, err)
		}
	}
	if _, err := a.StackByName("the-physical-name-of-the-stack"); err == nil || !strings.Contains(err.Error(), `multiple stacks with the stack name "the-physical-name-of-the-stack" (stack1,stack2)`) {
		t.Errorf("StackByName of a shared name: error = %v", err)
	}
	if _, err := a.StackByName("nope"); !errors.Is(err, cdkerr.ErrAssembly) {
		t.Errorf("StackByName of an unknown name: error = %v, want an assembly error", err)
	}
	if _, err := a.StackByID("nope"); !errors.Is(err, cdkerr.ErrAssembly) {
		t.Errorf("StackByID of an unknown ID: error = %v, want an assembly error", err)
	}

	single := loadFixture(t, "cloud-assembly-api/single-stack")
	byID, _ := single.StackByID("MyStackName")
	byName, _ := single.StackByName("MyStackName")
	if byID == nil || byID != byName {
		t.Errorf("StackByID and StackByName found %p and %p, want the same stack", byID, byName)
	}
}

func TestNestedAssemblies(t *testing.T) {
	a := loadFixture(t, "cloud-assembly-api/nested-assemblies")
	for id, name := range map[string]string{"topLevelStack": "topLevelStack", "stack1": "first-stack", "stack2": "second-stack"} {
		s, err := a.StackByID(id)
		if err != nil || s.StackName != name {
			t.Errorf("StackByID(%s) = %+v, %v; want stack name %s", id, s, err, name)
		}
	}
	if got := ids(a.StacksRecursively()); !slices.Equal(got, []string{"topLevelStack", "stack1", "stack2"}) {
		t.Errorf("StacksRecursively() = %q, want each assembly's stacks in turn", got)
	}
	nested := a.NestedAssemblies()
	if len(nested) != 1 || nested[0].DirectoryName != "subassembly" || nested[0].DisplayName != "subassembly" || nested[0].Nested.Dir != filepath.Join(a.Dir, "subassembly") {
		t.Errorf("NestedAssemblies() = %+v", nested)
	}
	if _, err := a.StackByName("first-stack"); err == nil {
		t.Error("StackByName found a nested assembly's stack; upstream searches the top level only")
	}

	stages := loadFixture(t, "stages")
	if got := ids(stages.StacksRecursively()); !slices.Equal(got, []string{"DevNetwork50E7350E", "DevServiceED593074", "ProdNetwork2D2E7D69", "ProdServiceC810982D"}) {
		t.Errorf("stages: StacksRecursively() = %q", got)
	}
}

func TestAssetManifestArtifact(t *testing.T) {
	a := loadFixture(t, "stack-with-file-and-image-assets")
	manifests := a.AssetManifests()
	if len(manifests) != 1 || manifests[0].File != filepath.Join(a.Dir, "Assets.assets.json") || manifests[0].RequiresBootstrapStackVersion != 6 {
		t.Fatalf("AssetManifests() = %+v", manifests)
	}
	m, err := manifests[0].ReadManifest()
	if err != nil || m.Files.Len() != 2 || m.DockerImages.Len() != 1 {
		t.Errorf("ReadManifest() = %d files, %d images, %v", m.Files.Len(), m.DockerImages.Len(), err)
	}
}

func TestOldAssembly(t *testing.T) {
	// A manifest from CDK 0.36 still loads.
	loadFixture(t, "cloud-assembly-api/single-stack-0.36")
}

func TestVersionCheck(t *testing.T) {
	err := loadFixtureErr(t, "cloud-assembly-schema/high-version", cdkerr.KindToolkit, "cloud assembly schema version mismatch: maximum schema version supported is 54.x.x, but found 99.99.99")
	if !errors.Is(err, cdkerr.ErrAssemblyVersionMismatch) {
		t.Errorf("error = %v, want one matching ErrAssemblyVersionMismatch", err)
	}
	if _, err := Load(fixtures.CloudAssembly(t, "cloud-assembly-schema/high-version"), LoadOptions{SkipVersionCheck: true}); err != nil {
		t.Errorf("Load with SkipVersionCheck: %v", err)
	}
	if !errors.Is(loadFixtureErr(t, "manifest-from-the-future", cdkerr.KindToolkit, "schema version mismatch"), cdkerr.ErrAssemblyVersionMismatch) {
		t.Error("manifest-from-the-future loaded without a version mismatch")
	}
	loadFixtureErr(t, "cloud-assembly-schema/invalid-version", cdkerr.KindAssembly, `invalid semver string "version"`)

	// Older versions, and the current one, are fine.
	loadFixture(t, "cloud-assembly-schema/only-version")
	loadFixture(t, "stages")

	// A nested assembly is checked too, and inherits the option.
	var nested, parent Manifest
	nested.Version = "99.0.0"
	parent.Version = SchemaVersion
	parent.Artifacts.Set("Stage", ArtifactManifest{Type: ArtifactTypeNestedAssembly, Properties: []byte(`{"directoryName":"stage"}`)})
	dir := writeAssembly(t, parent)
	b, _ := json.Marshal(&nested)
	if err := os.Mkdir(filepath.Join(dir, "stage"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stage", ManifestFile), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir, LoadOptions{}); !errors.Is(err, cdkerr.ErrAssemblyVersionMismatch) {
		t.Errorf("nested assembly at 99.0.0: error = %v, want a version mismatch", err)
	}
	if _, err := Load(dir, LoadOptions{SkipVersionCheck: true}); err != nil {
		t.Errorf("nested assembly at 99.0.0 with SkipVersionCheck: %v", err)
	}
}

func TestMajorVersion(t *testing.T) {
	for v, want := range map[string]int{"54.0.0": 54, "0.0.0": 0, "v12.3.4": 12, "1.2.3-rc.1+build.5": 1} {
		if got, err := majorVersion(v); err != nil || got != want {
			t.Errorf("majorVersion(%q) = %d, %v; want %d", v, got, err, want)
		}
	}
	for _, v := range []string{"", "version", "54", "54.0", "01.0.0", "1.2.3.4"} {
		if _, err := majorVersion(v); err == nil {
			t.Errorf("majorVersion(%q) succeeded, want an error", v)
		}
	}
}

func TestLoadErrors(t *testing.T) {
	if _, err := Load(t.TempDir(), LoadOptions{}); !errors.Is(err, cdkerr.ErrAssembly) || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Load of a directory without a manifest: error = %v, want an assembly error wrapping ErrNotExist", err)
	}

	var m Manifest
	m.Version = SchemaVersion
	m.Artifacts.Set("Stage", ArtifactManifest{Type: ArtifactTypeNestedAssembly, Properties: []byte(`{}`)})
	if _, err := Load(writeAssembly(t, m), LoadOptions{}); err == nil || !strings.Contains(err.Error(), `missing "directoryName"`) {
		t.Errorf("nested assembly without a directory: error = %v", err)
	}

	m = Manifest{Version: SchemaVersion}
	m.Artifacts.Set("Stack", ArtifactManifest{Type: ArtifactTypeStack, Environment: "aws://1/r", Properties: []byte(`{"templateFile":"t.json"}`), AdditionalMetadataFile: "missing.json"})
	if _, err := Load(writeAssembly(t, m), LoadOptions{}); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing additional metadata file: error = %v", err)
	}
}
