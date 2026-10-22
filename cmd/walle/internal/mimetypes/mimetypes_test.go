// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package mimetypes

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/licence"
)

// TestGenerateLicenceHeader checks that the table starts with the licence header, which points to mime's licence in NOTICE, and that Go still recognises it as generated.
func TestGenerateLicenceHeader(t *testing.T) {
	src, err := Generate(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(src), licence.Header(false)+"//\n// The table is generated from the type lists of mime 2.6.0, ") || !strings.Contains(string(src), "MIT License; see NOTICE.\n\n// Code generated ") {
		t.Errorf("the table doesn't start with the licence header, then the generated comment:\n%.600s", src)
	}
	if err := licence.Check(src, OutputPath); err != nil {
		t.Error(err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), OutputPath, src, parser.ParseComments|parser.PackageClauseOnly)
	if err != nil {
		t.Fatal(err)
	}
	if !ast.IsGenerated(f) {
		t.Error("the table isn't recognised as generated")
	}
	if f.Doc != nil {
		t.Errorf("the table has a package comment, %q", f.Doc.Text())
	}
}

func TestGenerate(t *testing.T) {
	standard := []byte(`module.exports = {"text/plain":["txt","text","conf"],"image/PNG":["PNG"],"application/x-thing":["*txt2","thing"]};`)
	other := []byte("module.exports = {\"application/x-other\":[\"oth\"]};\n")
	got, err := Generate(standard, other)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"txt":   "text/plain",`, `"png":   "image/png",`, `"thing": "application/x-thing",`, `"oth":   "application/x-other",`} {
		if !strings.Contains(string(got), want) {
			t.Errorf("table lacks %s:\n%s", want, got)
		}
	}
	if strings.Contains(string(got), "txt2") {
		t.Errorf("table has the *-prefixed extension:\n%s", got)
	}
}

func TestGenerateEmpty(t *testing.T) {
	got, err := Generate(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "var mimeTypes = map[string]string{}") {
		t.Errorf("empty table:\n%s", got)
	}
}

func TestGenerateConflict(t *testing.T) {
	_, err := Generate([]byte(`module.exports = {"a/b":["x"]};`), []byte(`module.exports = {"c/d":["x"]};`))
	if err == nil || !strings.Contains(err.Error(), `"x"`) {
		t.Errorf("error = %v, want one naming the extension", err)
	}
}

func TestGenerateMalformed(t *testing.T) {
	if _, err := Generate([]byte(`exports.x = {}`), nil); err == nil {
		t.Error("no error for a list that isn't a module.exports object")
	}
}
