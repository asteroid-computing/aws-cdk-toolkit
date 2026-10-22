// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// readJSON reads the JSON file into v, failing the test on any error.
func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatal(err)
	}
}

func TestWriteNestedAssembly(t *testing.T) {
	work := t.TempDir()
	keys := map[string]bool{}
	for _, run := range []string{"one", "two"} {
		dir, err := writeNestedAssembly(work, run, "stack", run)
		if err != nil {
			t.Fatal(err)
		}
		var manifest struct {
			Artifacts map[string]struct {
				Properties map[string]any `json:"properties"`
			} `json:"artifacts"`
		}
		readJSON(t, filepath.Join(dir, "manifest.json"), &manifest)
		var assets struct {
			Files map[string]struct {
				Source struct {
					Path string `json:"path"`
				} `json:"source"`
				Destinations map[string]struct {
					ObjectKey string `json:"objectKey"`
				} `json:"destinations"`
			} `json:"files"`
		}
		readJSON(t, filepath.Join(dir, "stack.assets.json"), &assets)
		var template struct {
			Resources map[string]struct {
				Properties struct {
					TemplateURL map[string]string `json:"TemplateURL"`
				} `json:"Properties"`
			} `json:"Resources"`
		}
		readJSON(t, filepath.Join(dir, "stack.template.json"), &template)

		objects := map[string]string{} // object key by source path
		for _, f := range assets.Files {
			if _, err := os.Stat(filepath.Join(dir, f.Source.Path)); err != nil {
				t.Errorf("asset source %s: %v", f.Source.Path, err)
			}
			objects[f.Source.Path] = f.Destinations["current_account-current_region"].ObjectKey
			keys[objects[f.Source.Path]] = true
		}
		if len(objects) != 2 {
			t.Fatalf("assets %+v, want the two templates", assets)
		}
		if got, want := manifest.Artifacts["stack"].Properties["stackTemplateAssetObjectUrl"], "s3://cdk-hnb659fds-assets-${AWS::AccountId}-${AWS::Region}/"+objects["stack.template.json"]; got != want {
			t.Errorf("stackTemplateAssetObjectUrl = %v, want %s", got, want)
		}
		if u := template.Resources["Nested"].Properties.TemplateURL["Fn::Sub"]; !strings.HasSuffix(u, "/"+objects["stackNested.nested.template.json"]) {
			t.Errorf("the nested stack's TemplateURL = %q, want its template's object", u)
		}
	}
	if len(keys) != 4 {
		t.Errorf("object keys %v, want each run's own", keys)
	}
}

func TestWriteFixtureAssembly(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	dir, err := writeFixtureAssembly(&repo{root: root}, t.TempDir(), "app", "two-empty-stacks", map[string]string{"Stack1": "one", "Stack2": "two"})
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Artifacts map[string]struct {
			Properties map[string]any `json:"properties"`
		} `json:"artifacts"`
	}
	readJSON(t, filepath.Join(dir, "manifest.json"), &manifest)
	if got1, got2 := manifest.Artifacts["Stack1"].Properties["stackName"], manifest.Artifacts["Stack2"].Properties["stackName"]; got1 != "one" || got2 != "two" {
		t.Errorf("stack names %v and %v, want one and two", got1, got2)
	}
	if _, err := writeFixtureAssembly(&repo{root: root}, t.TempDir(), "app", "two-empty-stacks", map[string]string{"Stack3": "three"}); err == nil {
		t.Error("writeFixtureAssembly() with a stack the fixture lacks succeeded, want an error")
	}
}
