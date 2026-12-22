// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package assets

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The tests of upstream's zip.test.ts and archive.test.ts, and of H.2-D3's rules and fixes.

var update = flag.Bool("update", false, "rewrite the golden zip")

// tree writes files, by slash-separated name, into a new directory, with the mode 0644, or 0755 for a name ending in .sh or named bootstrap, and returns the directory.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0o644)
		if strings.HasSuffix(name, ".sh") || filepath.Base(name) == "bootstrap" {
			mode = 0o755
		}
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		// WriteFile's mode is subject to the umask.
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need privileges on Windows")
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func noDebug(string) error { return nil }

// zipOf zips dir and returns the zip's bytes and entries.
func zipOf(t *testing.T, dir string) ([]byte, []*zip.File) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "out.zip")
	if err := zipDirectory(t.Context(), dir, out, zipOptions{debug: noDebug}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	r, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	return b, r.File
}

func names(files []*zip.File) []string {
	var out []string
	for _, f := range files {
		out = append(out, f.Name)
	}
	return out
}

func content(t *testing.T, f *zip.File) string {
	t.Helper()
	r, err := f.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestZipContentModeAndDates(t *testing.T) {
	dir := tree(t, map[string]string{"file1.txt": "content1", "sub/file2.txt": "content2", "run.sh": "#!/bin/sh\necho hi"})
	_, files := zipOf(t, dir)
	want := map[string]string{"file1.txt": "content1", "run.sh": "#!/bin/sh\necho hi", "sub/file2.txt": "content2"}
	if len(files) != len(want) {
		t.Fatalf("entries = %q", names(files))
	}
	for _, f := range files {
		if got := content(t, f); got != want[f.Name] {
			t.Errorf("%s = %q, want %q", f.Name, got, want[f.Name])
		}
		if f.ModifiedDate != dosEpoch || f.ModifiedTime != 0 {
			t.Errorf("%s is dated %#x %#x, want 1980-01-01 00:00", f.Name, f.ModifiedDate, f.ModifiedTime)
		}
		if len(f.Extra) != 0 {
			t.Errorf("%s has extra fields %x, want none, so no extended timestamp", f.Name, f.Extra)
		}
		if f.Method != zip.Deflate {
			t.Errorf("%s is stored with method %d, want deflate", f.Name, f.Method)
		}
		wantMode := os.FileMode(0o644)
		if f.Name == "run.sh" {
			wantMode = 0o755
		}
		if runtime.GOOS != "windows" && f.Mode() != wantMode {
			t.Errorf("%s has mode %v, want %v", f.Name, f.Mode(), wantMode)
		}
		if f.ExternalAttrs>>16&0o170000 != 0o100000 {
			t.Errorf("%s has external attributes %#x, want a regular file's type bits, as yazl writes stat.mode", f.Name, f.ExternalAttrs)
		}
	}
}

func TestZipDeterministic(t *testing.T) {
	dir := tree(t, map[string]string{"a.txt": "a", "b/c.txt": "c"})
	first, _ := zipOf(t, dir)
	if err := os.Chtimes(filepath.Join(dir, "a.txt"), aLongTimeAgo, aLongTimeAgo); err != nil {
		t.Fatal(err)
	}
	second, _ := zipOf(t, dir)
	if !bytes.Equal(first, second) {
		t.Error("zipping the same content twice gave different bytes")
	}
}

func TestZipFollowsSymlinks(t *testing.T) {
	outside := tree(t, map[string]string{"target.txt": "target-content", "linked/two.txt": "two"})
	dir := tree(t, map[string]string{"data/one.txt": "one"})
	symlink(t, filepath.Join(outside, "target.txt"), filepath.Join(dir, "data", "link.txt"))
	symlink(t, filepath.Join(outside, "linked"), filepath.Join(dir, "data", "linked"))
	_, files := zipOf(t, filepath.Join(dir, "data"))
	if got, want := names(files), []string{"link.txt", "linked/two.txt", "one.txt"}; !slices.Equal(got, want) {
		t.Fatalf("entries = %q, want %q", got, want)
	}
	if got := content(t, files[0]); got != "target-content" {
		t.Errorf("link.txt = %q, want the target's content", got)
	}
}

// zipRejecting zips dir, rejecting external symbolic links, and returns the entries' names, or the error.
func zipRejecting(t *testing.T, dir string) ([]string, error) {
	t.Helper()
	outDir := t.TempDir()
	out := filepath.Join(outDir, "out.zip")
	if err := zipDirectory(t.Context(), dir, out, zipOptions{debug: noDebug, rejectExternalSymlinks: true}); err != nil {
		left, rerr := os.ReadDir(outDir)
		if rerr != nil || len(left) != 0 {
			t.Errorf("files left = %v, %v, want none", left, rerr)
		}
		return nil, err
	}
	r, err := zip.OpenReader(out)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	return names(r.File), nil
}

func TestZipRejectExternalSymlinksAcceptsInternal(t *testing.T) {
	dir := tree(t, map[string]string{"dir/inner.txt": "inner-content", "..dotted": "x"})
	symlink(t, "dir", filepath.Join(dir, "dirlink"))
	symlink(t, "dir/inner.txt", filepath.Join(dir, "filelink"))
	symlink(t, filepath.Join(dir, "dir"), filepath.Join(dir, "absolute"))
	want := []string{"..dotted", "absolute/inner.txt", "dir/inner.txt", "dirlink/inner.txt", "filelink"}
	links := t.TempDir()
	symlink(t, filepath.Dir(dir), filepath.Join(links, "parentlink"))
	symlink(t, filepath.Join(links, "parentlink", filepath.Base(dir)), filepath.Join(links, "assetlink"))
	for _, d := range []string{dir, filepath.Join(links, "parentlink", filepath.Base(dir)), filepath.Join(links, "assetlink")} {
		if got, err := zipRejecting(t, d); err != nil || !slices.Equal(got, want) {
			t.Errorf("entries of %s = %q, %v, want %q", d, got, err, want)
		}
	}
	t.Chdir(dir)
	if got, err := zipRejecting(t, "."); err != nil || !slices.Equal(got, want) {
		t.Errorf("entries of a relative directory = %q, %v, want %q", got, err, want)
	}
}

func TestZipRejectExternalSymlinks(t *testing.T) {
	for _, tc := range []struct{ target, file string }{{"outside.txt", "link"}, {"outside-dir", "link/f.txt"}} {
		t.Run(tc.target, func(t *testing.T) {
			root := tree(t, map[string]string{"src/a.txt": "a", "outside-dir/f.txt": "x", "outside.txt": "x"})
			dir := filepath.Join(root, "src")
			symlink(t, "../"+tc.target, filepath.Join(dir, "link"))
			_, err := zipRejecting(t, dir)
			if want := "symlink in asset directory " + dir + " points outside it: " + tc.file + " resolves to "; err == nil || !strings.HasPrefix(err.Error(), want) {
				t.Errorf("error = %v, want %q and the target", err, want)
			}
		})
	}
}

func TestZipSkipsBrokenSymlinks(t *testing.T) {
	dir := tree(t, map[string]string{"a.txt": "a"})
	symlink(t, filepath.Join(dir, "missing"), filepath.Join(dir, "broken"))
	if _, files := zipOf(t, dir); !slices.Equal(names(files), []string{"a.txt"}) {
		t.Errorf("entries = %q, want the broken link left out", names(files))
	}
}

// TestZipOrder pins H.2-D3's fix: the entries are sorted by name, byte by byte, where upstream's are in fast-glob's order, breadth first, each directory's entries in byte order: ".dot", "Z", "b", "c", "a/z", "a/b/y".
func TestZipOrder(t *testing.T) {
	dir := tree(t, map[string]string{"b": "b", "a/z": "z", "c": "c", "a/b/y": "y", "Z": "Z", ".dot": "dot"})
	_, files := zipOf(t, dir)
	if got, want := names(files), []string{".dot", "Z", "a/b/y", "a/z", "b", "c"}; !slices.Equal(got, want) {
		t.Errorf("entries = %q, want %q, sorted (H.2-D3)", got, want)
	}
}

// TestZipSymlinkCycle pins H.2-D3's fix: a symbolic link that makes a cycle fails the zip, naming the link, and leaves no temporary file, where upstream follows the cycle until the system refuses to resolve the path, zipping a.txt, loop/a.txt, loop/loop/a.txt and so on, then leaves the link out.
func TestZipSymlinkCycle(t *testing.T) {
	for name, link := range map[string]func(t *testing.T, dir string){
		"a link to the directory that holds it": func(t *testing.T, dir string) {
			symlink(t, ".", filepath.Join(dir, "sub", "loop"))
		},
		"a link to a directory further up": func(t *testing.T, dir string) {
			symlink(t, "..", filepath.Join(dir, "sub", "loop"))
		},
		"a chain of links that never ends": func(t *testing.T, dir string) {
			symlink(t, "loop2", filepath.Join(dir, "sub", "loop"))
			symlink(t, "loop", filepath.Join(dir, "sub", "loop2"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := tree(t, map[string]string{"a.txt": "a", "sub/b.txt": "b"})
			link(t, dir)
			outDir := t.TempDir()
			err := zipDirectory(t.Context(), dir, filepath.Join(outDir, "out.zip"), zipOptions{debug: noDebug})
			if err == nil || !strings.HasPrefix(err.Error(), "symbolic link "+filepath.Join(dir, "sub", "loop")+" makes a cycle") {
				t.Errorf("error = %v, want the cycle, naming the link", err)
			}
			if left := tmpFiles(t, outDir); len(left) != 0 {
				t.Errorf("files left = %q, want none", left)
			}
		})
	}
}

// A link to a directory beside it, not one that holds it, is no cycle, and is zipped under each name, as upstream's is.
func TestZipSymlinkToSibling(t *testing.T) {
	dir := tree(t, map[string]string{"a/x.txt": "x"})
	symlink(t, "a", filepath.Join(dir, "b"))
	if _, files := zipOf(t, dir); !slices.Equal(names(files), []string{"a/x.txt", "b/x.txt"}) {
		t.Errorf("entries = %q, want a/x.txt and b/x.txt", names(files))
	}
}

func TestZipEmptyDirectory(t *testing.T) {
	for name, dir := range map[string]string{"empty": t.TempDir(), "missing": filepath.Join(t.TempDir(), "missing")} {
		b, files := zipOf(t, dir)
		if len(b) != emptyZipSize || len(files) != 0 {
			t.Errorf("%s directory: zip of %d bytes with %d entries, want the %d-byte empty zip", name, len(b), len(files), emptyZipSize)
		}
	}
}

func TestZipNotADirectory(t *testing.T) {
	dir := tree(t, map[string]string{"file": "x"})
	out := filepath.Join(t.TempDir(), "out.zip")
	if err := zipDirectory(t.Context(), filepath.Join(dir, "file"), out, zipOptions{debug: noDebug}); err == nil {
		t.Error("zipping a file succeeded")
	}
}

func TestZipRetriesEPERM(t *testing.T) {
	dir := tree(t, map[string]string{"a.txt": "a"})
	out := filepath.Join(t.TempDir(), "out.zip")
	calls := 0
	withRename(t, func(from, to string) error {
		calls++
		if calls == 1 {
			return &os.LinkError{Op: "rename", Old: from, New: to, Err: eperm()}
		}
		return os.Rename(from, to)
	})
	var events []string
	if err := zipDirectory(t.Context(), dir, out, zipOptions{debug: func(m string) error { events = append(events, m); return nil }}); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || !strings.Contains(events[0], "rename") {
		t.Errorf("events = %q, want the first rename's error", events)
	}
	if _, err := os.Stat(out); err != nil {
		t.Error(err)
	}
}

func TestZipGivesUpOnEPERM(t *testing.T) {
	dir := tree(t, map[string]string{"a.txt": "a"})
	out := filepath.Join(t.TempDir(), "out.zip")
	calls := 0
	withRename(t, func(from, to string) error {
		calls++
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: eperm()}
	})
	if err := zipDirectory(t.Context(), dir, out, zipOptions{debug: noDebug}); !isEPERM(err) {
		t.Errorf("error = %v, want EPERM", err)
	}
	if calls != 6 {
		t.Errorf("%d renames, want 6, the first and 5 retries, as upstream's", calls)
	}
}

func TestZipDebugFailureStops(t *testing.T) {
	dir := tree(t, map[string]string{"a.txt": "a"})
	withRename(t, func(from, to string) error { return &os.LinkError{Op: "rename", Old: from, New: to, Err: eperm()} })
	hostErr := errors.New("host is gone")
	if err := zipDirectory(t.Context(), dir, filepath.Join(t.TempDir(), "out.zip"), zipOptions{debug: func(string) error { return hostErr }}); err != hostErr {
		t.Errorf("error = %v, want the host's", err)
	}
}

// TestZipRemovesTempOnFailure pins H.2-D3's fix: a zip that fails for any reason removes its temporary file, where upstream's leaves it beside the target unless the failure is a cancellation.
func TestZipRemovesTempOnFailure(t *testing.T) {
	dir := tree(t, map[string]string{"a.txt": "a"})
	outDir := t.TempDir()
	diskFull := errors.New("disk full")
	withRename(t, func(string, string) error { return diskFull })
	if err := zipDirectory(t.Context(), dir, filepath.Join(outDir, "out.zip"), zipOptions{debug: noDebug}); err != diskFull {
		t.Errorf("error = %v, want the rename's", err)
	}
	if left := tmpFiles(t, outDir); len(left) != 0 {
		t.Errorf("files left = %q, want none, where upstream leaves the temporary file (H.2-D3)", left)
	}
}

func TestZipCancelledRemovesTemp(t *testing.T) {
	dir := tree(t, map[string]string{"a.txt": "a"})
	outDir := t.TempDir()
	err := zipDirectory(cancelled(t), dir, filepath.Join(outDir, "out.zip"), zipOptions{debug: noDebug})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want the cancellation", err)
	}
	if left := tmpFiles(t, outDir); len(left) != 0 {
		t.Errorf("files left = %q, want none", left)
	}
}

func TestZipCancelledWhileRetryingRemovesTemp(t *testing.T) {
	dir := tree(t, map[string]string{"a.txt": "a"})
	outDir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	withRename(t, func(from, to string) error {
		cancel()
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: eperm()}
	})
	if err := zipDirectory(ctx, dir, filepath.Join(outDir, "out.zip"), zipOptions{debug: noDebug}); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want the cancellation", err)
	}
	if left := tmpFiles(t, outDir); len(left) != 0 {
		t.Errorf("files left = %q, want none", left)
	}
}

// TestZipGolden pins the zip's bytes, so that a change to them, which would change what the toolkit uploads for an asset, is seen; run with -update to rewrite it.
func TestZipGolden(t *testing.T) {
	dir := tree(t, map[string]string{"bootstrap": "#!/bin/sh\nexec ./handler\n", ".hidden": "dotfile", "nested/deeper/file.txt": "nested", "naïve.txt": "non-ASCII name"})
	symlink(t, filepath.Join("nested", "deeper", "file.txt"), filepath.Join(dir, "link.txt"))
	got, files := zipOf(t, dir)
	if want := []string{".hidden", "bootstrap", "link.txt", "naïve.txt", "nested/deeper/file.txt"}; !slices.Equal(names(files), want) {
		t.Errorf("entries = %q, want %q", names(files), want)
	}
	golden := filepath.Join("testdata", "golden.zip")
	if *update {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("the zip differs from %s; if the change is intended, run go test -run TestZipGolden -update", golden)
	}
}

func withRename(t *testing.T, f func(from, to string) error) {
	t.Helper()
	old := rename
	t.Cleanup(func() { rename = old })
	rename = f
}

// eperm returns the error isEPERM reports.
func eperm() error {
	if runtime.GOOS == "windows" {
		return syscall.Errno(5) // ERROR_ACCESS_DENIED
	}
	return syscall.EPERM
}

func tmpFiles(t *testing.T, dir string) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(dir, "*._tmp"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// aLongTimeAgo is a modification time other than the files' own.
var aLongTimeAgo = time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
