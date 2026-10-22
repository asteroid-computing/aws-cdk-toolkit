// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package workgraph

import (
	"context"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
)

// The tests of upstream's work-graph-builder.test.ts, on assemblies written as upstream's CloudAssemblyBuilder writes them, and given to Build as their stacks, as both upstream callers give the builder stacks and their asset manifests.

// asm writes a cloud assembly to a new directory and loads it.
type asm struct {
	t         *testing.T
	dir       string
	artifacts []string // the artifacts' manifest entries, as JSON members, in order
}

func newAsm(t *testing.T) *asm {
	return &asm{t: t, dir: t.TempDir()}
}

// stack adds a stack, upstream's addStack, with an optional display name.
func (a *asm) stack(id, displayName string, deps ...string) {
	a.write(id+".template.json", "{}")
	entry := map[string]any{"type": cloudassembly.ArtifactTypeStack, "environment": "aws://11111/us-east-1", "properties": map[string]any{"templateFile": id + ".template.json"}}
	if len(deps) > 0 {
		entry["dependencies"] = deps
	}
	if displayName != "" {
		entry["displayName"] = displayName
	}
	a.add(id, entry)
}

// assets adds an asset manifest with file assets, upstream's addAssets.
func (a *asm) assets(id string, files map[string]any, deps ...string) {
	b, err := json.Marshal(map[string]any{"version": cloudassembly.SchemaVersion, "files": files}, json.Deterministic(true))
	if err != nil {
		a.t.Fatal(err)
	}
	a.write(id+".json", string(b))
	entry := map[string]any{"type": cloudassembly.ArtifactTypeAssetManifest, "properties": map[string]any{"file": id + ".json"}}
	if len(deps) > 0 {
		entry["dependencies"] = deps
	}
	a.add(id, entry)
}

func (a *asm) add(id string, entry map[string]any) {
	b, err := json.Marshal(entry, json.Deterministic(true))
	if err != nil {
		a.t.Fatal(err)
	}
	k, _ := json.Marshal(id)
	a.artifacts = append(a.artifacts, string(k)+":"+string(b))
}

func (a *asm) write(name, content string) {
	if err := os.WriteFile(filepath.Join(a.dir, name), []byte(content), 0o644); err != nil {
		a.t.Fatal(err)
	}
}

// load writes the manifest and loads the assembly.
func (a *asm) load() *cloudassembly.Assembly {
	a.t.Helper()
	a.write(cloudassembly.ManifestFile, `{"version": "`+cloudassembly.SchemaVersion+`", "artifacts": {`+strings.Join(a.artifacts, ",")+`}}`)
	loaded, err := cloudassembly.Load(a.dir, cloudassembly.LoadOptions{})
	if err != nil {
		a.t.Fatal(err)
	}
	return loaded
}

// file is a file asset with one destination per bucket.
func file(path string, buckets map[string]string) map[string]any {
	dests := map[string]any{}
	for id, bucket := range buckets {
		dests[id] = map[string]any{"bucketName": bucket, "objectKey": "key"}
	}
	return map[string]any{"source": map[string]any{"path": path}, "destinations": dests}
}

// addSomeStacksAndAssets is upstream's: stack2 depends on stack1 and on an asset manifest that depends on stack0.
func addSomeStacksAndAssets(a *asm, prefix string) {
	display := func(id string) string {
		if prefix == "" {
			return ""
		}
		return prefix + id
	}
	a.stack("stack0", display("stack0"))
	a.assets("stack2assets", map[string]any{"F1": file("xyz", map[string]string{"D1": "bucket"})}, "stack0")
	a.stack("stack1", display("stack1"))
	a.stack("stack2", display("stack2"), "stack2assets", "stack1")
}

func mustBuild(t *testing.T, stacks []*cloudassembly.Stack, opts BuildOptions) *Graph {
	t.Helper()
	g, err := Build(stacks, opts)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// withPrefix returns the IDs of g's nodes that start with prefix.
func withPrefix(g *Graph, prefix string) []string {
	var out []string
	for n := range g.Nodes() {
		if strings.HasPrefix(n.Info().ID, prefix) {
			out = append(out, n.Info().ID)
		}
	}
	return out
}

func wantDependsOn(t *testing.T, g *Graph, id string, want ...string) {
	t.Helper()
	deps := g.dependencies(id)
	for _, w := range want {
		if !slices.Contains(deps, w) {
			t.Errorf("%s depends on %v, want %s among them", id, deps, w)
		}
	}
}

func TestBuildSomeStacksAndAssets(t *testing.T) {
	a := newAsm(t)
	addSomeStacksAndAssets(a, "")
	stacks := a.load().Stacks()
	t.Run("stack depends on the asset publishing step", func(t *testing.T) {
		g := mustBuild(t, stacks, BuildOptions{})
		publish := withPrefix(g, "publish-F1-")
		if len(publish) != 1 {
			t.Fatalf("publish nodes = %v, want one", publish)
		}
		wantDependsOn(t, g, "stack2", publish[0])
	})
	t.Run("asset publishing step depends on asset building step", func(t *testing.T) {
		g := mustBuild(t, stacks, BuildOptions{})
		wantDependsOn(t, g, withPrefix(g, "publish-F1-")[0], withPrefix(g, "build-F1-")[0])
	})
	t.Run("with prebuild off, asset building inherits dependencies from their parent stack", func(t *testing.T) {
		g := mustBuild(t, stacks, BuildOptions{JustInTime: true})
		wantDependsOn(t, g, withPrefix(g, "build-F1-")[0], "stack0", "stack1")
	})
	t.Run("with prebuild on, assets only have their own dependencies", func(t *testing.T) {
		g := mustBuild(t, stacks, BuildOptions{})
		build := withPrefix(g, "build-F1-")[0]
		wantDependsOn(t, g, build, "stack0")
		if slices.Contains(g.dependencies(build), "stack1") {
			t.Errorf("%s depends on stack1, its parent's dependency, with prebuild on", build)
		}
	})
}

func TestBuildTreeMetadataIsIgnored(t *testing.T) {
	a := newAsm(t)
	a.add("tree", map[string]any{"type": cloudassembly.ArtifactTypeTree, "properties": map[string]any{"file": "doesnotexist.json"}})
	g := mustBuild(t, a.load().Stacks(), BuildOptions{})
	if n := len(slices.Collect(g.Nodes())); n != 0 {
		t.Errorf("%d nodes, want none", n)
	}
}

func TestBuildNestedAssemblies(t *testing.T) {
	// Upstream builds a nested assembly artifact's graph with an ID prefix; no caller passes one, so here the selection holds both assemblies' stacks, the nested ones with display names, as synthesis gives a stage's stacks.
	root, nested := newAsm(t), newAsm(t)
	addSomeStacksAndAssets(root, "")
	addSomeStacksAndAssets(nested, "Nested/")
	g := mustBuild(t, append(root.load().Stacks(), nested.load().Stacks()...), BuildOptions{})
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		work := 0
		count := func() {
			mu.Lock()
			defer mu.Unlock()
			work++
		}
		_, err := Run(t.Context(), testIO(), g, each(10), Actions[struct{}]{
			Stack:        func(context.Context, *StackNode) (struct{}, error) { count(); return struct{}{}, nil },
			AssetPublish: func(context.Context, *AssetPublishNode) error { count(); return nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		// The asset is shared between the two assemblies: 3 stacks, 1 asset, and 3 stacks.
		if work != 7 {
			t.Errorf("%d actions, want 7", work)
		}
	})
}

func TestBuildUnselectedDependencies(t *testing.T) {
	a := newAsm(t)
	a.stack("stackA", "")
	a.stack("stackB", "", "stackA")
	stacks := a.load().Stacks()
	i := slices.IndexFunc(stacks, func(s *cloudassembly.Stack) bool { return s.ID == "stackB" })
	g := mustBuild(t, stacks[i:i+1], BuildOptions{})
	if deps := g.dependencies("stackB"); len(deps) != 0 {
		t.Errorf("stackB depends on %v, want nothing", deps)
	}
}

// traverse runs g one node at a time and returns the nodes in the order they ran, as upstream's traverseAndRecord does.
func traverse(t *testing.T, g *Graph, markers bool) []string {
	t.Helper()
	var out []string
	record := func(n Node) { out = append(out, n.Info().ID) }
	synctest.Test(t, func(t *testing.T) {
		_, err := Run(t.Context(), testIO(), g, each(1), Actions[struct{}]{
			Stack:        func(_ context.Context, n *StackNode) (struct{}, error) { record(n); return struct{}{}, nil },
			AssetBuild:   func(_ context.Context, n *AssetBuildNode) error { record(n); return nil },
			AssetPublish: func(_ context.Context, n *AssetPublishNode) error { record(n); return nil },
			Marker: func(_ context.Context, n *MarkerNode) error {
				if markers {
					record(n)
				}
				return nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	})
	return out
}

// wantTraversal checks got against want, where an entry ending in "-" matches any ID it starts.
func wantTraversal(t *testing.T, got, want []string) {
	t.Helper()
	ok := len(got) == len(want)
	for i := 0; ok && i < len(want); i++ {
		ok = got[i] == want[i] || strings.HasSuffix(want[i], "-") && strings.HasPrefix(got[i], want[i])
	}
	if !ok {
		t.Errorf("traversal = %v, want %v", got, want)
	}
}

func TestBuildWithAssets(t *testing.T) {
	shared := map[string]any{"work-graph-builder.test.js": file("dir", map[string]string{"D1": "bucket"})}
	t.Run("assets with shared contents between dependant stacks", func(t *testing.T) {
		a := newAsm(t)
		a.stack("StackA", "", "StackA.assets")
		a.assets("StackA.assets", shared)
		a.stack("StackB", "", "StackB.assets", "StackA")
		a.assets("StackB.assets", shared)
		g := mustBuild(t, a.load().Stacks(), BuildOptions{})
		wantTraversal(t, traverse(t, g, false), []string{"build-work-graph-builder.test.js-", "publish-work-graph-builder.test.js-", "StackA", "StackB"})
	})
	complexCycle := func(t *testing.T) []*cloudassembly.Stack {
		// A -> B -> C, and A and C share an asset, whose publish waits for B, A's dependency, which waits for C, which waits for the publish.
		a := newAsm(t)
		a.stack("StackA", "", "StackA.assets", "StackB")
		a.assets("StackA.assets", shared)
		a.stack("StackB", "", "StackC")
		a.stack("StackC", "", "StackC.assets")
		a.assets("StackC.assets", shared)
		return a.load().Stacks()
	}
	t.Run("a more complex way to make a cycle", func(t *testing.T) {
		g := mustBuild(t, complexCycle(t), BuildOptions{})
		if cycle := g.FindCycle(); cycle != nil {
			t.Errorf("cycle %v, want none", cycle)
		}
	})
	t.Run("a more complex way to make a cycle, with just-in-time builds, keeps the publish's wait for its build", func(t *testing.T) {
		// I.1-D7: upstream removes the publish's wait for its build here, and publishes before building.
		g := mustBuild(t, complexCycle(t), BuildOptions{JustInTime: true})
		if cycle := g.FindCycle(); cycle != nil {
			t.Fatalf("cycle %v, want none", cycle)
		}
		publish := withPrefix(g, "publish-")[0]
		wantDependsOn(t, g, publish, withPrefix(g, "build-")[0])
		wantTraversal(t, traverse(t, g, false), []string{"build-", "publish-", "StackC", "StackB", "StackA"})
	})
	t.Run("the same asset to different destinations is only built once", func(t *testing.T) {
		a := newAsm(t)
		a.stack("StackA", "", "StackA.assets")
		a.assets("StackA.assets", map[string]any{"abcdef": file("dir", map[string]string{"D1": "bucket1", "D2": "bucket2"})})
		a.stack("StackB", "", "StackB.assets", "StackA")
		a.assets("StackB.assets", map[string]any{"abcdef": file("dir", map[string]string{"D3": "bucket3"})})
		g := mustBuild(t, a.load().Stacks(), BuildOptions{})
		// One build, several publishes, and the asset's start and end markers as tight as they can be.
		wantTraversal(t, traverse(t, g, true), []string{"start-abcdef", "build-abcdef-", "publish-abcdef-", "publish-abcdef-", "StackA", "publish-abcdef-", "end-abcdef", "StackB"})
	})
	t.Run("different parameters for the same named definition are both published", func(t *testing.T) {
		a := newAsm(t)
		a.stack("StackA", "", "StackA.assets")
		a.assets("StackA.assets", map[string]any{"abcdef": file("dir", map[string]string{"D": "bucket1"})})
		a.stack("StackB", "", "StackB.assets", "StackA")
		a.assets("StackB.assets", map[string]any{"abcdef": file("dir", map[string]string{"D": "bucket2"})})
		g := mustBuild(t, a.load().Stacks(), BuildOptions{})
		wantTraversal(t, traverse(t, g, false), []string{"build-abcdef-", "publish-abcdef-", "StackA", "publish-abcdef-", "StackB"})
	})
}

func TestBuildDestroy(t *testing.T) {
	a := newAsm(t)
	a.stack("stackA", "")
	a.assets("stackBassets", map[string]any{"F1": file("xyz", map[string]string{"D1": "bucket"})})
	a.stack("stackB", "", "stackA", "stackBassets")
	a.stack("stackC", "", "stackA", "stackB")
	a.stack("unselected", "")
	a.stack("stackD", "", "unselected")
	stacks := slices.DeleteFunc(a.load().Stacks(), func(s *cloudassembly.Stack) bool { return s.ID == "unselected" })
	g, err := BuildDestroy(stacks)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for n := range g.Nodes() {
		if _, ok := n.(*StackNode); !ok || n.Info().Priority != 0 {
			t.Errorf("node %s is %T with priority %d, want a stack with priority 0", n.Info().ID, n, n.Info().Priority)
		}
		ids = append(ids, n.Info().ID)
	}
	if want := []string{"stackA", "stackB", "stackC", "stackD"}; !slices.Equal(ids, want) {
		t.Errorf("nodes = %v, want %v, with no asset nodes", ids, want)
	}
	for id, want := range map[string][]string{"stackA": {"stackB", "stackC"}, "stackB": {"stackC"}, "stackC": nil, "stackD": nil} {
		if deps := g.dependencies(id); !slices.Equal(deps, want) {
			t.Errorf("%s depends on %v, want %v", id, deps, want)
		}
	}
	wantTraversal(t, traverse(t, g, false), []string{"stackC", "stackD", "stackB", "stackA"})
}

func TestBuildDestroyDuplicate(t *testing.T) {
	a := newAsm(t)
	a.stack("stackA", "")
	s := a.load().Stacks()
	if _, err := BuildDestroy([]*cloudassembly.Stack{s[0], s[0]}); err == nil || !strings.Contains(err.Error(), "Duplicate use of node id: stackA") {
		t.Errorf("BuildDestroy of a stack given twice = %v, want a duplicate node error", err)
	}
}
