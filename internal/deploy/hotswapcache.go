// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package deploy

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/jsonjs"
)

// The CDK CLI's hotswap template cache, which this toolkit reads and writes exactly as the CLI does, so that the two can share an assembly directory (M.1-D8): upstream's hotswap-template-cache.ts.
// It lives here, beside [InvalidateHotswapCache] and [CanSkip], which delete and read it, and internal/hotswap writes it after a hotswap deployment.

// HotswapCache is what the hotswap template cache holds for a stack in an environment: the templates the last hotswap deployment left deployed, which the next one diffs against in place of the stack's templates in CloudFormation: upstream's RootTemplateWithNestedStacks, read from the cache.
type HotswapCache struct {
	// Root is the root stack's template, as the last hotswap deployment left it; nil when the cache holds none.
	Root *cfntemplate.Object

	// Nested are the CDK-managed nested stacks of the root stack's synthesized template that the cache holds, at every depth, by logical ID: each with its physical name and deployed template from the cache, and its synthesized template read from the assembly.
	Nested map[string]cfnstack.NestedStack
}

// cacheKeyUnsafe matches the characters upstream's hotswap cache replaces in an environment's name.
var cacheKeyUnsafe = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// hotswapCachePath returns the path of the hotswap template cache for the stack named stackName in an environment, in the cloud assembly directory assemblyDir: <assemblyDir>/.hotswap-cache/<stack name>.<account>_<region>.json, with every character of "<account>/<region>" outside [a-zA-Z0-9_-] replaced by "_", as upstream's cachePath has it.
func hotswapCachePath(assemblyDir, stackName, account, region string) string {
	key := cacheKeyUnsafe.ReplaceAllString(account+"/"+region, "_")
	return filepath.Join(assemblyDir, ".hotswap-cache", stackName+"."+key+".json")
}

// InvalidateHotswapCache deletes the hotswap template cache that the CDK CLI keeps for the stack named stackName in an environment, in the cloud assembly directory assemblyDir: upstream's invalidateHotswapTemplateCache.
// The deploy and orphan actions call it when a deployment through CloudFormation starts, once it isn't skipped, whatever comes of it, as upstream's performDeployment does, so that neither tool hotswaps against, or refuses to skip because of, a template the deployment may have replaced.
// A cache that doesn't exist is no error.
func InvalidateHotswapCache(assemblyDir, stackName, account, region string) error {
	err := os.Remove(hotswapCachePath(assemblyDir, stackName, account, region))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// ReadHotswapCache returns the hotswap template cache for the stack named stackName in an environment, in the cloud assembly directory assemblyDir, or nil when there is none: upstream's readHotswapTemplateCache.
// generated is the root stack's synthesized template.
//
// Only the nested stacks the cache holds are returned, each found as a CDK-managed nested stack of its parent's synthesized template, a resource of type AWS::CloudFormation::Stack whose metadata names its template in the assembly as "aws:asset:path", and its synthesized template read fresh from the assembly; a nested stack the cache doesn't hold is left out, so that the diff sees it as a resource added.
// A cache that can't be read, or whose nested stacks' templates can't be, is no cache, as upstream's catch makes it.
func ReadHotswapCache(assemblyDir, stackName, account, region string, generated *cfntemplate.Object) *HotswapCache {
	b, err := os.ReadFile(hotswapCachePath(assemblyDir, stackName, account, region))
	if err != nil {
		return nil
	}
	v, err := cfntemplate.ParseJSON(b)
	if err != nil {
		return nil
	}
	cached, ok := v.(*cfntemplate.Object)
	if !ok {
		return nil
	}
	root, _ := field(cached, "deployedRootTemplate").(*cfntemplate.Object)
	// Upstream reads the root's nested stacks without a default, so a cache without them fails, and is no cache, when the template has a nested stack.
	nested, ok := hydrateNestedStacks(assemblyDir, generated, field(cached, "nestedStacks"), false)
	if !ok {
		return nil
	}
	return &HotswapCache{Root: root, Nested: nested}
}

// hydrateNestedStacks returns the nested stacks of the synthesized template parent that cached, the cache's nestedStacks object for parent, holds, and false when they can't be read: upstream's hydrateNestedStacks.
// A cached value that isn't an object holds none when orEmpty is set, as upstream's "?? {}" makes it, and otherwise fails when parent has a nested stack.
func hydrateNestedStacks(assemblyDir string, parent *cfntemplate.Object, cached any, orEmpty bool) (map[string]cfnstack.NestedStack, bool) {
	out := map[string]cfnstack.NestedStack{}
	stacks, isObject := cached.(*cfntemplate.Object)
	if parent == nil {
		return out, true
	}
	resources, _ := field(parent, "Resources").(*cfntemplate.Object)
	if resources == nil {
		return out, true
	}
	for _, id := range resources.Keys() {
		res, _ := resources.Get(id)
		path, ok := nestedTemplatePath(res)
		if !ok {
			continue
		}
		if !isObject {
			if orEmpty {
				continue
			}
			return nil, false
		}
		c, ok := stacks.Get(id)
		entry, isEntry := c.(*cfntemplate.Object)
		if !ok || !isEntry {
			// A nested stack the cache doesn't hold is left out, so the diff sees it added.
			continue
		}
		generated, err := cfntemplate.ReadTemplateFile(filepath.Join(assemblyDir, path))
		if err != nil {
			return nil, false
		}
		n := cfnstack.NestedStack{Generated: generated}
		n.PhysicalName, _ = field(entry, "physicalName").(string)
		n.Deployed, _ = field(entry, "deployedTemplate").(*cfntemplate.Object)
		if n.Nested, ok = hydrateNestedStacks(assemblyDir, generated, field(entry, "nestedStacks"), true); !ok {
			return nil, false
		}
		out[id] = n
	}
	return out, true
}

// nestedTemplatePath returns the path of a CDK-managed nested stack's template, from the metadata of res, a resource of a synthesized template, and whether res is one.
func nestedTemplatePath(res any) (string, bool) {
	r, ok := res.(*cfntemplate.Object)
	if !ok || field(r, "Type") != "AWS::CloudFormation::Stack" {
		return "", false
	}
	metadata, ok := field(r, "Metadata").(*cfntemplate.Object)
	if !ok {
		return "", false
	}
	path, ok := field(metadata, "aws:asset:path").(string)
	return path, ok && path != ""
}

// WriteHotswapCache writes the hotswap template cache for the stack named stackName in an environment, in the cloud assembly directory assemblyDir, after a hotswap deployment: upstream's writeHotswapTemplateCache.
// root is the root stack's synthesized template, and nested its nested stacks, whose synthesized templates become the cached deployed ones, so that the next hotswap diffs against what this one deployed (M.1-D9).
//
// The file is JSON indented by two spaces with a final newline, as fs-extra's writeJson writes it: {"deployedRootTemplate": ..., "nestedStacks": {<logical ID>: {"physicalName": ..., "deployedTemplate": ..., "nestedStacks": {...}}}}, a nested stack that isn't deployed having no physicalName.
// Nested stacks are written in the order of their parent's resources, as upstream's object holds them.
func WriteHotswapCache(assemblyDir, stackName, account, region string, root *cfntemplate.Object, nested map[string]cfnstack.NestedStack) error {
	state := &cfntemplate.Object{}
	state.Set("deployedRootTemplate", templateValue(root))
	state.Set("nestedStacks", cachedNestedStacks(root, nested))
	b, err := cfntemplate.FormatJSON(state, "  ")
	if err != nil {
		return err
	}
	path := hotswapCachePath(assemblyDir, stackName, account, region)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// cachedNestedStacks returns nested in the cache's form, in the order of parent's resources, and any others after them, sorted: upstream's toCachedNestedStacks.
func cachedNestedStacks(parent *cfntemplate.Object, nested map[string]cfnstack.NestedStack) *cfntemplate.Object {
	var ids []string
	if parent == nil {
		parent = &cfntemplate.Object{}
	}
	if resources, ok := field(parent, "Resources").(*cfntemplate.Object); ok {
		for _, id := range resources.Keys() {
			if _, ok := nested[id]; ok {
				ids = append(ids, id)
			}
		}
	}
	var rest []string
	for id := range nested {
		if !slices.Contains(ids, id) {
			rest = append(rest, id)
		}
	}
	slices.Sort(rest)
	out := &cfntemplate.Object{}
	for _, id := range jsonjs.Order(append(ids, rest...)) {
		n := nested[id]
		entry := &cfntemplate.Object{}
		if n.PhysicalName != "" {
			entry.Set("physicalName", n.PhysicalName)
		}
		// The synthesized template is what this hotswap deployed.
		entry.Set("deployedTemplate", templateValue(n.Generated))
		entry.Set("nestedStacks", cachedNestedStacks(n.Generated, n.Nested))
		out.Set(id, entry)
	}
	return out
}

// templateValue returns t as a template value, an empty object for nil, since a nil *Object isn't one.
func templateValue(t *cfntemplate.Object) any {
	if t == nil {
		return &cfntemplate.Object{}
	}
	return t
}
