// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"maps"
	"path/filepath"
	"slices"
	"testing"
)

func TestWriteRefactorAssembly(t *testing.T) {
	for name, want := range map[string]map[string][]string{
		"before": {"from": {"Bucket", "Topic"}, "to": {"Topic"}},
		"after":  {"from": {"Topic"}, "to": {"Moved", "Topic"}},
	} {
		dir, err := writeRefactorAssembly(t.TempDir(), name, "from", "to", name == "after")
		if err != nil {
			t.Fatal(err)
		}
		var manifest struct {
			Artifacts map[string]struct {
				Properties map[string]string `json:"properties"`
			} `json:"artifacts"`
		}
		readJSON(t, filepath.Join(dir, "manifest.json"), &manifest)
		for stack, ids := range want {
			var template struct {
				Resources map[string]any
				Outputs   map[string]any
			}
			readJSON(t, filepath.Join(dir, manifest.Artifacts[stack].Properties["templateFile"]), &template)
			if got := slices.Sorted(maps.Keys(template.Resources)); !slices.Equal(got, ids) || (len(template.Outputs) == 1) != (len(ids) == 2) {
				t.Errorf("%s: stack %s holds %q with outputs %v, want %q, and the bucket's name beside the bucket", name, stack, got, template.Outputs, ids)
			}
		}
	}
}
