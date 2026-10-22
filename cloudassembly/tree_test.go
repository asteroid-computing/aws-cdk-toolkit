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
	"regexp"
	"slices"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
)

// someTree is the tree of upstream's tree.test.ts.
const someTree = `{
	"id": "App", "path": "",
	"children": {
		"Tree": {"id": "Tree", "path": "Tree", "constructInfo": {"fqn": "aws-cdk-lib.Construct", "version": "1.162.0"}},
		"stack": {
			"id": "stack", "path": "stack",
			"children": {
				"bucket": {
					"id": "bucket", "path": "stack/bucket",
					"children": {
						"Resource": {
							"id": "Resource", "path": "stack/bucket/Resource",
							"attributes": {"aws:cdk:cloudformation:type": "AWS::S3::Bucket", "aws:cdk:cloudformation:props": {}},
							"constructInfo": {"fqn": "@aws-cdk/aws-s3.CfnBucket", "version": "1.162.0"}
						}
					},
					"constructInfo": {"fqn": "@aws-cdk/aws-s3.Bucket", "version": "1.162.0"}
				},
				"CDKMetadata": {
					"id": "CDKMetadata", "path": "stack/CDKMetadata",
					"children": {
						"Default": {"id": "Default", "path": "stack/CDKMetadata/Default", "constructInfo": {"fqn": "aws-cdk-lib.CfnResource", "version": "1.162.0"}},
						"Condition": {"id": "Condition", "path": "stack/CDKMetadata/Condition", "constructInfo": {"fqn": "aws-cdk-lib.CfnCondition", "version": "1.162.0"}}
					},
					"constructInfo": {"fqn": "aws-cdk-lib.Construct", "version": "1.162.0"}
				}
			},
			"constructInfo": {"fqn": "aws-cdk-lib.Stack", "version": "1.162.0"}
		}
	},
	"constructInfo": {"fqn": "aws-cdk-lib.App", "version": "1.162.0"}
}`

func decodeTree(t *testing.T, s string) *ConstructNode {
	t.Helper()
	var n *ConstructNode
	if err := json.Unmarshal([]byte(s), &n); err != nil {
		t.Fatal(err)
	}
	return n
}

// some is upstream's some, written with Walk.
func some(n *ConstructNode, pred func(*ConstructNode) bool) bool {
	for c := range n.Walk() {
		if pred(c) {
			return true
		}
	}
	return false
}

// Ported from upstream's tree.test.ts.
func TestWalk(t *testing.T) {
	tree := decodeTree(t, someTree)
	if !some(tree, func(n *ConstructNode) bool {
		return n.ConstructInfo != nil && n.ConstructInfo.FQN == "@aws-cdk/aws-s3.Bucket"
	}) {
		t.Error("the tree has no @aws-cdk/aws-s3.Bucket")
	}
	if some(tree, func(n *ConstructNode) bool {
		return n.ConstructInfo != nil && n.ConstructInfo.FQN == "@aws-cdk/aws-lambda.Function"
	}) {
		t.Error("the tree has a @aws-cdk/aws-lambda.Function")
	}
	childless := decodeTree(t, `{"id": "App", "path": "", "constructInfo": {"fqn": "aws-cdk-lib.App", "version": "1.162.0"}}`)
	if some(childless, func(n *ConstructNode) bool { return n.Path != "" }) {
		t.Error("a childless tree has a node with a path")
	}
	if some(nil, func(*ConstructNode) bool { return true }) {
		t.Error("a nil tree has a node")
	}

	// Depth first, each node before its children, and array-index IDs first, as JavaScript orders an object's keys.
	var paths []string
	for n := range decodeTree(t, `{"id": "App", "path": "", "children": {"b": {"id": "b", "path": "b", "children": {"c": {"id": "c", "path": "b/c"}}}, "1": {"id": "1", "path": "1"}, "a": {"id": "a", "path": "a"}, "0": {"id": "0", "path": "0"}}}`).Walk() {
		paths = append(paths, n.Path)
		if n.Path == "a" {
			break
		}
	}
	if want := []string{"", "0", "1", "b", "b/c", "a"}; !slices.Equal(paths, want) {
		t.Errorf("walked %q, want %q", paths, want)
	}
}

func TestReadTreeFile(t *testing.T) {
	// Ported from upstream's tree.test.ts.
	tree, err := ReadTreeFile(treeFixture(t, "built-with-1_144_0"))
	if err != nil || tree == nil || tree.ID != "App" {
		t.Errorf("ReadTreeFile(built-with-1_144_0) = %+v, %v; want the App node", tree, err)
	}
	if _, err := ReadTreeFile(filepath.Join(t.TempDir(), "tree.json")); !errors.Is(err, cdkerr.ErrAssembly) || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ReadTreeFile of a missing file: error = %v, want an assembly error wrapping ErrNotExist", err)
	}

	bad := filepath.Join(t.TempDir(), "tree.json")
	if err := os.WriteFile(bad, []byte(`{"tree": []}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadTreeFile(bad); !errors.Is(err, cdkerr.ErrAssembly) {
		t.Errorf("ReadTreeFile of a malformed tree: error = %v, want an assembly error", err)
	}
}

// treeFixture writes the tree.json of one of upstream's cloud-assembly-trees fixtures to a file, and returns its path.
func treeFixture(t *testing.T, name string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "tree.json")
	if err := os.WriteFile(file, fixtures.ReadFile(t, "cloud-assembly-trees/"+name+"/tree.json"), 0o644); err != nil {
		t.Fatal(err)
	}
	return file
}

// The versions upstream's notices tests rely on these fixtures having.
func TestConstructLibraryVersion(t *testing.T) {
	for name, want := range map[string]string{
		"built-with-1_144_0":                     "1.144.0", // @aws-cdk/core
		"built-with-2_12_0":                      "2.12.0",
		"experimental-module":                    "2.8.0",
		"experimental-module-pre-release-semver": "", // 0.0.0
	} {
		tree, err := ReadTreeFile(treeFixture(t, name))
		if err != nil {
			t.Fatal(err)
		}
		if got := ConstructLibraryVersion(tree); got != want {
			t.Errorf("%s: ConstructLibraryVersion = %q, want %q", name, got, want)
		}
	}
	if got := ConstructLibraryVersion(decodeTree(t, someTree)); got != "1.162.0" {
		t.Errorf("ConstructLibraryVersion of upstream's test tree = %q", got)
	}
	if got := ConstructLibraryVersion(nil); got != "" {
		t.Errorf("ConstructLibraryVersion(nil) = %q", got)
	}
}

func TestReadTree(t *testing.T) {
	tree, err := loadFixture(t, "stages").ReadTree()
	if err != nil {
		t.Fatal(err)
	}
	// Read from the fixture app's go.mod, so that a Dependabot bump regenerating the fixtures still passes.
	mod, err := os.ReadFile(filepath.Join("..", "internal", "fixtures", "apps", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^\s*github\.com/aws/aws-cdk-go/awscdk/v2 v(\S+)`).FindSubmatch(mod)
	if m == nil {
		t.Fatal("the fixture app's go.mod doesn't require aws-cdk-go")
	}
	if got, want := ConstructLibraryVersion(tree), string(m[1]); got != want {
		t.Errorf("the fixture app's library version = %q, want %q, the aws-cdk-go version it requires", got, want)
	}

	if tree, err := testAssembly(t, testStack{id: "Stack"}).ReadTree(); tree != nil || err != nil {
		t.Errorf("ReadTree without a tree artifact = %v, %v; want nil, nil", tree, err)
	}

	a := loadFixture(t, "stages")
	if err := os.Remove(filepath.Join(a.Dir, a.Tree().File)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ReadTree(); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ReadTree with the tree file gone: error = %v", err)
	}
}

// Every resource of every stack the fixture app synthesizes resolves to the construct that defines it.
func TestResourceMetadataOfFixtureApp(t *testing.T) {
	checked := 0
	for _, name := range fixtures.AppAssemblies() {
		for _, s := range loadFixture(t, name).StacksRecursively() {
			template, err := s.ReadTemplate()
			if err != nil {
				t.Fatal(err)
			}
			resources, _ := template["Resources"].(map[string]any)
			for logicalID := range resources {
				checked++
				if m, ok := s.ResourceMetadata(logicalID); !ok || m.ConstructPath == "" {
					t.Errorf("%s: stack %s: ResourceMetadata(%q) = %+v, %v", name, s.ID, logicalID, m, ok)
				}
			}
		}
	}
	if checked < 10 {
		t.Errorf("checked %d resources; the fixture app's stacks have more", checked)
	}
}

func TestResourceMetadata(t *testing.T) {
	consumer, err := loadFixture(t, "cross-stack-references").StackByName("consumer-with-its-own-name")
	if err != nil {
		t.Fatal(err)
	}
	m, ok := consumer.ResourceMetadata("BucketName742CD8B0")
	// The construct path starts with the stack's ID, not its name, so it keeps that prefix, as upstream's does.
	if !ok || m.ConstructPath != "Consumer/BucketName" || m.Entry.Type != MetadataTypeLogicalID {
		t.Errorf("ResourceMetadata(BucketName742CD8B0) = %+v, %v", m, ok)
	}
	if _, ok := consumer.ResourceMetadata("Nope"); ok {
		t.Error("ResourceMetadata found a resource that does not exist")
	}

	for _, tt := range []struct{ path, stackName, want string }{
		{"/MyStack/MyBucket/Resource", "MyStack", "MyBucket"},
		{"/MyStack/MyBucket/Policy", "MyStack", "MyBucket/Policy"},
		{"/MyStack/Resource/Resource", "MyStack", "Resource"},
		{"/Other/MyBucket/Resource", "MyStack", "Other/MyBucket"},
		{"/MyStackX/B", "MyStack", "MyStackX/B"},
		{"/MyStack/B", "", "MyStack/B"},
	} {
		if got := simplifyConstructPath(tt.path, tt.stackName); got != tt.want {
			t.Errorf("simplifyConstructPath(%q, %q) = %q, want %q", tt.path, tt.stackName, got, tt.want)
		}
	}
}
