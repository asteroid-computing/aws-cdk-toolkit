// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteImageAssembly(t *testing.T) {
	work := t.TempDir()
	first, err := writeImageAssembly(work, "first", "stack", "run", "first")
	if err != nil {
		t.Fatal(err)
	}
	second, err := writeImageAssembly(work, "second", "stack", "run", "second")
	if err != nil {
		t.Fatal(err)
	}
	type manifest struct {
		DockerImages map[string]struct {
			Source       struct{ Directory string }
			Destinations map[string]struct{ RepositoryName, ImageTag, AssumeRoleARN string }
		}
	}
	read := func(dir string) (string, manifest) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, "stack.assets.json"))
		if err != nil {
			t.Fatal(err)
		}
		var m manifest
		if err := json.Unmarshal(b, &m, json.MatchCaseInsensitiveNames(true)); err != nil {
			t.Fatal(err)
		}
		if len(m.DockerImages) != 1 {
			t.Fatalf("manifest = %+v, want one image", m)
		}
		for id, img := range m.DockerImages {
			d := img.Destinations["current_account-current_region"]
			if img.Source.Directory != "asset.image" || d.ImageTag != id || d.RepositoryName != "cdk-hnb659fds-container-assets-${AWS::AccountId}-${AWS::Region}" {
				t.Errorf("image %s = %+v", id, img)
			}
			if _, err := os.Stat(filepath.Join(dir, "asset.image", "Dockerfile")); err != nil {
				t.Error(err)
			}
			return id, m
		}
		return "", m
	}
	id1, _ := read(first)
	id2, _ := read(second)
	if id1 == id2 {
		t.Errorf("both versions have image %s, want the image to change", id1)
	}
	b, err := os.ReadFile(filepath.Join(first, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var assembly struct {
		Artifacts map[string]struct {
			Type         string
			Dependencies []string
		}
	}
	if err := json.Unmarshal(b, &assembly, json.MatchCaseInsensitiveNames(true)); err != nil {
		t.Fatal(err)
	}
	if a := assembly.Artifacts["stack"]; a.Type != "aws:cloudformation:stack" || len(a.Dependencies) != 1 || a.Dependencies[0] != "stack.assets" {
		t.Errorf("stack artifact = %+v", a)
	}
}
