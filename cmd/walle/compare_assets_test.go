// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/zip"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteAssetsAssembly(t *testing.T) {
	work := t.TempDir()
	first, err := writeAssetsAssembly(work, "first", "stack", "run", "first")
	if err != nil {
		t.Fatal(err)
	}
	second, err := writeAssetsAssembly(work, "second", "stack", "run", "second")
	if err != nil {
		t.Fatal(err)
	}
	read := func(dir, file string, v any) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, v, json.MatchCaseInsensitiveNames(true)); err != nil {
			t.Fatal(err)
		}
	}
	type manifest struct {
		Files map[string]struct {
			Source struct {
				Path, Packaging string
			}
			Destinations map[string]struct {
				ObjectKey string
			}
		}
	}
	var m1, m2 manifest
	read(first, "stack.assets.json", &m1)
	read(second, "stack.assets.json", &m2)
	if len(m1.Files) != 2 || len(m2.Files) != 2 {
		t.Fatalf("asset manifests = %+v and %+v, want two assets each", m1, m2)
	}
	var code1, code2, data1, data2 string
	for id, f := range m1.Files {
		if f.Source.Packaging == "zip" {
			code1 = id
		} else {
			data1 = id
		}
	}
	for id, f := range m2.Files {
		if f.Source.Packaging == "zip" {
			code2 = id
		} else {
			data2 = id
		}
	}
	if code1 == code2 || data1 != data2 {
		t.Errorf("the code assets are %s and %s, and the data assets %s and %s; want the code to change and the data not", code1, code2, data1, data2)
	}
	var template map[string]any
	read(second, "stack.template.json", &template)
	b, _ := json.Marshal(template)
	if !strings.Contains(string(b), code2+".zip") {
		t.Errorf("the template doesn't name the code's object: %s", b)
	}
	var assembly struct {
		Artifacts map[string]struct {
			Type         string
			Dependencies []string
		}
	}
	read(first, "manifest.json", &assembly)
	if a := assembly.Artifacts["stack"]; a.Type != "aws:cloudformation:stack" || len(a.Dependencies) != 1 || a.Dependencies[0] != "stack.assets" {
		t.Errorf("stack artifact = %+v", a)
	}
	info, err := os.Stat(filepath.Join(first, "asset.code", "run.sh"))
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("run.sh = %v, %v, want it executable", info, err)
	}
}

func TestWritePublishAssetsAssembly(t *testing.T) {
	work := t.TempDir()
	first, err := writePublishAssetsAssembly(work, "first", "run", "first")
	if err != nil {
		t.Fatal(err)
	}
	second, err := writePublishAssetsAssembly(work, "second", "run", "second")
	if err != nil {
		t.Fatal(err)
	}
	read := func(dir, file string, v any) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, v, json.MatchCaseInsensitiveNames(true)); err != nil {
			t.Fatal(err)
		}
	}
	type manifest struct {
		Files map[string]struct {
			Source struct {
				Path string
			}
		}
	}
	ids := func(dir, stack string) []string {
		var m manifest
		read(dir, stack+".assets.json", &m)
		var out []string
		for id, f := range m.Files {
			if _, err := os.Stat(filepath.Join(dir, f.Source.Path)); err != nil {
				t.Errorf("%s's asset %s: %v", stack, id, err)
			}
			out = append(out, id)
		}
		return out
	}
	a1, a2 := ids(first, "walle-publish-assets-a"), ids(second, "walle-publish-assets-a")
	b1, b2 := ids(first, "walle-publish-assets-b"), ids(second, "walle-publish-assets-b")
	if len(a1) != 1 || len(b1) != 1 || len(a2) != 1 || len(b2) != 1 || a1[0] != a2[0] || b1[0] == b2[0] || a1[0] == b1[0] {
		t.Errorf("assets a %q and %q, b %q and %q; want one each, a's unchanged and b's changed", a1, a2, b1, b2)
	}
	var assembly struct {
		Artifacts map[string]struct {
			Type         string
			Dependencies []string
		}
	}
	read(first, "manifest.json", &assembly)
	for _, id := range []string{"walle-publish-assets-a", "walle-publish-assets-b"} {
		if a := assembly.Artifacts[id]; a.Type != "aws:cloudformation:stack" || len(a.Dependencies) != 1 || a.Dependencies[0] != id+".assets" {
			t.Errorf("stack artifact %s = %+v", id, a)
		}
	}
}

func TestSameZipEntries(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, entries ...[2]string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		w := zip.NewWriter(f)
		for _, e := range entries {
			h := &zip.FileHeader{Name: e[0], Method: zip.Deflate}
			mode := os.FileMode(0o644)
			if strings.HasSuffix(e[0], ".sh") {
				mode = 0o755
			}
			h.SetMode(mode)
			fw, err := w.CreateHeader(h)
			if err != nil {
				t.Fatal(err)
			}
			fw.Write([]byte(e[1]))
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		f.Close()
		return p
	}
	a := write("a.zip", [2]string{"index.py", "x"}, [2]string{"run.sh", "y"})
	b := write("b.zip", [2]string{"run.sh", "y"}, [2]string{"index.py", "x"})
	if err := sameZipEntries(a, b); err != nil {
		t.Errorf("entries in another order: %v", err)
	}
	c := write("c.zip", [2]string{"index.py", "changed"}, [2]string{"run.sh", "y"})
	if err := sameZipEntries(a, c); err == nil || !strings.Contains(err.Error(), "index.py") {
		t.Errorf("different content: %v", err)
	}
	d := write("d.zip", [2]string{"index.py", "x"})
	if err := sameZipEntries(a, d); err == nil || !strings.Contains(err.Error(), "run.sh: in the toolkit's true, in the CLI's false") {
		t.Errorf("missing entry: %v", err)
	}
}
