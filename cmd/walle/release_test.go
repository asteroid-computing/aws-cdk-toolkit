// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"maps"
	"strings"
	"testing"
)

const testCommit = "0123456789abcdef0123456789abcdef01234567"

// releaseTree is a repository that passes the checklist.
func releaseTree() map[string]string {
	return map[string]string{
		"go.mod":                "module example.com/lib\n\ngo 1.27.0\n",
		"LICENSE":               "Apache License\n",
		"NOTICE":                "A port of upstream at commit " + testCommit + ".\n",
		"README.md":             "A library.\n",
		"pkg/doc.go":            "// Package pkg does things.\npackage pkg\n",
		"pkg/other.go":          "package pkg\n\n// A comment that says the image is being built.\nfunc F() {}\n",
		"cmd/tool/go.mod":       "module example.com/lib/cmd/tool\n\ngo 1.27.0\n\nreplace example.com/lib => ../..\n",
		"cmd/tool/doc.go":       "// Package main is being built.\npackage main\n",
		"pkg/testdata/doc.go":   "// being built\npackage testdata\n",
		"pkg/internal/other.go": "package internal\n",
	}
}

func TestReleaseChecklist(t *testing.T) {
	tests := []struct {
		name   string
		change func(map[string]string)
		want   []string
	}{
		{"ready", func(map[string]string) {}, nil},
		{"no LICENSE", func(f map[string]string) { delete(f, "LICENSE") }, []string{"LICENSE is missing"}},
		{"empty NOTICE", func(f map[string]string) { f["NOTICE"] = "\n" }, []string{"NOTICE is empty"}},
		{"NOTICE of another commit", func(f map[string]string) { f["NOTICE"] = "at commit fedcba\n" }, []string{"NOTICE doesn't name the upstream commit " + testCommit}},
		{"replace", func(f map[string]string) {
			f["go.mod"] += "\nreplace example.com/dep => ../dep\n"
		}, []string{"go.mod has a replace directive for example.com/dep"}},
		{"README", func(f map[string]string) { f["README.md"] = "There is no usable API yet.\n" }, []string{`README.md says "no usable API"`}},
		{"package doc", func(f map[string]string) {
			f["pkg/doc.go"] = "// Package pkg is Being Built.\npackage pkg\n"
		}, []string{`pkg/doc.go says "is being built"`}},
		{"package comment outside doc.go", func(f map[string]string) {
			f["pkg/other.go"] = "// Package pkg has no usable API.\npackage pkg\n"
			f["pkg/doc.go"] = "package pkg\n"
		}, []string{`pkg/other.go says "no usable API"`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := maps.Clone(releaseTree())
			tt.change(files)
			got, err := releaseChecklist(licenceTree(t, files), testCommit)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("problems = %q, want those starting %q", got, tt.want)
			}
			for i, w := range tt.want {
				if !strings.HasPrefix(got[i], w) {
					t.Errorf("problem %d = %q, want it to start %q", i, got[i], w)
				}
			}
		})
	}
}

func TestReleaseVersions(t *testing.T) {
	tests := []struct {
		name, manifest string
		tags           []string
		version, base  string
		wantErr        bool
	}{
		{"a patch release", `{".":"0.1.1"}`, []string{"v0.1.0"}, "v0.1.1", "v0.1.0", false},
		{"the latest earlier tag", `{".":"0.3.0"}`, []string{"v0.10.0", "v0.2.0", "v0.9.0", "v0.3.0", "v0.4.0"}, "v0.3.0", "v0.2.0", false},
		{"no earlier tag", `{".":"0.1.0"}`, nil, "v0.1.0", "", false},
		{"other tags are ignored", `{".":"0.2.0"}`, []string{"vnext", "v0.1.0"}, "v0.2.0", "v0.1.0", false},
		{"no root package", `{"other":"0.1.0"}`, nil, "", "", true},
		{"not a version", `{".":"soon"}`, nil, "", "", true},
		{"not JSON", `0.1.0`, nil, "", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			version, base, err := releaseVersions([]byte(tt.manifest), tt.tags)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, want error: %v", err, tt.wantErr)
			}
			if version != tt.version || base != tt.base {
				t.Errorf("releaseVersions = %q, %q; want %q, %q", version, base, tt.version, tt.base)
			}
		})
	}
}
