// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cloudassembly

import (
	"encoding/json/v2"
	"iter"
	"os"
	"path/filepath"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// ConstructNode is a node of the construct tree, the tree.json an app writes when it synthesizes: upstream's ConstructTreeNode.
type ConstructNode struct {
	// ID is the construct's ID, unique among its siblings.
	ID string `json:"id"`

	// Path is the construct's path from the root, such as "MyStack/MyBucket/Resource"; the root's is empty.
	Path string `json:"path"`

	// Children are the construct's children, keyed by ID.
	Children OrderedMap[*ConstructNode] `json:"children,omitzero"`

	// Attributes are the construct's attributes, such as the CloudFormation type and properties of a resource.
	Attributes map[string]any `json:"attributes,omitzero"`

	// ConstructInfo names the construct's class, when the tree records it.
	ConstructInfo *ConstructInfo `json:"constructInfo,omitzero"`
}

// ConstructInfo names the class of a construct: upstream's ConstructInfo.
type ConstructInfo struct {
	// FQN is the class's fully qualified name, such as "aws-cdk-lib.aws_s3.Bucket".
	FQN string `json:"fqn"`

	// Version is the version of the library the class is in.
	Version string `json:"version"`
}

// ReadTree reads the construct tree of the assembly, or returns nil if the assembly has no tree artifact.
// It returns a [cdkerr.Error] of Kind [cdkerr.KindAssembly] if the tree cannot be read.
//
// Upstream carries on without a tree when it cannot read one, and so should a caller that only uses the tree to improve its messages.
func (a *Assembly) ReadTree() (*ConstructNode, error) {
	if a.tree == nil {
		return nil, nil
	}
	return ReadTreeFile(filepath.Join(a.Dir, a.tree.File))
}

// ReadTreeFile reads a construct tree from a tree.json file.
// It returns a [cdkerr.Error] of Kind [cdkerr.KindAssembly] if the file cannot be read.
func ReadTreeFile(file string) (*ConstructNode, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: "reading the construct tree", Err: err}
	}
	var doc struct {
		Tree *ConstructNode `json:"tree"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: "decoding " + file, Err: err}
	}
	return doc.Tree, nil
}

// Walk returns the nodes of the tree rooted at n, depth first, each node before its children.
// Children come in the order JavaScript gives an object's keys, the order upstream walks them in.
// A nil n has no nodes.
func (n *ConstructNode) Walk() iter.Seq[*ConstructNode] {
	return func(yield func(*ConstructNode) bool) {
		n.walk(yield)
	}
}

func (n *ConstructNode) walk(yield func(*ConstructNode) bool) bool {
	if n == nil {
		return true
	}
	if !yield(n) {
		return false
	}
	for _, id := range objectKeyOrder(n.Children) {
		c, _ := n.Children.Get(id)
		if !c.walk(yield) {
			return false
		}
	}
	return true
}

// ConstructLibraryVersion returns the version of the CDK library an app was built with, found in its construct tree: the version of the first construct from aws-cdk-lib, or from @aws-cdk/core for CDK v1.
// It returns the empty string if the tree records none, or records the development version 0.0.0.
func ConstructLibraryVersion(tree *ConstructNode) string {
	for n := range tree.Walk() {
		if i := n.ConstructInfo; i != nil && (strings.HasPrefix(i.FQN, "aws-cdk-lib.") || strings.HasPrefix(i.FQN, "@aws-cdk/core.")) {
			if i.Version == "0.0.0" {
				return ""
			}
			return i.Version
		}
	}
	return ""
}

// ResourceMetadata is the metadata entry that maps a resource's logical ID to the construct that defines it: upstream's ResourceMetadata.
type ResourceMetadata struct {
	// Entry is the [MetadataTypeLogicalID] entry; its Trace is the stack trace of the code that created the construct, when synthesis recorded one.
	Entry MetadataEntry

	// ConstructPath is the path of the construct, simplified for display: without the leading "/", the stack's name, or a final "/Resource", as in "MyBucket".
	ConstructPath string
}

// ResourceMetadata returns the metadata of the stack's resource with the given logical ID, if the stack's metadata has its [MetadataTypeLogicalID] entry.
// Synthesis writes those entries unless path metadata is turned off.
func (s *Stack) ResourceMetadata(logicalID string) (ResourceMetadata, bool) {
	for path, entries := range s.Metadata.All() {
		for _, e := range entries {
			if e.Type != MetadataTypeLogicalID {
				continue
			}
			if id, err := e.LogicalID(); err == nil && id == logicalID {
				return ResourceMetadata{Entry: e, ConstructPath: simplifyConstructPath(path, s.StackName)}, true
			}
		}
	}
	return ResourceMetadata{}, false
}

// simplifyConstructPath drops the leading "/", the "<stackName>/" prefix, and a final "/Resource" from a construct path, as upstream does.
func simplifyConstructPath(path, stackName string) string {
	path = strings.TrimSuffix(path, "/Resource")
	path = strings.TrimPrefix(path, "/")
	if stackName != "" {
		path = strings.TrimPrefix(path, stackName+"/")
	}
	return path
}
