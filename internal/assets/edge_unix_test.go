//go:build unix

package assets

import (
	"path/filepath"
	"slices"
	"syscall"
	"testing"
)

// Only regular files are zipped, as fast-glob's onlyFiles lists them.
func TestZipSkipsSpecialFiles(t *testing.T) {
	dir := tree(t, map[string]string{"a.txt": "a"})
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644); err != nil {
		t.Skip(err)
	}
	if _, files := zipOf(t, dir); !slices.Equal(names(files), []string{"a.txt"}) {
		t.Errorf("entries = %q, want the named pipe left out", names(files))
	}
}
