// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package workgraph

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"slices"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
)

// Priorities are the builder's node priorities, as upstream's: markers first, so that their messages time the work; then asset builds, so that prebuilt assets are built before stacks where they can be; then stacks, before publishes.
const (
	PriorityMarker       = 100
	PriorityAssetBuild   = 10
	PriorityStack        = 5
	PriorityAssetPublish = 0
)

// BuildOptions are the options for [Build].
type BuildOptions struct {
	// JustInTime builds an asset only once the stacks its stack depends on are done, upstream's AssetBuildTime.JUST_IN_TIME, rather than as early as it can, the default, upstream's prebuild.
	JustInTime bool
}

// Build returns the graph that deploys stacks and publishes their assets: upstream's WorkGraphBuilder, given the stacks and their asset manifests as both its callers give them (I.1-D1).
//
// Each stack is a [*StackNode] keyed by its hierarchical ID, depending on the stacks it depends on (I.1-D2).
// Each asset of the stacks' asset manifests has a start and an end [*MarkerNode], "start-<asset ID>" and "end-<asset ID>"; an [*AssetBuildNode], "build-<asset ID>-<hash of its source>", once for all its destinations, after the start marker and the stacks its manifest depends on, and, with opts.JustInTime, those its stack depends on; and an [*AssetPublishNode] for each destination, whose ID adds a hash of the destination, after the build, with the end marker after every publish and the stack after its publishes.
// A publish also waits for the stacks its stack depends on, so that its progress doesn't interleave with theirs, as upstream's does.
// Dependencies on stacks that weren't given drop out.
//
// The waits added only for display, the publishes' on their stack's dependencies and, with opts.JustInTime, the builds', are removed where they close a cycle; a publish's wait for its build never is, where upstream can remove it, so that a container image is pushed before it is built (I.1-D7).
func Build(stacks []*cloudassembly.Stack, opts BuildOptions) (*Graph, error) {
	b := &builder{g: New(), justInTime: opts.JustInTime, cosmetic: map[[2]string]bool{}}
	// A manifest's stack is the last given stack that depends on it, as upstream's stacksFromAssets has it.
	parents := map[*cloudassembly.AssetManifestArtifact]*cloudassembly.Stack{}
	for _, s := range stacks {
		for _, d := range s.Dependencies {
			if m, ok := d.(*cloudassembly.AssetManifestArtifact); ok {
				parents[m] = s
			}
		}
	}
	for _, s := range stacks {
		if err := b.g.Add(&StackNode{NodeInfo: NodeInfo{ID: s.HierarchicalID(), Priority: PriorityStack}, Stack: s}); err != nil {
			return nil, err
		}
		for _, id := range stackIDs(s.Dependencies) {
			b.g.AddDependency(s.HierarchicalID(), id)
		}
		for _, d := range s.Dependencies {
			m, ok := d.(*cloudassembly.AssetManifestArtifact)
			if !ok {
				continue
			}
			manifest, err := m.ReadManifest()
			if err != nil {
				return nil, err
			}
			for _, e := range manifest.Entries() {
				if err := b.addAsset(parents[m], m, e); err != nil {
					return nil, err
				}
			}
		}
	}
	b.removeCosmeticCycles()
	return b.g, nil
}

type builder struct {
	g          *Graph
	justInTime bool
	cosmetic   map[[2]string]bool // the dependencies added only for display, from and to
}

func (b *builder) addAsset(parent *cloudassembly.Stack, m *cloudassembly.AssetManifestArtifact, e cloudassembly.AssetEntry) error {
	assetID := e.Identifier().AssetID
	source, destination := entryParts(e)
	sourceHash := hash(assetID, source)[:10]
	buildID := "build-" + assetID + "-" + sourceHash
	publishID := "publish-" + assetID + "-" + sourceHash + hash(assetID, destination)[:10]
	startID, endID := "start-"+assetID, "end-"+assetID
	parentDeps := stackIDs(parent.Dependencies)

	if _, ok := b.g.Node(startID); !ok {
		if err := b.g.Add(&MarkerNode{NodeInfo: NodeInfo{ID: startID, Priority: PriorityMarker}, Marker: MarkerStartAsset, Entry: e}); err != nil {
			return err
		}
	}
	if _, ok := b.g.Node(endID); !ok {
		if err := b.g.Add(&MarkerNode{NodeInfo: NodeInfo{ID: endID, Priority: PriorityMarker}, Marker: MarkerEndAsset, Entry: e}); err != nil {
			return err
		}
	}
	if _, ok := b.g.Node(buildID); !ok {
		if err := b.g.Add(&AssetBuildNode{NodeInfo: NodeInfo{ID: buildID, Note: e.Label(false), Priority: PriorityAssetBuild}, Manifest: m, Entry: e, ParentStack: parent}); err != nil {
			return err
		}
		b.g.AddDependency(buildID, startID)
		for _, id := range stackIDs(m.Dependencies) {
			b.g.AddDependency(buildID, id)
		}
		if b.justInTime {
			for _, id := range parentDeps {
				b.g.AddDependency(buildID, id)
				b.cosmetic[[2]string{buildID, id}] = true
			}
		}
	}
	if _, ok := b.g.Node(publishID); !ok {
		if err := b.g.Add(&AssetPublishNode{NodeInfo: NodeInfo{ID: publishID, Note: e.Label(true), Priority: PriorityAssetPublish}, Manifest: m, Entry: e, ParentStack: parent}); err != nil {
			return err
		}
		b.g.AddDependency(publishID, buildID)
		b.g.AddDependency(endID, publishID)
	}
	for _, id := range parentDeps {
		b.g.AddDependency(publishID, id)
		b.cosmetic[[2]string{publishID, id}] = true
	}
	b.g.AddDependency(parent.HierarchicalID(), publishID)
	return nil
}

// removeCosmeticCycles removes the display-only dependencies that close a cycle: the publishes' first, as upstream's removeStackPublishCycles does, then the just-in-time builds'.
func (b *builder) removeCosmeticCycles() {
	for _, first := range []bool{true, false} {
		for n := range b.g.Nodes() {
			_, publish := n.(*AssetPublishNode)
			if publish != first {
				continue
			}
			from := n.Info().ID
			for _, to := range slices.Clone(b.g.deps[from]) {
				if b.cosmetic[[2]string{from, to}] && b.g.reachable(to, from) {
					b.g.deps[from] = slices.DeleteFunc(b.g.deps[from], func(x string) bool { return x == to })
				}
			}
		}
	}
}

// stackIDs returns the hierarchical IDs of the stacks among artifacts.
func stackIDs(artifacts []cloudassembly.Artifact) []string {
	var out []string
	for _, a := range artifacts {
		if s, ok := a.(*cloudassembly.Stack); ok {
			out = append(out, s.HierarchicalID())
		}
	}
	return out
}

// entryParts returns an entry's source and destination.
func entryParts(e cloudassembly.AssetEntry) (source, destination any) {
	switch e := e.(type) {
	case *cloudassembly.FileAssetEntry:
		return e.Source, e.Destination
	case *cloudassembly.DockerImageAssetEntry:
		return e.Source, e.Destination
	}
	return nil, nil
}

// hash returns the SHA-256 of the asset ID and part, written as JSON with sorted keys, in hexadecimal: the port's own hash, where upstream uses contentHashAny, since the IDs appear only in traces and cycle messages (I.1-D2).
func hash(assetID string, part any) string {
	// Sources and destinations are plain data decoded from JSON, so they always encode.
	b, _ := json.Marshal([]any{assetID, part}, json.Deterministic(true))
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// BuildDestroy returns the graph that destroys stacks: upstream's buildDestroyWorkGraph.
// Each stack is a [*StackNode] keyed by its hierarchical ID, with priority 0, and the dependencies are reversed, so that a stack is destroyed before the stacks it depends on (EI-3, G.8-D1).
// Only direct dependencies between the given stacks count, as upstream's; one through a stack that wasn't given doesn't order the two.
func BuildDestroy(stacks []*cloudassembly.Stack) (*Graph, error) {
	g := New()
	for _, s := range stacks {
		if err := g.Add(&StackNode{NodeInfo: NodeInfo{ID: s.HierarchicalID()}, Stack: s}); err != nil {
			return nil, err
		}
	}
	for _, s := range stacks {
		for _, id := range stackIDs(s.Dependencies) {
			// A dependency on a stack that wasn't given is left out with the absent node.
			g.AddDependency(id, s.HierarchicalID())
		}
	}
	return g, nil
}
