// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package workgraph

import (
	"fmt"
	"iter"
	"regexp"
	"slices"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
)

// Node is a unit of work: a [*StackNode], [*AssetBuildNode], [*AssetPublishNode] or [*MarkerNode].
// Use a type switch to tell them apart.
type Node interface {
	// Info returns what every node has.
	Info() *NodeInfo

	node()
}

// NodeInfo is what every node has: upstream's WorkNodeCommon, without the state, which [Run] keeps.
type NodeInfo struct {
	// ID identifies the node in its graph.
	ID string

	// Note is a readable name for the node, shown in the graph's DOT text when its ID isn't readable.
	Note string

	// Priority orders the nodes ready to start: higher starts first.
	Priority int
}

// Info returns n.
func (n *NodeInfo) Info() *NodeInfo { return n }

func (*NodeInfo) node() {}

// StackNode deploys or destroys a stack.
type StackNode struct {
	NodeInfo
	Stack *cloudassembly.Stack
}

// AssetBuildNode builds an asset, once for all its destinations.
type AssetBuildNode struct {
	NodeInfo

	// Manifest is the asset manifest artifact the asset is in.
	Manifest *cloudassembly.AssetManifestArtifact

	// Entry is the asset, with the destination of the first entry that asked for the build.
	Entry cloudassembly.AssetEntry

	// ParentStack is the stack whose asset manifest it is, whose environment the asset is built for.
	ParentStack *cloudassembly.Stack
}

// AssetPublishNode publishes an asset to one destination.
type AssetPublishNode struct {
	NodeInfo

	// Manifest is the asset manifest artifact the asset is in.
	Manifest *cloudassembly.AssetManifestArtifact

	// Entry is the asset and the destination to publish it to.
	Entry cloudassembly.AssetEntry

	// ParentStack is the stack whose asset manifest it is, whose environment the asset is published for.
	ParentStack *cloudassembly.Stack
}

// Marker is the point in a run a [MarkerNode] marks.
type Marker int

const (
	// MarkerStartAsset is reached before an asset's build.
	MarkerStartAsset Marker = iota + 1

	// MarkerEndAsset is reached once every destination of an asset has been published.
	MarkerEndAsset
)

// MarkerNode marks a point in a run, such as the start of an asset's work, for an action to report.
type MarkerNode struct {
	NodeInfo
	Marker Marker

	// Entry is the asset the marker is for.
	Entry cloudassembly.AssetEntry
}

// Graph is a set of nodes and the dependencies between them: upstream's WorkGraph, without the run's state, so that a graph can be run more than once.
// A dependency on a node the graph doesn't have is ignored, so that a dependency can be added before its nodes, and one on a stack that wasn't selected drops out, as upstream's removeUnavailableDependencies drops it.
//
// A Graph isn't safe for concurrent use; [Run] only reads it.
type Graph struct {
	order []string
	nodes map[string]Node
	deps  map[string][]string // by node ID, in the order added, each once; a node's may be added before it is
}

// New returns an empty graph.
func New() *Graph {
	return &Graph{nodes: map[string]Node{}, deps: map[string][]string{}}
}

// Add adds nodes to the graph.
// It fails with a [cdkerr.KindToolkit] error with Code "DuplicateNodeId" for a node whose ID the graph already has, as upstream's addNodes does, having added the nodes before it.
func (g *Graph) Add(nodes ...Node) error {
	for _, n := range nodes {
		id := n.Info().ID
		if _, ok := g.nodes[id]; ok {
			return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "DuplicateNodeId", Msg: "Duplicate use of node id: " + id}
		}
		g.order = append(g.order, id)
		g.nodes[id] = n
	}
	return nil
}

// AddDependency makes the node from depend on the node to; either may be added to the graph later.
func (g *Graph) AddDependency(from, to string) {
	if !slices.Contains(g.deps[from], to) {
		g.deps[from] = append(g.deps[from], to)
	}
}

// Remove removes the node, and every dependency on it.
func (g *Graph) Remove(id string) {
	if _, ok := g.nodes[id]; !ok {
		delete(g.deps, id)
		return
	}
	delete(g.nodes, id)
	delete(g.deps, id)
	g.order = slices.DeleteFunc(g.order, func(x string) bool { return x == id })
	for from, deps := range g.deps {
		g.deps[from] = slices.DeleteFunc(deps, func(x string) bool { return x == id })
	}
}

// Node returns the node with the ID, and whether the graph has it.
func (g *Graph) Node(id string) (Node, bool) {
	n, ok := g.nodes[id]
	return n, ok
}

// Nodes returns the graph's nodes, in the order they were added.
func (g *Graph) Nodes() iter.Seq[Node] {
	return func(yield func(Node) bool) {
		for _, id := range g.order {
			if !yield(g.nodes[id]) {
				return
			}
		}
	}
}

// Dependents returns the nodes that depend on the node with the ID, in the order they were added: upstream's dependees.
func (g *Graph) Dependents(id string) iter.Seq[Node] {
	return func(yield func(Node) bool) {
		for _, from := range g.order {
			if slices.Contains(g.deps[from], id) && !yield(g.nodes[from]) {
				return
			}
		}
	}
}

// dependencies returns the IDs of the nodes the node depends on that the graph has, in the order the dependencies were added.
func (g *Graph) dependencies(id string) []string {
	var out []string
	for _, d := range g.deps[id] {
		if _, ok := g.nodes[d]; ok {
			out = append(out, d)
		}
	}
	return out
}

// FindCycle returns a cycle among the graph's dependencies, as the path from a node back to itself, or nil when there is none: upstream's findCycle.
// It walks the nodes in the order they were added and their dependencies in the order those were added, as upstream's does, so it finds the cycle upstream finds.
func (g *Graph) FindCycle() []string {
	seen := map[string]bool{}
	var recurse func(id string, path []string) []string
	recurse = func(id string, path []string) []string {
		if seen[id] {
			return nil
		}
		defer func() { seen[id] = true }()
		for _, dep := range g.dependencies(id) {
			if i := slices.Index(path, dep); i >= 0 {
				return append(slices.Clone(path[i:]), dep)
			}
			if cycle := recurse(dep, append(slices.Clone(path), dep)); cycle != nil {
				return cycle
			}
		}
		return nil
	}
	for _, id := range g.order {
		if cycle := recurse(id, []string{id}); cycle != nil {
			return cycle
		}
	}
	return nil
}

// reachable reports whether end is reachable from start by following dependencies: upstream's reachable.
func (g *Graph) reachable(start, end string) bool {
	seen := map[string]bool{}
	var recurse func(id string) bool
	recurse = func(id string) bool {
		if seen[id] {
			return false
		}
		seen[id] = true
		if id == end {
			return true
		}
		return slices.ContainsFunc(g.dependencies(id), recurse)
	}
	return recurse(start)
}

// String returns the graph in Graphviz's DOT language, as upstream's toString writes it, with long runs of hexadecimal digits in IDs shortened.
func (g *Graph) String() string {
	lines := []string{"digraph D {"}
	for _, id := range g.order {
		lines = append(lines, "  "+gv(id, g.nodes[id].Info().Note)+";")
		for _, dep := range g.dependencies(id) {
			lines = append(lines, fmt.Sprintf("  %s -> %s;", gv(id, ""), gv(dep, "")))
		}
	}
	return strings.Join(append(lines, "}"), "\n")
}

var longHex = regexp.MustCompile(`([0-9a-f]{6})[0-9a-f]{6,}`)

// gv writes a node's ID in DOT, with the note as its comment when there is one: upstream's gv.
func gv(id, note string) string {
	s := `"` + longHex.ReplaceAllString(id, "$1") + `"`
	if note != "" {
		s += ` [comment="` + note + `"]`
	}
	return s
}
