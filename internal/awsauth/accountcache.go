// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package awsauth

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"path/filepath"
)

// maxCacheEntries is the size at which the account cache is emptied, as upstream's MAX_ENTRIES.
const maxCacheEntries = 1000

// accountCache is upstream's AccountAccessKeyCache: a file mapping access key IDs to the accounts they belong to, which saves an STS call per run.
// Its format is upstream's, so the toolkit and the CDK CLI can share ~/.cdk/cache/accounts_partitions.json.
// It is only a cache: a file that can't be read is treated as empty, and one that can't be written is left alone.
//
// Unlike upstream, it writes a temporary file and renames it over the cache, so two processes writing at once can't corrupt it (Epic D's ED-4).
// The zero value, with no file, caches nothing.
type accountCache struct {
	file string
}

// get returns the account cached for accessKeyID.
func (c accountCache) get(accessKeyID string) (Account, bool) {
	a, ok := c.load()[accessKeyID]
	return a, ok
}

// put caches account for accessKeyID, emptying the cache first when it is full.
func (c accountCache) put(accessKeyID string, account Account) {
	if c.file == "" {
		return
	}
	m := c.load()
	if len(m) >= maxCacheEntries {
		m = map[string]Account{}
	}
	m[accessKeyID] = account
	c.save(m)
}

func (c accountCache) load() map[string]Account {
	m := map[string]Account{}
	if c.file == "" {
		return m
	}
	b, err := os.ReadFile(c.file)
	if err != nil {
		return m
	}
	if json.Unmarshal(b, &m) != nil {
		// Upstream's concurrent writes could leave the file corrupt; an empty cache is fine.
		return map[string]Account{}
	}
	return m
}

func (c accountCache) save(m map[string]Account) {
	b, err := json.Marshal(m, json.Deterministic(true), jsontext.WithIndent("  "))
	if err != nil {
		return
	}
	dir := filepath.Dir(c.file)
	if os.MkdirAll(dir, 0o755) != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(c.file)+".*")
	if err != nil {
		return
	}
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(tmp.Name(), c.file) != nil {
		os.Remove(tmp.Name())
	}
}
