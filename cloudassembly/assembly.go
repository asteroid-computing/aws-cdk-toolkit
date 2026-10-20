// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cloudassembly

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// ManifestFile is the name of a cloud assembly's manifest, in the assembly directory.
const ManifestFile = "manifest.json"

// LoadOptions are the options for [Load].
// The zero value is upstream's default.
type LoadOptions struct {
	// SkipVersionCheck loads an assembly even if its schema version is newer than [SchemaVersion].
	// This package may then not understand everything in it.
	SkipVersionCheck bool
}

// Assembly is a loaded cloud assembly: upstream's CloudAssembly.
// It never changes after [Load] returns, so it is safe for concurrent use.
type Assembly struct {
	// Dir is the assembly's directory.
	Dir string

	// Manifest is the assembly's manifest, as it is on disk.
	Manifest Manifest

	// Runtime describes the libraries the app was synthesized with; its Libraries are empty when the manifest has none.
	Runtime RuntimeInfo

	// Artifacts are the artifacts of the four types this package models, in upstream's order: the manifest's order, except that IDs that are array indexes, such as "3", come first in ascending order, as JavaScript orders an object's keys.
	// Artifacts of other types, such as the feature flag report, are only in the Manifest, as upstream drops them too; [Assembly.FeatureFlagReports] reads the feature flag reports from there.
	Artifacts []Artifact

	tree *TreeArtifact
}

// Load reads the cloud assembly in dir, and every assembly nested in it.
//
// It returns a [cdkerr.Error] of Kind [cdkerr.KindToolkit] and Code [cdkerr.CodeAssemblyVersionMismatch] when the assembly's schema version is newer than [SchemaVersion], unless opts.SkipVersionCheck is set, and one of Kind [cdkerr.KindAssembly] when the assembly cannot be read or is malformed.
// An older schema version is always accepted.
//
// Load only reads the directory: taking the lock that stops another process writing the assembly is the caller's job.
func Load(dir string, opts LoadOptions) (*Assembly, error) {
	path := filepath.Join(dir, ManifestFile)
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: "reading cloud assembly manifest", Err: err}
	}
	a := &Assembly{Dir: dir}
	if err := json.Unmarshal(b, &a.Manifest); err != nil {
		return nil, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: "decoding " + path, Err: err}
	}
	if err := checkVersion(a.Manifest, opts); err != nil {
		return nil, err
	}
	if a.Manifest.Runtime != nil {
		a.Runtime = *a.Manifest.Runtime
	}
	if a.Runtime.Libraries == nil {
		a.Runtime.Libraries = map[string]string{}
	}

	for _, id := range objectKeyOrder(a.Manifest.Artifacts) {
		m, _ := a.Manifest.Artifacts.Get(id)
		art, err := newArtifact(a, id, m, opts)
		if err != nil {
			return nil, err
		}
		if art != nil {
			a.Artifacts = append(a.Artifacts, art)
		}
	}
	for _, art := range a.Artifacts {
		info := art.Info()
		for _, dep := range info.Manifest.Dependencies {
			d, ok := a.Artifact(dep)
			if !ok {
				return nil, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: fmt.Sprintf("artifact %s depends on non-existing artifact %s", info.ID, dep)}
			}
			info.Dependencies = append(info.Dependencies, d)
		}
		if t, ok := art.(*TreeArtifact); ok {
			if a.tree != nil {
				return nil, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: fmt.Sprintf("multiple artifacts of type %s found in manifest", ArtifactTypeTree)}
			}
			a.tree = t
		}
	}
	return a, nil
}

// checkVersion is upstream's version gate: it rejects an assembly whose major schema version is newer than the one this package reads.
func checkVersion(m Manifest, opts LoadOptions) error {
	supported, err := majorVersion(SchemaVersion)
	if err != nil {
		panic(err) // a constant
	}
	actual, err := majorVersion(m.Version)
	if err != nil {
		return &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: "reading the cloud assembly's schema version", Err: err}
	}
	if actual > supported && !opts.SkipVersionCheck {
		// Upstream adds "You need at least CLI version X" from the manifest's minimumCliVersion; that names a version of the TypeScript CLI, which would mislead here.
		return &cdkerr.Error{
			Kind: cdkerr.KindToolkit,
			Code: cdkerr.CodeAssemblyVersionMismatch,
			Msg:  fmt.Sprintf("cloud assembly schema version mismatch: maximum schema version supported is %d.x.x, but found %s", supported, m.Version),
		}
	}
	return nil
}

// semverPattern is a semantic version, with the optional leading "v" upstream's semver library accepts.
var semverPattern = regexp.MustCompile(`^v?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

// majorVersion returns the major version of a semantic version.
func majorVersion(v string) (int, error) {
	m := semverPattern.FindStringSubmatch(v)
	if m == nil {
		return 0, fmt.Errorf("invalid semver string %q", v)
	}
	return strconv.Atoi(m[1])
}

// objectKeyOrder returns the keys of m in the order JavaScript gives an object's own keys: array indexes first, in ascending numeric order, then every other key in insertion order.
// Upstream iterates the artifacts with Object.entries, so this is the order it sees them in.
func objectKeyOrder[V any](m OrderedMap[V]) []string {
	keys := slices.Collect(m.Keys())
	var indexes, others []string
	for _, k := range keys {
		if isArrayIndex(k) {
			indexes = append(indexes, k)
		} else {
			others = append(others, k)
		}
	}
	slices.SortFunc(indexes, func(a, b string) int {
		// Array indexes have no leading zeros, so the shorter one is the smaller.
		if len(a) != len(b) {
			return len(a) - len(b)
		}
		return strings.Compare(a, b)
	})
	return append(indexes, others...)
}

// isArrayIndex reports whether s is a JavaScript array index: the canonical decimal form of an integer from 0 to 2^32-2.
func isArrayIndex(s string) bool {
	if s == "" || (len(s) > 1 && s[0] == '0') {
		return false
	}
	n, err := strconv.ParseUint(s, 10, 64)
	return err == nil && n < 1<<32-1
}

// Artifact returns the artifact of this assembly with the given ID, not looking in nested assemblies.
func (a *Assembly) Artifact(id string) (Artifact, bool) {
	i := slices.IndexFunc(a.Artifacts, func(art Artifact) bool { return art.Info().ID == id })
	if i < 0 {
		return nil, false
	}
	return a.Artifacts[i], true
}

// Stacks returns the stacks of this assembly, not those of nested assemblies, in artifact order.
func (a *Assembly) Stacks() []*Stack {
	return artifactsOf[*Stack](a)
}

// NestedAssemblies returns the assemblies nested in this one, in artifact order.
func (a *Assembly) NestedAssemblies() []*NestedAssemblyArtifact {
	return artifactsOf[*NestedAssemblyArtifact](a)
}

// AssetManifests returns this assembly's asset manifest artifacts, in artifact order.
func (a *Assembly) AssetManifests() []*AssetManifestArtifact {
	return artifactsOf[*AssetManifestArtifact](a)
}

// Tree returns the construct tree artifact, or nil if the assembly has none.
func (a *Assembly) Tree() *TreeArtifact {
	return a.tree
}

func artifactsOf[T Artifact](a *Assembly) []T {
	var out []T
	for _, art := range a.Artifacts {
		if t, ok := art.(T); ok {
			out = append(out, t)
		}
	}
	return out
}

// StacksRecursively returns the stacks of this assembly and of every assembly nested in it, breadth first: this assembly's stacks, then those of each nested assembly in turn, then theirs.
func (a *Assembly) StacksRecursively() []*Stack {
	var stacks []*Stack
	for queue := []*Assembly{a}; len(queue) > 0; queue = queue[1:] {
		stacks = append(stacks, queue[0].Stacks()...)
		for _, n := range queue[0].NestedAssemblies() {
			queue = append(queue, n.Nested)
		}
	}
	return stacks
}

// StackByID returns the stack with the given artifact ID, from this assembly or any nested in it.
// It returns a [cdkerr.Error] of Kind [cdkerr.KindAssembly] if there is none.
func (a *Assembly) StackByID(id string) (*Stack, error) {
	for _, s := range a.StacksRecursively() {
		if s.ID == id {
			return s, nil
		}
	}
	return nil, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: fmt.Sprintf("unable to find artifact with id %q", id)}
}

// StackByName returns the stack of this assembly, not of those nested in it, with the given stack name.
// It returns a [cdkerr.Error] of Kind [cdkerr.KindAssembly] if there is not exactly one.
func (a *Assembly) StackByName(name string) (*Stack, error) {
	var found []*Stack
	for _, s := range a.Stacks() {
		if s.StackName == name {
			found = append(found, s)
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return nil, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: fmt.Sprintf("unable to find stack with stack name %q", name)}
	}
	var ids []string
	for _, s := range found {
		ids = append(ids, s.ID)
	}
	return nil, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: fmt.Sprintf("there are multiple stacks with the stack name %q (%s); use StackByID instead", name, strings.Join(ids, ","))}
}
