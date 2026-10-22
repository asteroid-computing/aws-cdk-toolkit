// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"io"
	"strings"
)

// snapshot is what the report reads of one source tarball of upstream: every regular file's hash, and the contents of the files it compares or diffs.
type snapshot struct {
	hashes map[string][sha256.Size]byte
	files  map[string][]byte
}

// readSnapshot reads a gzipped source tarball of upstream, shaped as GitHub serves it, with the whole tree in one top-level directory.
func readSnapshot(r io.Reader) (*snapshot, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	s := &snapshot{hashes: map[string][sha256.Size]byte{}, files: map[string][]byte{}}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return s, nil
		}
		if err != nil {
			return nil, err
		}
		_, name, ok := strings.Cut(hdr.Name, "/")
		if !ok || hdr.Typeflag != tar.TypeReg {
			continue
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			return nil, err
		}
		s.hashes[name] = sha256.Sum256(b)
		if keepContent(name) {
			s.files[name] = b
		}
	}
}
