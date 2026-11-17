// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package deploy

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// The tests of upstream's hotswap-template-cache.test.ts, then tests of M.1-D8's file format, written and read as the CDK CLI writes it.

const cacheStack = "MyStack"

// The environments of upstream's tests, "111111111111/us-east-1" and "222222222222/us-west-2".
var (
	envA = [2]string{"111111111111", "us-east-1"}
	envB = [2]string{"222222222222", "us-west-2"}
)

// tpl parses a template written as JSON.
func tpl(t *testing.T, s string) *cfntemplate.Object {
	t.Helper()
	v, err := cfntemplate.ParseJSON([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return v.(*cfntemplate.Object)
}

// writeAsset writes a nested stack's template into the assembly directory dir.
func writeAsset(t *testing.T, dir, path, template string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, path), []byte(template), 0o644); err != nil {
		t.Fatal(err)
	}
}

// sameJSON reports whether two templates write the same JSON.
func sameJSON(t *testing.T, a, b *cfntemplate.Object) bool {
	t.Helper()
	aj, err := cfntemplate.FormatJSON(templateValue(a), "")
	if err != nil {
		t.Fatal(err)
	}
	bj, err := cfntemplate.FormatJSON(templateValue(b), "")
	if err != nil {
		t.Fatal(err)
	}
	return string(aj) == string(bj)
}

func nestedRoot(path string) string {
	return `{"Resources": {"Nested": {"Type": "AWS::CloudFormation::Stack", "Metadata": {"aws:asset:path": "` + path + `"}}}}`
}

func TestHotswapCacheUpstream(t *testing.T) {
	t.Run("read and write root and nested stacks to hotswap cache file", func(t *testing.T) {
		dir := t.TempDir()
		root := tpl(t, nestedRoot("nested.template.json"))
		const generated = `{"Resources": {"Fn": {"Type": "AWS::Lambda::Function", "Properties": {"Code": "new"}}}}`
		writeAsset(t, dir, "nested.template.json", generated)
		nested := map[string]cfnstack.NestedStack{"Nested": {
			PhysicalName: "MyStack-Nested-ABC",
			Deployed:     tpl(t, `{"Resources": {"Fn": {"Type": "AWS::Lambda::Function"}}}`),
			Generated:    tpl(t, generated),
		}}
		if err := WriteHotswapCache(dir, cacheStack, envA[0], envA[1], root, nested); err != nil {
			t.Fatal(err)
		}
		c := ReadHotswapCache(dir, cacheStack, envA[0], envA[1], root)
		if c == nil {
			t.Fatal("ReadHotswapCache() = nil, want the cache")
		}
		if !sameJSON(t, c.Root, root) {
			t.Errorf("Root = %v, want %v", c.Root, root)
		}
		if got := c.Nested["Nested"].PhysicalName; got != "MyStack-Nested-ABC" {
			t.Errorf("physical name = %q, want MyStack-Nested-ABC", got)
		}
		if !sameJSON(t, c.Nested["Nested"].Generated, tpl(t, generated)) {
			t.Errorf("generated template = %v, want %s", c.Nested["Nested"].Generated, generated)
		}
	})
	t.Run("read returns undefined when no cache exists", func(t *testing.T) {
		if c := ReadHotswapCache(t.TempDir(), "NoSuchStack", envA[0], envA[1], &cfntemplate.Object{}); c != nil {
			t.Errorf("ReadHotswapCache() = %+v, want nil", c)
		}
	})
	t.Run("nested generatedTemplate is read fresh from disk, not from cache", func(t *testing.T) {
		dir := t.TempDir()
		root := tpl(t, nestedRoot("nested.template.json"))
		const v1 = `{"Resources": {"Fn": {"Type": "AWS::Lambda::Function", "Properties": {"Code": "v1"}}}}`
		const v2 = `{"Resources": {"Fn": {"Type": "AWS::Lambda::Function", "Properties": {"Code": "v2"}}}}`
		writeAsset(t, dir, "nested.template.json", v1)
		if err := WriteHotswapCache(dir, cacheStack, envA[0], envA[1], root, map[string]cfnstack.NestedStack{"Nested": {PhysicalName: "phys", Deployed: tpl(t, `{"Resources": {}}`), Generated: tpl(t, v1)}}); err != nil {
			t.Fatal(err)
		}
		// A new synthesis writes the asset again.
		writeAsset(t, dir, "nested.template.json", v2)
		c := ReadHotswapCache(dir, cacheStack, envA[0], envA[1], root)
		if c == nil || !sameJSON(t, c.Nested["Nested"].Generated, tpl(t, v2)) {
			t.Errorf("cache = %+v, want the nested template read from the assembly", c)
		}
	})
	t.Run("cache stores generatedTemplate as the new deployedTemplate", func(t *testing.T) {
		dir := t.TempDir()
		const generated = `{"Resources": {"New": {"Type": "AWS::SNS::Topic"}}}`
		if err := WriteHotswapCache(dir, cacheStack, envA[0], envA[1], tpl(t, `{"Resources": {}}`), map[string]cfnstack.NestedStack{"Nested": {PhysicalName: "phys", Deployed: tpl(t, `{"Resources": {"Old": {"Type": "AWS::SNS::Topic"}}}`), Generated: tpl(t, generated)}}); err != nil {
			t.Fatal(err)
		}
		cached, err := cfntemplate.ReadTemplateFile(filepath.Join(dir, ".hotswap-cache", "MyStack.111111111111_us-east-1.json"))
		if err != nil {
			t.Fatal(err)
		}
		stacks, _ := cached.Get("nestedStacks")
		entry, _ := stacks.(*cfntemplate.Object).Get("Nested")
		deployed, _ := entry.(*cfntemplate.Object).Get("deployedTemplate")
		if !sameJSON(t, deployed.(*cfntemplate.Object), tpl(t, generated)) {
			t.Errorf("cached deployedTemplate = %v, want %s", deployed, generated)
		}
	})
	t.Run("non-CloudFormation::Stack resources are skipped during hydration", func(t *testing.T) {
		dir := t.TempDir()
		const generated = `{"Resources": {"SomeFunc": {"Type": "AWS::Lambda::Function"}}}`
		writeAsset(t, dir, "nested.template.json", generated)
		root := tpl(t, `{"Resources": {"Lambda": {"Type": "AWS::Lambda::Function", "Properties": {"Code": "x"}}, "Nested": {"Type": "AWS::CloudFormation::Stack", "Metadata": {"aws:asset:path": "nested.template.json"}}}}`)
		if err := WriteHotswapCache(dir, cacheStack, envA[0], envA[1], root, map[string]cfnstack.NestedStack{"Nested": {PhysicalName: "phys", Deployed: &cfntemplate.Object{}, Generated: tpl(t, generated)}}); err != nil {
			t.Fatal(err)
		}
		c := ReadHotswapCache(dir, cacheStack, envA[0], envA[1], root)
		if c == nil || len(c.Nested) != 1 {
			t.Fatalf("cache = %+v, want only the nested stack", c)
		}
		if _, ok := c.Nested["Nested"]; !ok {
			t.Errorf("nested stacks = %v, want Nested", c.Nested)
		}
	})
	t.Run("deeply nested stacks are hydrated recursively", func(t *testing.T) {
		dir := t.TempDir()
		const level2 = `{"Resources": {"Deep": {"Type": "AWS::SQS::Queue"}}}`
		const level1 = `{"Resources": {"Level2": {"Type": "AWS::CloudFormation::Stack", "Metadata": {"aws:asset:path": "level2.template.json"}}, "ResourceLogs": {"Type": "AWS::Logs::LogGroup"}}}`
		writeAsset(t, dir, "level2.template.json", level2)
		writeAsset(t, dir, "level1.template.json", level1)
		root := tpl(t, `{"Resources": {"Level1": {"Type": "AWS::CloudFormation::Stack", "Metadata": {"aws:asset:path": "level1.template.json"}}, "SomeFunc": {"Type": "AWS::Lambda::Function"}}}`)
		nested := map[string]cfnstack.NestedStack{"Level1": {
			PhysicalName: "phys-l1",
			Deployed:     &cfntemplate.Object{},
			Generated:    tpl(t, level1),
			Nested:       map[string]cfnstack.NestedStack{"Level2": {PhysicalName: "phys-l2", Deployed: &cfntemplate.Object{}, Generated: tpl(t, level2)}},
		}}
		if err := WriteHotswapCache(dir, cacheStack, envA[0], envA[1], root, nested); err != nil {
			t.Fatal(err)
		}
		c := ReadHotswapCache(dir, cacheStack, envA[0], envA[1], root)
		if c == nil {
			t.Fatal("ReadHotswapCache() = nil")
		}
		l1 := c.Nested["Level1"]
		if l1.PhysicalName != "phys-l1" || !sameJSON(t, l1.Generated, tpl(t, level1)) {
			t.Errorf("Level1 = %+v", l1)
		}
		l2 := l1.Nested["Level2"]
		if l2.PhysicalName != "phys-l2" || !sameJSON(t, l2.Generated, tpl(t, level2)) {
			t.Errorf("Level2 = %+v", l2)
		}
	})
	t.Run("invalidateHotswapTemplateCache removes the cache file", func(t *testing.T) {
		dir := t.TempDir()
		if err := WriteHotswapCache(dir, cacheStack, envA[0], envA[1], tpl(t, `{"Resources": {"SomeFunc": {"Type": "AWS::Lambda::Function"}}}`), nil); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, ".hotswap-cache", "MyStack.111111111111_us-east-1.json")
		if _, err := os.Stat(file); err != nil {
			t.Fatal(err)
		}
		if err := InvalidateHotswapCache(dir, cacheStack, envA[0], envA[1]); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Errorf("cache still exists: %v", err)
		}
	})
	t.Run("invalidateHotswapTemplateCache is a no-op when cache does not exist", func(t *testing.T) {
		if err := InvalidateHotswapCache(t.TempDir(), "NonExistent", envA[0], envA[1]); err != nil {
			t.Errorf("InvalidateHotswapCache() = %v, want nil", err)
		}
	})
	t.Run("cache from one environment is never returned for a different environment (regression)", func(t *testing.T) {
		dir := t.TempDir()
		root := tpl(t, `{"Resources": {"Fn": {"Type": "AWS::Lambda::Function", "Properties": {"Code": "account-a-code"}}}}`)
		if err := WriteHotswapCache(dir, cacheStack, envA[0], envA[1], root, nil); err != nil {
			t.Fatal(err)
		}
		if c := ReadHotswapCache(dir, cacheStack, envB[0], envB[1], root); c != nil {
			t.Errorf("environment B's cache = %+v, want nil", c)
		}
		if c := ReadHotswapCache(dir, cacheStack, envA[0], envA[1], root); c == nil || !sameJSON(t, c.Root, root) {
			t.Errorf("environment A's cache = %+v, want the root template", c)
		}
		if err := InvalidateHotswapCache(dir, cacheStack, envB[0], envB[1]); err != nil {
			t.Fatal(err)
		}
		if c := ReadHotswapCache(dir, cacheStack, envA[0], envA[1], root); c == nil {
			t.Error("invalidating environment B's cache removed environment A's")
		}
	})
}

// cliCache is a cache file as the CDK CLI writes it, with fs-extra's writeJson and two spaces: a root with a nested stack, deployed, which holds one that isn't.
const cliCache = `{
  "deployedRootTemplate": {
    "Resources": {
      "Queue": {
        "Type": "AWS::SQS::Queue",
        "Properties": {
          "VisibilityTimeout": 30
        }
      },
      "Nested": {
        "Type": "AWS::CloudFormation::Stack",
        "Properties": {
          "TemplateURL": "https://example.com"
        },
        "Metadata": {
          "aws:asset:path": "nested.template.json"
        }
      }
    }
  },
  "nestedStacks": {
    "Nested": {
      "physicalName": "MyStack-Nested-ABC",
      "deployedTemplate": {
        "Resources": {
          "Inner": {
            "Type": "AWS::CloudFormation::Stack",
            "Metadata": {
              "aws:asset:path": "inner.template.json"
            }
          }
        }
      },
      "nestedStacks": {
        "Inner": {
          "deployedTemplate": {
            "Resources": {}
          },
          "nestedStacks": {}
        }
      }
    }
  }
}
`

// TestHotswapCacheFormat checks M.1-D8: the file is the CLI's, byte for byte, both ways.
func TestHotswapCacheFormat(t *testing.T) {
	dir := t.TempDir()
	root := tpl(t, `{"Resources": {"Queue": {"Type": "AWS::SQS::Queue", "Properties": {"VisibilityTimeout": 30}}, "Nested": {"Type": "AWS::CloudFormation::Stack", "Properties": {"TemplateURL": "https://example.com"}, "Metadata": {"aws:asset:path": "nested.template.json"}}}}`)
	const nested = `{"Resources": {"Inner": {"Type": "AWS::CloudFormation::Stack", "Metadata": {"aws:asset:path": "inner.template.json"}}}}`
	const inner = `{"Resources": {}}`
	writeAsset(t, dir, "nested.template.json", nested)
	writeAsset(t, dir, "inner.template.json", inner)

	t.Run("written as the CLI writes it", func(t *testing.T) {
		stacks := map[string]cfnstack.NestedStack{"Nested": {
			PhysicalName: "MyStack-Nested-ABC",
			Deployed:     &cfntemplate.Object{},
			Generated:    tpl(t, nested),
			// Not deployed, so it has no physical name, which upstream writes as undefined and so leaves out.
			Nested: map[string]cfnstack.NestedStack{"Inner": {Deployed: &cfntemplate.Object{}, Generated: tpl(t, inner)}},
		}}
		if err := WriteHotswapCache(dir, cacheStack, "123456789012", "eu-west-1", root, stacks); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(dir, ".hotswap-cache", "MyStack.123456789012_eu-west-1.json"))
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != cliCache {
			t.Errorf("cache file =\n%s\nwant\n%s", b, cliCache)
		}
	})
	t.Run("read as the CLI wrote it", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(dir, ".hotswap-cache", "MyStack.123456789012_eu-west-2.json"), []byte(cliCache), 0o644); err != nil {
			t.Fatal(err)
		}
		c := ReadHotswapCache(dir, cacheStack, "123456789012", "eu-west-2", root)
		if c == nil {
			t.Fatal("ReadHotswapCache() = nil")
		}
		if !sameJSON(t, c.Root, root) {
			t.Errorf("Root = %v", c.Root)
		}
		n := c.Nested["Nested"]
		if n.PhysicalName != "MyStack-Nested-ABC" || !sameJSON(t, n.Deployed, tpl(t, nested)) || !sameJSON(t, n.Generated, tpl(t, nested)) {
			t.Errorf("Nested = %+v", n)
		}
		if in, ok := n.Nested["Inner"]; !ok || in.PhysicalName != "" || !sameJSON(t, in.Generated, tpl(t, inner)) {
			t.Errorf("Inner = %+v, %t", in, ok)
		}
	})
	t.Run("a cache that can't be read is no cache", func(t *testing.T) {
		for name, body := range map[string]string{
			"not JSON":      "{",
			"not an object": "[]",
			// Upstream reads the root's nested stacks without a default, which fails when the template has one.
			"no nested stacks for a template with one": `{"deployedRootTemplate": {}}`,
			// inner.template.json isn't written in this directory.
			"a nested template missing": `{"deployedRootTemplate": {}, "nestedStacks": {"Nested": {"deployedTemplate": {}, "nestedStacks": {"Inner": {}}}}}`,
		} {
			sub := t.TempDir()
			writeAsset(t, sub, "nested.template.json", nested)
			if err := os.MkdirAll(filepath.Join(sub, ".hotswap-cache"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(sub, ".hotswap-cache", "MyStack.1_r.json"), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			if c := ReadHotswapCache(sub, cacheStack, "1", "r", root); c != nil {
				t.Errorf("%s: ReadHotswapCache() = %+v, want nil", name, c)
			}
		}
	})
	t.Run("a nested stack the cache doesn't hold is left out", func(t *testing.T) {
		sub := t.TempDir()
		writeAsset(t, sub, "nested.template.json", nested)
		if err := WriteHotswapCache(sub, cacheStack, "1", "r", root, nil); err != nil {
			t.Fatal(err)
		}
		c := ReadHotswapCache(sub, cacheStack, "1", "r", root)
		if c == nil || len(c.Nested) != 0 {
			t.Errorf("cache = %+v, want no nested stacks", c)
		}
	})
}
