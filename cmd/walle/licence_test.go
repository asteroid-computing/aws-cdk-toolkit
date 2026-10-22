// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/licence"
)

// licenceTree writes files, by slash-separated path relative to a new temporary directory, and returns the directory.
func licenceTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

const (
	header       = licence.Copyright + "\n" + licence.SPDX + "\n\n"
	semverHeader = licence.Copyright + "\n" + licence.SemverSPDX + "\n//\n" + licence.SemverDerived + "\n\n"
	semverFile   = licence.SemverDir + "/semver.go"
)

// goodTree is a repository that passes the licence check: three modules, each with the root's LICENSE and NOTICE, and Go files with the header, node-semver's port with its own.
func goodTree() map[string]string {
	return map[string]string{
		"go.mod":                 "module example.com/m\n",
		"LICENSE":                "licence\n",
		"NOTICE":                 "notice\n",
		"a.go":                   header + "package a\n",
		semverFile:               semverHeader + "package semver\n",
		"pkg/b.go":               header + "//go:build unix\n\npackage pkg\n",
		"tool/go.mod":            "module example.com/m/tool\n",
		"tool/LICENSE":           "licence\n",
		"tool/NOTICE":            "notice\n",
		"tool/main.go":           header + "package main\n",
		"apps/x/go.mod":          "module example.com/m/apps/x\n",
		"apps/x/LICENSE":         "licence\n",
		"apps/x/NOTICE":          "notice\n",
		"testdata/c.go":          "package c\n",
		".claude/worktrees/d.go": "package d\n",
		"_tmp/e.go":              "package e\n",
	}
}

func TestLicenceCheck(t *testing.T) {
	tests := []struct {
		name    string
		change  map[string]string
		remove  []string
		wantErr string
	}{
		{name: "good"},
		{name: "file without header", change: map[string]string{"pkg/c.go": "package pkg\n"}, wantErr: "pkg/c.go"},
		{name: "header not followed by a blank line", change: map[string]string{"a.go": strings.TrimSuffix(header, "\n") + "package a\n"}, wantErr: "a.go: the licence header isn't followed"},
		{name: "node-semver's header outside its directory", change: map[string]string{"pkg/c.go": semverHeader + "package pkg\n"}, wantErr: "pkg/c.go"},
		{name: "plain header in node-semver's directory", change: map[string]string{semverFile: header + "package semver\n"}, wantErr: semverFile},
		{name: "module NOTICE differs", change: map[string]string{"tool/NOTICE": "old notice\n"}, wantErr: "tool/NOTICE"},
		{name: "module LICENSE missing", remove: []string{"apps/x/LICENSE"}, wantErr: "apps/x/LICENSE"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := goodTree()
			for k, v := range tt.change {
				files[k] = v
			}
			for _, k := range tt.remove {
				delete(files, k)
			}
			err := licenceCheck(&repo{root: licenceTree(t, files)})
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("licenceCheck() = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("licenceCheck() = %v, want an error naming %q", err, tt.wantErr)
			}
		})
	}
}

func TestWalkGo(t *testing.T) {
	files, modules, err := walkGo(licenceTree(t, goodTree()))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a.go", semverFile, "pkg/b.go", "tool/main.go"}; !reflect.DeepEqual(files, want) {
		t.Errorf("files = %q, want %q", files, want)
	}
	if want := []string{"apps/x", "tool"}; !reflect.DeepEqual(modules, want) {
		t.Errorf("modules = %q, want %q", modules, want)
	}
}

func TestHeadersCmd(t *testing.T) {
	root := licenceTree(t, map[string]string{
		"go.mod":       "module example.com/m\n",
		"ours.go":      "package m\n",
		"ported.go":    "// Package m ports things.\npackage m\n",
		"has.go":       header + "package m\n",
		"tool/go.mod":  "module example.com/m/tool\n",
		"tool/main.go": "//go:build unix\n\npackage main\n",
		semverFile:     "package semver\n",
	})
	r := &repo{root: root}
	if err := (&headersCmd{Derived: true, Paths: []string{"ported.go"}}).Run(r); err != nil {
		t.Fatal(err)
	}
	if err := (&headersCmd{}).Run(r); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"ours.go":      header + "package m\n",
		"ported.go":    licence.Header(true) + "\n// Package m ports things.\npackage m\n",
		"has.go":       header + "package m\n",
		"tool/main.go": header + "//go:build unix\n\npackage main\n",
		semverFile:     semverHeader + "package semver\n",
	}
	for name, w := range want {
		got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != w {
			t.Errorf("%s = %q, want %q", name, got, w)
		}
	}
	if err := (&headersCmd{Derived: true}).Run(r); err == nil {
		t.Error("--derived with no paths succeeded")
	}
}
