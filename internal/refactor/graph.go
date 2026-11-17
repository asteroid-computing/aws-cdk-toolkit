// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package refactor

import (
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// ordered is a string-keyed map that keeps its keys in the order they were first set, as a plain JavaScript object does for keys that aren't integer-like.
// A key set again keeps its first position and takes its last value, as Object.fromEntries does.
type ordered[V any] struct {
	keys   []string
	values map[string]V
}

func (o *ordered[V]) set(k string, v V) {
	if o.values == nil {
		o.values = map[string]V{}
	}
	if _, ok := o.values[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.values[k] = v
}

func (o *ordered[V]) get(k string) (V, bool) {
	v, ok := o.values[k]
	return v, ok
}

// set is a set of strings in insertion order, as a JavaScript Set iterates.
type set = ordered[struct{}]

func (o *ordered[V]) add(k string) {
	var zero V
	if _, ok := o.values[k]; !ok {
		o.set(k, zero)
	}
}

// export is an output's export, by its name: the stack that exports it and the output's value, missing when the output has none.
type export struct {
	stackName string
	value     any
	hasValue  bool
}

// exportsOf returns the exports of stacks' outputs by name, the last stack's winning, as upstream's Object.fromEntries does.
// Only an output whose Export has a string Name exports.
func exportsOf(stacks []*Stack) map[string]export {
	exports := map[string]export{}
	for _, s := range stacks {
		outputs := section(s.Template, "Outputs")
		for _, k := range outputs.Keys() {
			o, _ := outputs.Get(k)
			e, _ := member(o, "Export")
			name, ok := member(e, "Name")
			if n, isString := name.(string); ok && isString {
				v, hasValue := member(o, "Value")
				exports[n] = export{stackName: s.Name, value: v, hasValue: hasValue}
			}
		}
	}
	return exports
}

// resourcesOf returns stacks' resources keyed by "<stack name>.<logical ID>", in order, those of AWS::CDK::Metadata type left out when withoutMetadata is set.
func resourcesOf(stacks []*Stack, withoutMetadata bool) *ordered[any] {
	resources := &ordered[any]{}
	for _, s := range stacks {
		rs := section(s.Template, "Resources")
		for _, id := range rs.Keys() {
			res, _ := rs.Get(id)
			if t, _ := member(res, "Type"); withoutMetadata && t == "AWS::CDK::Metadata" {
				continue
			}
			resources.set(s.Name+"."+id, res)
		}
	}
	return resources
}

// graph is a directed graph of the resources of several stacks, an edge from each resource to each resource it depends on: upstream's ResourceGraph.
// Nodes are "<stack name>.<logical ID>".
type graph struct {
	nodes   []string
	edges   map[string]*set
	reverse map[string]*set
}

// newGraph builds the graph of stacks' resources: upstream's ResourceGraph.fromStacks.
// A resource depends on the resources its Ref, Fn::GetAtt and DependsOn name in its own stack, and those whose exports its Fn::ImportValue names, other than itself.
func newGraph(stacks []*Stack) *graph {
	exports := exportsOf(stacks)
	resources := resourcesOf(stacks, false)
	g := &graph{nodes: resources.keys, edges: map[string]*set{}, reverse: map[string]*set{}}
	for _, id := range resources.keys {
		g.edges[id] = &set{}
		g.reverse[id] = &set{}
	}
	for _, id := range resources.keys {
		stackName, _, _ := strings.Cut(id, ".")
		res, _ := resources.get(id)
		for _, dep := range findDependencies(stackName, res, exports) {
			if _, ok := resources.get(dep); ok && dep != id {
				g.edges[id].add(dep)
				g.reverse[dep].add(id)
			}
		}
	}
	return g
}

// findDependencies returns the nodes value names, in upstream's order: a Ref, Fn::GetAtt or Fn::ImportValue names one and stops the search, and an object's DependsOn comes before its members'.
func findDependencies(stackName string, value any, exports map[string]export) []string {
	switch v := value.(type) {
	case []any:
		var deps []string
		for _, e := range v {
			deps = append(deps, findDependencies(stackName, e, exports)...)
		}
		return deps
	case *cfntemplate.Object:
		if ref, ok := v.Get("Ref"); ok {
			return []string{stackName + "." + cfntemplate.ToString(ref)}
		}
		if att, ok := v.Get("Fn::GetAtt"); ok {
			if target, ok := getAttTarget(att); ok {
				return []string{stackName + "." + target}
			}
			return nil
		}
		if name, ok := v.Get("Fn::ImportValue"); ok {
			if exp, ok := exports[cfntemplate.ToString(name)]; ok {
				if ev, ok := exp.value.(*cfntemplate.Object); ok {
					if att, ok := ev.Get("Fn::GetAtt"); ok {
						if target, ok := getAttTarget(att); ok {
							return []string{exp.stackName + "." + target}
						}
						return nil
					}
					if ref, ok := ev.Get("Ref"); ok {
						return []string{exp.stackName + "." + cfntemplate.ToString(ref)}
					}
				}
				return []string{exp.stackName + "." + jsString(exp.value, exp.hasValue)}
			}
		}
		var deps []string
		if d, ok := v.Get("DependsOn"); ok {
			if list, ok := d.([]any); ok {
				for _, r := range list {
					deps = append(deps, stackName+"."+cfntemplate.ToString(r))
				}
			} else {
				deps = append(deps, stackName+"."+cfntemplate.ToString(d))
			}
		}
		for _, k := range v.Keys() {
			m, _ := v.Get(k)
			deps = append(deps, findDependencies(stackName, m, exports)...)
		}
		return deps
	}
	return nil
}

// getAttTarget returns the resource a Fn::GetAtt names: a list's first element, "undefined" for an empty list, or a string up to its first dot.
// Anything else names no resource, where upstream fails with a TypeError calling split on it.
func getAttTarget(att any) (string, bool) {
	switch a := att.(type) {
	case []any:
		if len(a) == 0 {
			return "undefined", true
		}
		return cfntemplate.ToString(a[0]), true
	case string:
		target, _, _ := strings.Cut(a, ".")
		return target, true
	}
	return "", false
}

// sorted returns the nodes in topological order, each after the nodes it has edges to, by Kahn's algorithm over the reverse edges: upstream's sortedNodes.
// A node in a cycle, or with an edge to one, is left out.
func (g *graph) sorted() []string {
	outDegree := make(map[string]int, len(g.nodes))
	var queue []string
	for _, n := range g.nodes {
		outDegree[n] = len(g.edges[n].keys)
		if outDegree[n] == 0 {
			queue = append(queue, n)
		}
	}
	var result []string
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		result = append(result, n)
		for _, next := range g.reverse[n].keys {
			outDegree[next]--
			if outDegree[next] == 0 {
				queue = append(queue, next)
			}
		}
	}
	return result
}

// outNeighbors returns the nodes n has edges to, in the order they were added.
func (g *graph) outNeighbors(n string) []string {
	return g.edges[n].keys
}

// opposite returns the graph with the same nodes and every edge reversed.
func (g *graph) opposite() *graph {
	return &graph{nodes: g.nodes, edges: g.reverse, reverse: g.edges}
}

// section returns a template's top-level section, such as Resources, or an empty object when the template has none, or it isn't an object.
func section(template *cfntemplate.Object, name string) *cfntemplate.Object {
	v, _ := member(template, name)
	if o, ok := v.(*cfntemplate.Object); ok && o != nil {
		return o
	}
	return &cfntemplate.Object{}
}

// member returns the named member of v and whether it has one; anything but an object has none, so that reading a member of null gives undefined, where upstream fails with a TypeError.
func member(v any, key string) (any, bool) {
	if o, ok := v.(*cfntemplate.Object); ok && o != nil {
		return o.Get(key)
	}
	return nil, false
}

// jsString returns v as JavaScript writes it into a string, "undefined" when it is missing.
func jsString(v any, ok bool) string {
	if !ok {
		return "undefined"
	}
	return cfntemplate.ToString(v)
}
