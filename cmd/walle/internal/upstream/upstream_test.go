// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package upstream

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// entry is one member of a test tarball; a name ending in "/" is a directory.
type entry struct {
	name     string
	body     string
	typeflag byte
}

// tarball builds a gzipped tarball shaped like GitHub's: every entry under one top-level directory.
func tarball(t *testing.T, entries ...entry) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		hdr := &tar.Header{Name: "aws-cdk-cli-" + Commit + "/" + e.name, Mode: 0o644, Typeflag: e.typeflag}
		switch {
		case e.typeflag == tar.TypeSymlink:
			hdr.Linkname = "elsewhere"
		case strings.HasSuffix(e.name, "/"):
			hdr.Typeflag, hdr.Mode = tar.TypeDir, 0o755
		default:
			hdr.Typeflag, hdr.Size = tar.TypeReg, int64(len(e.body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf
}

func openRoot(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root, dir
}

func TestExtract(t *testing.T) {
	const f = fixturesDir + "/"
	buf := tarball(t,
		entry{name: f},
		entry{name: f + "two-stacks/"},
		entry{name: f + "two-stacks/cdk.out/"},
		entry{name: f + "two-stacks/cdk.out/manifest.json", body: `{"version":"53.0.0"}`},
		entry{name: f + "two-stacks/cdk.out/asset.abc/index.js", body: "exports.handler = 1"},
		entry{name: f + "two-stacks/index.ts", body: "new App()"},
		entry{name: f + "cloud-assembly-trees/v1/tree.json", body: `{"tree":{}}`},
		entry{name: f + "nested-stack-templates/one.template.json", body: `{}`},
		entry{name: "packages/@aws-cdk/toolkit-lib/lib/index.ts", body: "export {}"},
		entry{name: "packages/@aws-cdk/cloud-assembly-api/test/fixtures/depends/manifest.json", body: `{"version":"0.0.0"}`},
		entry{name: "packages/@aws-cdk/cloud-assembly-api/test/cloud-assembly.test.ts", body: "test()"},
		entry{name: "packages/@aws-cdk/cloud-assembly-schema/test/fixtures/high-version/manifest.json", body: `{"version":"99.99.99"}`},
	)
	root, dir := openRoot(t)

	n, err := Extract(buf, root)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}

	want := map[string]string{
		"two-stacks/cdk.out/manifest.json":                 `{"version":"53.0.0"}`,
		"two-stacks/cdk.out/asset.abc/index.js":            "exports.handler = 1",
		"cloud-assembly-trees/v1/tree.json":                `{"tree":{}}`,
		"nested-stack-templates/one.template.json":         `{}`,
		"cloud-assembly-api/depends/manifest.json":         `{"version":"0.0.0"}`,
		"cloud-assembly-schema/high-version/manifest.json": `{"version":"99.99.99"}`,
	}
	if n != len(want) {
		t.Errorf("Extract wrote %d files, want %d", n, len(want))
	}
	for name, body := range want {
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil {
			t.Errorf("reading %s: %v", name, err)
			continue
		}
		if string(got) != body {
			t.Errorf("%s = %q, want %q", name, got, body)
		}
	}
	for _, name := range []string{"two-stacks/index.ts", "lib", "cloud-assembly-api/cloud-assembly.test.ts"} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(name))); !os.IsNotExist(err) {
			t.Errorf("%s: extracted, want it left out (stat error %v)", name, err)
		}
	}
}

func TestBaseline(t *testing.T) {
	got := Baseline()
	for _, want := range []string{"https://github.com/" + Repository + "/tree/" + Commit, Commit[:7], "`@aws-cdk/toolkit-lib` " + ToolkitLibVersion} {
		if !strings.Contains(got, want) {
			t.Errorf("Baseline() = %q, want it to contain %q", got, want)
		}
	}
	if strings.Contains(got, "\n") {
		t.Errorf("Baseline() = %q, want one line", got)
	}
}

func TestReadFile(t *testing.T) {
	const name = "packages/@aws-cdk/toolkit-lib/lib/api/io/private/messages.ts"
	tb := func() *bytes.Buffer {
		return tarball(t,
			entry{name: "packages/"},
			entry{name: "README.md", body: "readme"},
			entry{name: name, body: "export const IO = {};"},
		)
	}

	got, err := ReadFile(tb(), name)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "export const IO = {};" {
		t.Errorf("ReadFile = %q, want the file's contents", got)
	}

	if _, err := ReadFile(tb(), "packages/missing.ts"); err == nil || !strings.Contains(err.Error(), "no file packages/missing.ts") {
		t.Errorf("ReadFile of a missing file: error = %v, want one naming the file", err)
	}

	files, err := ReadFiles(tb(), name, "README.md")
	if err != nil {
		t.Fatalf("ReadFiles: %v", err)
	}
	if len(files) != 2 || string(files[name]) != "export const IO = {};" || string(files["README.md"]) != "readme" {
		t.Errorf("ReadFiles = %q, want both files' contents", files)
	}
	if _, err := ReadFiles(tb(), name, "packages/missing.ts"); err == nil || !strings.Contains(err.Error(), "no file packages/missing.ts") {
		t.Errorf("ReadFiles with a missing file: error = %v, want one naming the file", err)
	}
}

func TestExtractErrors(t *testing.T) {
	const f = fixturesDir + "/"
	tests := []struct {
		name    string
		entries []entry
		wantErr string
	}{
		{
			name:    "no fixtures",
			entries: []entry{{name: "README.md", body: "hi"}},
			wantErr: "no fixtures",
		},
		{
			name: "no JSON sets",
			entries: []entry{
				{name: f + "a/cdk.out/manifest.json", body: "{}"},
			},
			wantErr: "no fixtures",
		},
		{
			name: "no package sets",
			entries: []entry{
				{name: f + "a/cdk.out/manifest.json", body: "{}"},
				{name: f + "cloud-assembly-trees/t.json", body: "{}"},
			},
			wantErr: "no fixtures for cloud-assembly-api",
		},
		{
			name: "symlink in corpus",
			entries: []entry{
				{name: f + "a/cdk.out/link", typeflag: tar.TypeSymlink},
			},
			wantErr: "unsupported tar entry type",
		},
		{
			name: "escaping path",
			entries: []entry{
				{name: f + "a/cdk.out/../../../../../../../../escape", body: "x"},
			},
			wantErr: "not a local path",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, _ := openRoot(t)
			_, err := Extract(tarball(t, tt.entries...), root)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Extract error = %v, want one containing %q", err, tt.wantErr)
			}
		})
	}
}
