// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package awsauth

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// The tests in this file port upstream's account-cache tests.
// Upstream's test of the default path under CDK_HOME doesn't apply: this cache has no default path (Epic D's D.2-D3).

func newCache(t *testing.T) accountCache {
	return accountCache{file: filepath.Join(t.TempDir(), "cache", "accounts_partitions.json")}
}

func TestAccountCacheNonWritable(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory the user can't write")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	c := accountCache{file: filepath.Join(dir, "sub", "cache.json")}
	c.put("key", Account{ID: "123", Partition: "aws"})
	if _, ok := c.get("key"); ok {
		t.Error("the cache kept a value it couldn't write")
	}
}

func TestAccountCacheEmpty(t *testing.T) {
	if _, ok := newCache(t).get("foo"); ok {
		t.Error("an empty cache has a value")
	}
}

func TestAccountCachePutGet(t *testing.T) {
	c := newCache(t)
	c.put("key", Account{ID: "value", Partition: "aws"})
	c.put("boo", Account{ID: "bar", Partition: "aws"})
	if a, ok := c.get("key"); !ok || a.ID != "value" {
		t.Errorf("get(key) = %+v, %v", a, ok)
	}
	// Overwrite.
	c.put("key", Account{ID: "newvalue", Partition: "aws"})
	if a, _ := c.get("key"); a.ID != "newvalue" {
		t.Errorf("get(key) = %+v, want newvalue", a)
	}
	if a, _ := c.get("boo"); a.ID != "bar" {
		t.Errorf("get(boo) = %+v, want bar", a)
	}
	// The file is upstream's format.
	b, err := os.ReadFile(c.file)
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"boo\": {\n    \"accountId\": \"bar\",\n    \"partition\": \"aws\"\n  },\n  \"key\": {\n    \"accountId\": \"newvalue\",\n    \"partition\": \"aws\"\n  }\n}"
	if string(b) != want {
		t.Errorf("file =\n%s\nwant\n%s", b, want)
	}
}

func TestAccountCacheEmptiedWhenFull(t *testing.T) {
	c := newCache(t)
	m := map[string]Account{}
	for i := range maxCacheEntries {
		m[fmt.Sprintf("key%d", i)] = Account{ID: fmt.Sprintf("value%d", i), Partition: "aws"}
	}
	b, _ := json.Marshal(m)
	os.MkdirAll(filepath.Dir(c.file), 0o755)
	if err := os.WriteFile(c.file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if a, ok := c.get("key999"); !ok || a.ID != "value999" {
		t.Fatalf("get(key999) = %+v, %v", a, ok)
	}
	c.put("key1001", Account{ID: "value1001", Partition: "aws"})
	if _, ok := c.get("key999"); ok {
		t.Error("the full cache wasn't emptied")
	}
	if len(c.load()) != 1 {
		t.Errorf("the cache holds %d entries, want 1", len(c.load()))
	}
}

func TestAccountCacheNotJSON(t *testing.T) {
	c := newCache(t)
	os.MkdirAll(filepath.Dir(c.file), 0o755)
	os.WriteFile(c.file, []byte("not json"), 0o600)
	if _, ok := c.get("key"); ok {
		t.Error("a corrupt cache has a value")
	}
	c.put("key", Account{ID: "value", Partition: "aws"})
	if a, ok := c.get("key"); !ok || a.ID != "value" {
		t.Errorf("after put, get(key) = %+v, %v", a, ok)
	}
}

func TestAccountCacheUnreadable(t *testing.T) {
	// A directory where the file should be can't be read.
	c := newCache(t)
	os.MkdirAll(c.file, 0o755)
	if _, ok := c.get("key"); ok {
		t.Error("an unreadable cache has a value")
	}
	c.put("key", Account{ID: "value", Partition: "aws"})
}

func TestAccountCacheNoFile(t *testing.T) {
	var c accountCache
	c.put("key", Account{ID: "value", Partition: "aws"})
	if _, ok := c.get("key"); ok {
		t.Error("a cache with no file kept a value")
	}
}
