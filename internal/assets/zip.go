// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package assets

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"time"
)

// dosEpoch is 1980-01-01 as a DOS date, the date every entry gets, as upstream's zip gives every entry 1980-01-01 00:00 in local time, which is the same DOS date and time on every machine.
const dosEpoch = 1<<5 | 1

// zipOptions are the options for [zipDirectory].
type zipOptions struct {
	// debug receives the errors of renames that are retried.
	debug func(string) error

	// rejectExternalSymlinks fails the zip when a symbolic link leads outside the directory.
	rejectExternalSymlinks bool
}

// zipDirectory zips the files under dir into out, deterministically, as upstream's zipDirectory does (H.2-D3): written to a temporary file beside out, then renamed into place, so that an interrupted zip never leaves a partial out.
//
// Each regular file is an entry, symbolic links followed, with its name relative to dir, its mode from os.Stat of the file, deflated, and dated 1980-01-01 00:00 with no extended timestamp; directories have no entries, so an empty directory gives the 22-byte empty zip.
// The bytes are the same on every run and machine, but not those of the CDK CLI's zips, whose deflate is zlib's; their entries are the same.
//
// ctx is checked before each file (G.10).
// A zip that fails, whatever the reason, removes its temporary file, which fixes an upstream defect (H.2-D3, #63): upstream's leaves it beside the target, where only cancellation removed it here.
func zipDirectory(ctx context.Context, dir, out string, opts zipOptions) error {
	tmp := out + "." + strconv.FormatUint(rand.Uint64(), 36) + "._tmp"
	err := writeZip(ctx, dir, tmp, opts.rejectExternalSymlinks)
	if err == nil {
		err = moveIntoPlace(ctx, tmp, out, opts.debug)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// ZipDirectory zips dir into out as a directory asset is zipped, for tools such as `./walle compare assets` that compare the toolkit's zips with the CLI's.
func ZipDirectory(ctx context.Context, dir, out string) error {
	return zipDirectory(ctx, dir, out, zipOptions{debug: func(string) error { return nil }})
}

// writeZip writes the zip of dir's files to file, failing, when rejectExternalSymlinks is set, if a symbolic link leads outside dir.
func writeZip(ctx context.Context, dir, file string, rejectExternalSymlinks bool) error {
	names, err := zipEntries(dir)
	if err != nil {
		return err
	}
	var realDir string
	if rejectExternalSymlinks && len(names) > 0 {
		if realDir, err = followLinks(dir); err != nil {
			return err
		}
	}
	f, err := os.Create(file)
	if err != nil {
		return err
	}
	defer f.Close()
	w := zip.NewWriter(f)
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		full := filepath.Join(dir, filepath.FromSlash(name))
		if rejectExternalSymlinks {
			// Names are always under dir, even those reached through a link, so real paths are compared.
			target, err := followLinks(full)
			if err != nil {
				return err
			}
			if rel, err := filepath.Rel(realDir, target); err != nil || !filepath.IsLocal(rel) {
				return fmt.Errorf("symlink in asset directory %s points outside it: %s resolves to %s", dir, name, target)
			}
		}
		if err := addFile(w, full, name); err != nil {
			return err
		}
	}
	if err := w.Close(); err != nil {
		return err
	}
	return f.Close()
}

// followLinks returns the absolute path that p leads to, with every symbolic link followed.
func followLinks(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// addFile adds the file at full to w as name.
func addFile(w *zip.Writer, full, name string) error {
	info, err := os.Stat(full)
	if err != nil {
		return err
	}
	// Setting Modified instead would add an extended-timestamp field, which the CLI's zips don't have.
	//lint:ignore SA1019 the DOS date and time are the only way to date an entry without the extended-timestamp field (H.2-D3).
	h := &zip.FileHeader{Name: name, Method: zip.Deflate, ModifiedDate: dosEpoch}
	h.SetMode(info.Mode())
	dst, err := w.CreateHeader(h)
	if err != nil {
		return err
	}
	src, err := os.Open(full)
	if err != nil {
		return err
	}
	defer src.Close()
	_, err = io.Copy(dst, src)
	return err
}

// zipEntries returns the names of the files under dir, relative to it and with forward slashes, sorted by name, byte by byte, the entries of upstream's fast-glob for globSync("**", {dot, onlyFiles, followSymbolicLinks}).
// Dotfiles are included, and symbolic links are followed; a link that can't be followed, such as a broken one, is left out, as fast-glob, which doesn't throw on broken links, leaves it out, unless it makes a cycle.
// A directory that doesn't exist is read as empty, as fast-glob suppresses ENOENT.
//
// The entries are sorted, and a symbolic-link cycle fails, naming the link, which departs from upstream (H.2-D3, #63): upstream's zip takes fast-glob's order, as read from @nodelib/fs.walk's synchronous reader and libuv's scandir, directory by directory, breadth first, so that a/z comes after b, though its comment says the order is sorted; and it follows a cycle as deep as the system resolves links, zipping the files again at every level, and leaves out the link it then can't follow.
// A link makes a cycle when it leads to a directory that holds it, or to a chain of links the system refuses to resolve.
func zipEntries(dir string) ([]string, error) {
	type queued struct {
		path, rel string
		ancestors []fs.FileInfo // the directory and those that hold it, up to dir
	}
	root, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	queue := []queued{{dir, "", []fs.FileInfo{root}}}
	for len(queue) > 0 {
		d := queue[0]
		queue = queue[1:]
		entries, err := os.ReadDir(d.path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			full := filepath.Join(d.path, e.Name())
			rel := path.Join(d.rel, e.Name())
			mode := e.Type()
			var info fs.FileInfo
			if mode&fs.ModeSymlink != 0 {
				info, err = os.Stat(full)
				if errors.Is(err, syscall.ELOOP) {
					return nil, fmt.Errorf("symbolic link %s makes a cycle: %w", full, err)
				}
				if err != nil {
					continue
				}
				if info.IsDir() && slices.ContainsFunc(d.ancestors, func(a fs.FileInfo) bool { return os.SameFile(a, info) }) {
					return nil, fmt.Errorf("symbolic link %s makes a cycle: it leads to a directory that holds it", full)
				}
				mode = info.Mode().Type()
			}
			switch {
			case mode.IsRegular():
				names = append(names, rel)
			case mode.IsDir():
				if info == nil {
					if info, err = e.Info(); err != nil {
						return nil, err
					}
				}
				queue = append(queue, queued{full, rel, append(slices.Clip(d.ancestors), info)})
			}
		}
	}
	slices.Sort(names)
	return names, nil
}

// rename is os.Rename, which tests replace.
var rename = os.Rename

// moveIntoPlace renames src to dst, retrying up to 5 times on EPERM, which an antivirus scanner holding the file open gives on Windows, after a random wait of up to 100 ms, doubling each time, as upstream's moveIntoPlace does.
func moveIntoPlace(ctx context.Context, src, dst string, debug func(string) error) error {
	delay := 100 * time.Millisecond
	for attempts := 5; ; attempts-- {
		err := rename(src, dst)
		if err == nil {
			return nil
		}
		if !isEPERM(err) || attempts <= 0 {
			return err
		}
		if err := debug(err.Error()); err != nil {
			return err
		}
		select {
		case <-time.After(rand.N(delay)):
		case <-ctx.Done():
			return ctx.Err()
		}
		delay *= 2
	}
}
