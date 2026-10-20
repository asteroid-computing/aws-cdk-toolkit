// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package lock is the single-writer, multiple-reader lock on a cloud assembly directory: a Go port of upstream's RWLock.
//
// It uses upstream's files, so this toolkit and the TypeScript CLI exclude each other on the same directory:
//
//   - synth.lock for the writer, holding its PID in decimal, with no newline;
//   - read.<pid>.<n>.lock for each reader, where n is a counter shared by every lock in the process.
//
// Each sits in the locked directory itself, and is written to a temporary file and renamed into place, so nobody reads half a PID.
// A lock whose process has gone is deleted when found, and does not count.
// A lock with this process's PID that this process did not create is also stale: an earlier process had the same PID, which happens a lot in containers.
// Contention fails at once, with a [cdkerr.Error] of Kind [cdkerr.KindLock]; nothing waits.
//
// It differs from upstream in four ways:
//
//   - A process that exists but may not be signalled, such as one owned by another user, is alive; upstream deletes its lock.
//   - [Lock.ToRead] releases the write lock, so a later [Lock.Release] of it cannot delete a synth.lock another process has taken since.
//   - [Read] never creates the directory; upstream's leaves an empty directory behind when given a wrong path.
//   - A PID that is not a positive integer makes the lock stale; upstream treats 0 and negative PIDs as alive, because they signal process groups.
//
// Like upstream's, it is not race-free: two writers that check at the same moment can both succeed.
// Creating synth.lock exclusively would only protect against other users of this package, because the TypeScript CLI renames over the file regardless.
package lock

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// writerFile is the name of the writer's lock file.
const writerFile = "synth.lock"

// readerPattern matches a reader's lock file name, capturing its PID, as upstream matches it.
var readerPattern = regexp.MustCompile(`^read\.([^.]+)\.[^.]+\.lock$`)

var (
	// owned holds the lock files this process has created and not yet released, by absolute path.
	owned   = map[string]bool{}
	ownedMu sync.Mutex

	// readCounter numbers reader lock files, so that two locks on the same directory never share a file.
	readCounter atomic.Int64

	// tmpCounter numbers the temporary files lock files are written through.
	tmpCounter atomic.Int64
)

// Lock is an acquired lock on a directory.
type Lock struct {
	file   string
	dir    string
	writer bool

	mu       sync.Mutex
	released bool
}

// Write takes the write lock on dir, creating dir if needed.
// It fails if another process holds a write or read lock on dir, with a [cdkerr.Error] of Kind [cdkerr.KindLock] and Code "ConcurrentWriteLock" or "ConcurrentReadLock".
func Write(dir string) (*Lock, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, ioError(dir, err)
	}
	if err := assertNoWriter(dir); err != nil {
		return nil, err
	}
	readers, err := currentReaders(dir)
	if err != nil {
		return nil, err
	}
	if len(readers) > 0 {
		pids := make([]string, len(readers))
		for i, pid := range readers {
			pids[i] = strconv.Itoa(pid)
		}
		return nil, &cdkerr.Error{Kind: cdkerr.KindLock, Code: "ConcurrentReadLock", Msg: fmt.Sprintf("other CLIs (PID=%s) are currently reading from %s; invoke the CLI in sequence, or synth into a different output directory", strings.Join(pids, ","), dir)}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, ioError(dir, err)
	}
	file := filepath.Join(dir, writerFile)
	if err := writeLockFile(file); err != nil {
		return nil, ioError(dir, err)
	}
	return &Lock{file: file, dir: dir, writer: true}, nil
}

// Read takes a read lock on dir, which must exist.
// It fails if another process holds the write lock on dir, with a [cdkerr.Error] of Kind [cdkerr.KindLock] and Code "ConcurrentWriteLock".
func Read(dir string) (*Lock, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, ioError(dir, err)
	}
	if err := assertNoWriter(dir); err != nil {
		return nil, err
	}
	return newReader(dir)
}

func newReader(dir string) (*Lock, error) {
	file := filepath.Join(dir, fmt.Sprintf("read.%d.%d.lock", os.Getpid(), readCounter.Add(1)))
	if err := writeLockFile(file); err != nil {
		return nil, ioError(dir, err)
	}
	return &Lock{file: file, dir: dir}, nil
}

// ToRead turns a write lock into a read lock on the same directory: it takes the read lock, then releases the write lock.
// Calling it on a read lock, or on a released lock, is an error.
func (l *Lock) ToRead() (*Lock, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.writer || l.released {
		return nil, errors.New("lock: ToRead needs a write lock that has not been released")
	}
	r, err := newReader(l.dir)
	if err != nil {
		return nil, err
	}
	l.released = true
	if err := deleteLockFile(l.file); err != nil {
		return r, ioError(l.dir, err)
	}
	return r, nil
}

// Release releases the lock.
// Releasing it again does nothing, so it never deletes a lock file another process has created since.
func (l *Lock) Release() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.released {
		return nil
	}
	l.released = true
	if err := deleteLockFile(l.file); err != nil {
		return ioError(l.dir, err)
	}
	return nil
}

// assertNoWriter fails if another process holds the write lock on dir.
func assertNoWriter(dir string) error {
	pid, err := currentWriter(dir)
	if err != nil {
		return err
	}
	if pid != 0 {
		return &cdkerr.Error{Kind: cdkerr.KindLock, Code: "ConcurrentWriteLock", Msg: fmt.Sprintf("another CLI (PID=%d) is currently synthing to %s; invoke the CLI in sequence, or synth into a different output directory", pid, dir)}
	}
	return nil
}

// currentWriter returns the PID of the process holding the write lock on dir, or 0 if there is none.
// A missing or empty synth.lock means no writer; a stale one is deleted.
func currentWriter(dir string) (int, error) {
	file := filepath.Join(dir, writerFile)
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && len(b) == 0) {
		return 0, nil
	}
	if err != nil {
		return 0, ioError(dir, err)
	}
	pid := parseInt(string(b))
	if stale(file, pid) {
		if err := deleteFile(file); err != nil {
			return 0, ioError(dir, err)
		}
		return 0, nil
	}
	return pid, nil
}

// currentReaders returns the PIDs of the processes holding read locks on dir; stale reader files are deleted.
func currentReaders(dir string) ([]int, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, ioError(dir, err)
	}
	var pids []int
	for _, e := range entries {
		m := readerPattern.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		pid := parseInt(m[1])
		file := filepath.Join(dir, e.Name())
		if stale(file, pid) {
			if err := deleteFile(file); err != nil {
				return nil, ioError(dir, err)
			}
			continue
		}
		pids = append(pids, pid)
	}
	return pids, nil
}

// parseInt reads a PID as JavaScript's parseInt reads one: leading whitespace, an optional sign, then as many decimal digits as there are.
// It returns 0 when there are none, which counts as stale.
func parseInt(s string) int {
	s = strings.TrimLeft(s, " \t\n\v\f\r")
	end := 0
	if end < len(s) && (s[end] == '+' || s[end] == '-') {
		end++
	}
	digits := end
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == digits {
		return 0
	}
	n, err := strconv.Atoi(s[:end])
	if err != nil {
		return 0 // out of range
	}
	return n
}

// stale reports whether a lock file with the given PID no longer belongs to a live process.
func stale(file string, pid int) bool {
	if pid <= 0 {
		return true
	}
	if pid == os.Getpid() {
		ownedMu.Lock()
		defer ownedMu.Unlock()
		return !owned[file]
	}
	return !processExists(pid)
}

// writeLockFile writes this process's PID to file, through a temporary file renamed into place, and records the file as owned.
func writeLockFile(file string) error {
	tmp := fmt.Sprintf("%s.%d_%d", file, os.Getpid(), tmpCounter.Add(1))
	if err := os.WriteFile(tmp, []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, file); err != nil {
		os.Remove(tmp)
		return err
	}
	ownedMu.Lock()
	owned[file] = true
	ownedMu.Unlock()
	return nil
}

// deleteLockFile forgets that this process owns file, and deletes it.
func deleteLockFile(file string) error {
	ownedMu.Lock()
	delete(owned, file)
	ownedMu.Unlock()
	return deleteFile(file)
}

// deleteFile deletes file; one that is already gone is not an error.
func deleteFile(file string) error {
	if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func ioError(dir string, err error) error {
	return &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: "locking " + dir, Err: err}
}
