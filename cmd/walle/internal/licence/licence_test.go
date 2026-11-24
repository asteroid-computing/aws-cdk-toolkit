// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package licence

import (
	"bytes"
	"go/build"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"testing"
)

const (
	short   = Copyright + "\n" + SPDX + "\n"
	derived = short + "//\n" + Derived + "\n"

	semverShort = Copyright + "\n" + SemverSPDX + "\n"
	semver      = semverShort + "//\n" + SemverDerived + "\n"

	yamlShort   = Copyright + "\n" + YAMLSPDX + "\n"
	yaml        = yamlShort + "//\n" + YAMLDerived + "\n"
	yamlDerived = yamlShort + "//\n" + Derived + "\n" + YAMLDerived + "\n"

	// A file in the library, and one in the port of node-semver.
	libFile    = "internal/p/p.go"
	semverFile = SemverDir + "/semver.go"
)

func TestAdd(t *testing.T) {
	tests := []struct {
		name    string
		file    string
		src     string
		derived bool
		want    string
		changed bool
	}{
		{
			name:    "no header",
			src:     "// Package p does things.\npackage p\n",
			want:    short + "\n// Package p does things.\npackage p\n",
			changed: true,
		},
		{
			name:    "no header, derived",
			src:     "package p\n",
			derived: true,
			want:    derived + "\npackage p\n",
			changed: true,
		},
		{
			name:    "build constraint",
			src:     "//go:build unix\n\npackage p\n",
			want:    short + "\n//go:build unix\n\npackage p\n",
			changed: true,
		},
		{
			name: "header already",
			src:  short + "\npackage p\n",
			want: short + "\npackage p\n",
		},
		{
			name:    "header already, derived asked",
			src:     short + "\n// Package p does things.\npackage p\n",
			derived: true,
			want:    derived + "\n// Package p does things.\npackage p\n",
			changed: true,
		},
		{
			name:    "derived already",
			src:     derived + "\npackage p\n",
			derived: true,
			want:    derived + "\npackage p\n",
		},
		{
			name: "derived already, not asked",
			src:  derived + "\npackage p\n",
			want: derived + "\npackage p\n",
		},
		{
			name:    "semver, no header",
			file:    semverFile,
			src:     "package semver\n",
			want:    semver + "\npackage semver\n",
			changed: true,
		},
		{
			name:    "semver, no header, derived asked",
			file:    semverFile,
			src:     "package semver\n",
			derived: true,
			want:    semver + "\npackage semver\n",
			changed: true,
		},
		{
			name:    "semver, header without its derivation line",
			file:    semverFile,
			src:     semverShort + "\npackage semver\n",
			want:    semver + "\npackage semver\n",
			changed: true,
		},
		{
			name: "semver, header already",
			file: semverFile,
			src:  semver + "\npackage semver\n",
			want: semver + "\npackage semver\n",
		},
		{
			name:    "yaml, no header",
			file:    YAMLFile,
			src:     "package cfntemplate\n",
			want:    yaml + "\npackage cfntemplate\n",
			changed: true,
		},
		{
			name:    "yaml, no header, derived asked",
			file:    YAMLFile,
			src:     "package cfntemplate\n",
			derived: true,
			want:    yamlDerived + "\npackage cfntemplate\n",
			changed: true,
		},
		{
			name:    "yaml, header without its derivation lines",
			file:    YAMLFile,
			src:     yamlShort + "\npackage cfntemplate\n",
			derived: true,
			want:    yamlDerived + "\npackage cfntemplate\n",
			changed: true,
		},
		{
			name:    "yaml, header with the AWS CDK's derivation line alone",
			file:    YAMLFile,
			src:     yamlShort + "//\n" + Derived + "\n\npackage cfntemplate\n",
			want:    yamlDerived + "\npackage cfntemplate\n",
			changed: true,
		},
		{
			name:    "yaml, header already",
			file:    YAMLFile,
			src:     yamlDerived + "\npackage cfntemplate\n",
			derived: true,
			want:    yamlDerived + "\npackage cfntemplate\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := tt.file
			if file == "" {
				file = libFile
			}
			got, changed, err := Add([]byte(tt.src), file, tt.derived)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want || changed != tt.changed {
				t.Errorf("Add() = %q, %v; want %q, %v", got, changed, tt.want, tt.changed)
			}
			if err := Check(got, file); err != nil {
				t.Errorf("Check(Add()) = %v", err)
			}
			if f, err := format.Source(got); err != nil || string(f) != string(got) {
				t.Errorf("Add()'s output isn't gofmt-formatted: %v\n%s", err, f)
			}
		})
	}
}

func TestAddErrors(t *testing.T) {
	for _, tt := range []struct{ file, src string }{
		{libFile, "// Copyright 2020 Someone Else\n\npackage p\n"},
		{libFile, Copyright + "\npackage p\n"},
		{libFile, short + "package p\n"},
		{libFile, semver + "\npackage p\n"},
		{semverFile, short + "\npackage semver\n"},
	} {
		if _, _, err := Add([]byte(tt.src), tt.file, false); err == nil {
			t.Errorf("Add(%q, %s) succeeded", tt.src, tt.file)
		}
	}
}

// TestAddKeepsPackageComment checks that the header isn't taken for the package comment, and that the build constraint below it still applies.
func TestAddKeepsPackageComment(t *testing.T) {
	src, _, err := Add([]byte("//go:build unix\n\n// Package p does things.\npackage p\n"), libFile, true)
	if err != nil {
		t.Fatal(err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), "p.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Doc.Text(); got != "Package p does things.\n" {
		t.Errorf("package comment = %q", got)
	}
	ctx := build.Default
	ctx.GOOS = "windows"
	ctx.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(src)), nil }
	if match, err := ctx.MatchFile(".", "p.go"); err != nil || match {
		t.Errorf("MatchFile on windows = %v, %v; want the unix constraint to exclude it", match, err)
	}
}

func TestCheck(t *testing.T) {
	tests := []struct {
		name string
		file string
		src  string
		ok   bool
	}{
		{"short", libFile, short + "\npackage p\n", true},
		{"derived", libFile, derived + "\npackage p\n", true},
		{"generated", libFile, short + "\n// Code generated by x. DO NOT EDIT.\n\npackage p\n", true},
		{"missing", libFile, "package p\n", false},
		{"SPDX only", libFile, SPDX + "\n\npackage p\n", false},
		{"other licence", libFile, Copyright + "\n// SPDX-License-Identifier: MIT\n\npackage p\n", false},
		{"no blank line", libFile, short + "// Package p does things.\npackage p\n", false},
		{"header alone", libFile, short, false},
		{"semver", semverFile, semver + "\npackage semver\n", true},
		{"semver test", SemverDir + "/semver_test.go", semver + "\npackage semver\n", true},
		{"semver variant outside its directory", libFile, semver + "\npackage p\n", false},
		{"semver variant in a directory below it", SemverDir + "/sub/x.go", semver + "\npackage sub\n", false},
		{"semver variant at the top level", "semver.go", semver + "\npackage m\n", false},
		{"plain header in semver's directory", semverFile, short + "\npackage semver\n", false},
		{"yaml", YAMLFile, yamlDerived + "\npackage cfntemplate\n", true},
		{"yaml variant in another file", "internal/cfntemplate/yaml.go", yamlDerived + "\npackage cfntemplate\n", false},
		{"plain header on the yaml port", YAMLFile, derived + "\npackage cfntemplate\n", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := Check([]byte(tt.src), tt.file); (err == nil) != tt.ok {
				t.Errorf("Check() = %v, want ok %v", err, tt.ok)
			}
		})
	}
}
