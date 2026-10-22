// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/licence"
)

// licenceFiles are the files every module root holds, identical to the repository root's, because a module's zip holds only its own directory (L.6-D6).
var licenceFiles = []string{"LICENSE", "NOTICE"}

// headersCmd adds the licence header to Go files that lack it (L.6-D3).
type headersCmd struct {
	Derived bool     `help:"Add the derivation line too, to files that port upstream code; a file that already has the header gets the line added."`
	Paths   []string `arg:"" optional:"" help:"Go files to add the header to, relative to the repository root; every Go file in the repository when none are given."`
}

func (c *headersCmd) Run(r *repo) error {
	paths := c.Paths
	if len(paths) == 0 {
		if c.Derived {
			return errors.New("--derived needs the files that port upstream code, which only a reader can tell")
		}
		var err error
		if paths, _, err = walkGo(r.root); err != nil {
			return err
		}
	}
	n := 0
	for _, p := range paths {
		path := filepath.Join(r.root, filepath.FromSlash(p))
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out, changed, err := licence.Add(src, filepath.ToSlash(filepath.Clean(p)), c.Derived)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		if !changed {
			continue
		}
		if err := os.WriteFile(path, out, 0o644); err != nil {
			return err
		}
		n++
	}
	fmt.Fprintf(os.Stderr, "walle: added the licence header to %d of %d files\n", n, len(paths))
	return nil
}

// licenceCheck fails if a Go file in the repository lacks the licence header, or a module root lacks a LICENSE or NOTICE identical to the repository root's (L.6-D3, L.6-D6).
func licenceCheck(r *repo) error {
	fmt.Fprintln(os.Stderr, "==> repository: licence")
	files, modules, err := walkGo(r.root)
	if err != nil {
		return err
	}
	var bad []string
	for _, f := range files {
		src, err := os.ReadFile(filepath.Join(r.root, filepath.FromSlash(f)))
		if err != nil {
			return err
		}
		if err := licence.Check(src, f); err != nil {
			bad = append(bad, f+": "+err.Error())
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("these files lack the licence header; run ./walle headers, with --derived for a file that ports upstream code:\n%s", strings.Join(bad, "\n"))
	}
	for _, name := range licenceFiles {
		want, err := os.ReadFile(filepath.Join(r.root, name))
		if err != nil {
			return err
		}
		for _, m := range modules {
			got, err := os.ReadFile(filepath.Join(r.root, filepath.FromSlash(m), name))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			if !bytes.Equal(got, want) {
				bad = append(bad, m+"/"+name)
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("every module root holds a copy of the repository root's LICENSE and NOTICE; these are missing or differ:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

// walkGo returns the Go files under root, and the directories below it that hold a go.mod, both relative to root, with forward slashes, in lexical order.
// It skips what the go command skips: directories whose names start with "." or "_", and testdata.
// The dot rule also keeps it out of .git, and out of the worktrees an agent keeps under .claude.
func walkGo(root string) (files, modules []string, err error) {
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		name := d.Name()
		switch {
		case d.IsDir():
			if rel != "." && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata") {
				return filepath.SkipDir
			}
		case name == "go.mod" && rel != "go.mod":
			modules = append(modules, filepath.ToSlash(filepath.Dir(rel)))
		case strings.HasSuffix(name, ".go") && d.Type().IsRegular():
			files = append(files, rel)
		}
		return nil
	})
	return files, modules, err
}
