// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

// Package watch observes a directory tree for the toolkit's watch actions, as chokidar and picomatch do for upstream's.
//
// [Matcher] decides which files and directories are observed, by include and exclude globs in picomatch's syntax, and [Watcher] reports what is under the tree at the start, then each change, as chokidar's events, coalesced as chokidar coalesces them.
// The Watcher uses the operating system's notifications through fsnotify, which doesn't recurse, so it walks the tree and watches each directory the matcher keeps itself.
//
// The matcher is checked against upstream's matcher on picomatch 4.0.7, through the golden file testdata/picomatch/oracle.mjs writes.
package watch
