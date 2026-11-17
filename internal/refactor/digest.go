// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package refactor

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"slices"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// Digests returns the digest of each resource in stacks, keyed by "<stack name>.<logical ID>", as hex: upstream's computeResourceDigests.
// With opposite set, a resource's digest covers the resources that depend on it, rather than those it depends on.
//
// A resource of type AWS::CDK::Metadata has no digest, nor has a resource in a dependency cycle, or depending on one.
func Digests(stacks []*Stack, opposite bool) map[string]string {
	ds := digests(stacks, opposite, propertyHashes{})
	m := make(map[string]string, len(ds))
	for _, d := range ds {
		m[d.id] = d.digest
	}
	return m
}

// digest is a resource's digest, by its node.
type digest struct {
	id     string
	digest string
}

// propertyHashes holds each resource's property hash, by the resource object, which is the same whichever way the graph runs, so that the passes of a [Context] compute it once: upstream's PropertyHashCache.
// A resource that isn't an object isn't cached.
type propertyHashes map[*cfntemplate.Object]string

// digests returns the digests of stacks' resources in upstream's order, the graph's topological order, reusing and filling hashes.
func digests(stacks []*Stack, opposite bool, hashes propertyHashes) []digest {
	exports := exportsOf(stacks)
	resources := resourcesOf(stacks, true)
	g := newGraph(stacks)
	if opposite {
		g = g.opposite()
	}
	result := map[string]string{}
	var out []digest
	for _, id := range g.sorted() {
		res, ok := resources.get(id)
		if !ok {
			continue
		}
		var deps strings.Builder
		for _, d := range g.outNeighbors(id) {
			// A dependency without a digest, of type AWS::CDK::Metadata, adds nothing, as upstream joins undefined as "".
			deps.WriteString(result[d])
		}
		obj, cacheable := res.(*cfntemplate.Object)
		propertiesHash, cached := hashes[obj]
		if !cacheable || !cached {
			propertiesHash = hashObject(stripReferences(stripConstructPath(res), exports))
			if cacheable {
				hashes[obj] = propertiesHash
			}
		}
		t, hasType := member(res, "Type")
		sum := sha256.Sum256([]byte(jsString(t, hasType) + propertiesHash + deps.String()))
		result[id] = hex.EncodeToString(sum[:])
		out = append(out, digest{id: id, digest: result[id]})
	}
	return out
}

// hashObject returns the SHA-256 hex of a template value, as upstream's hashObject feeds its hasher: an object's keys in the default sort's order, each followed by its value; an array's elements, and nothing else, so that [] and {} hash alike; null as the string "null"; and any other value as its JavaScript type name followed by String(value).
func hashObject(v any) string {
	h := sha256.New()
	addToHash(h, v)
	return hex.EncodeToString(h.Sum(nil))
}

func addToHash(h hash.Hash, v any) {
	switch v := v.(type) {
	case nil:
		addToHash(h, "null")
	case []any:
		for _, e := range v {
			addToHash(h, e)
		}
	case *cfntemplate.Object:
		keys := v.Keys()
		slices.SortFunc(keys, cfntemplate.CompareStrings)
		for _, k := range keys {
			h.Write([]byte(k))
			m, _ := v.Get(k)
			addToHash(h, m)
		}
	case string:
		h.Write([]byte("string" + v))
	case float64:
		h.Write([]byte("number" + cfntemplate.ToString(v)))
	case bool:
		h.Write([]byte("boolean" + cfntemplate.ToString(v)))
	}
}

// stripReferences returns a copy of v in which every object holding a Ref or Fn::GetAtt is replaced by a marker of its kind, and so is every Fn::ImportValue of an export whose value is one, while one of an export whose value isn't an object is replaced by that value; DependsOn members are dropped, since the dependencies' own digests account for them, and so are __proto__ members, as upstream's rebuild loses them.
// An export's missing value becomes nil, which hashes as upstream's undefined does, as "null".
func stripReferences(v any, exports map[string]export) any {
	switch v := v.(type) {
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = stripReferences(e, exports)
		}
		return out
	case *cfntemplate.Object:
		if _, ok := v.Get("Ref"); ok {
			return referenceMarker("Ref")
		}
		if _, ok := v.Get("Fn::GetAtt"); ok {
			return referenceMarker("Fn::GetAtt")
		}
		if name, ok := v.Get("Fn::ImportValue"); ok {
			if exp, ok := exports[cfntemplate.ToString(name)]; ok {
				switch ev := exp.value.(type) {
				case *cfntemplate.Object:
					if _, ok := ev.Get("Ref"); ok {
						return referenceMarker("Ref")
					}
					if _, ok := ev.Get("Fn::GetAtt"); ok {
						return referenceMarker("Fn::GetAtt")
					}
				case []any:
				default:
					return ev
				}
			}
		}
		out := &cfntemplate.Object{}
		for _, k := range v.Keys() {
			// Upstream rebuilds the object by assigning to a new {}, where assigning __proto__ sets the prototype, or does nothing, rather than adding a member, so the key is never hashed.
			if k == "DependsOn" || k == "__proto__" {
				continue
			}
			m, _ := v.Get(k)
			out.Set(k, stripReferences(m, exports))
		}
		return out
	}
	return v
}

func referenceMarker(kind string) *cfntemplate.Object {
	o := &cfntemplate.Object{}
	o.Set("__cloud_ref__", kind)
	return o
}

// stripConstructPath returns res without its Metadata's aws:cdk:path, which differs wherever the resource is moved or renamed, as a shallow copy, leaving res as it was.
// A path that is null is kept, as upstream keeps it.
func stripConstructPath(res any) any {
	o, _ := res.(*cfntemplate.Object)
	md, _ := member(o, "Metadata")
	metadata, _ := md.(*cfntemplate.Object)
	if p, ok := member(metadata, "aws:cdk:path"); !ok || p == nil {
		return res
	}
	stripped := &cfntemplate.Object{}
	for _, k := range metadata.Keys() {
		if k != "aws:cdk:path" {
			m, _ := metadata.Get(k)
			stripped.Set(k, m)
		}
	}
	out := &cfntemplate.Object{}
	for _, k := range o.Keys() {
		m, _ := o.Get(k)
		if k == "Metadata" {
			m = stripped
		}
		out.Set(k, m)
	}
	return out
}
