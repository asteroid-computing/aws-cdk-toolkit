// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package synth

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/lock"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

func newHelper() (*iohelper.Helper, *toolkittest.Recorder) {
	rec := &toolkittest.Recorder{}
	return iohelper.New(rec, iohost.ActionSynth), rec
}

// wantUnlocked checks that nothing holds a lock on dir, by taking and releasing the write lock.
func wantUnlocked(t *testing.T, dir string) {
	t.Helper()
	l, err := lock.Write(dir)
	if err != nil {
		t.Errorf("%s is still locked: %v", dir, err)
		return
	}
	l.Release()
}

// wantReadLocked checks that dir is read-locked, so that a writer is refused.
func wantReadLocked(t *testing.T, dir string) {
	t.Helper()
	if _, err := lock.Write(dir); !errors.Is(err, cdkerr.ErrLock) {
		t.Errorf("Write on %s: error = %v, want a lock error", dir, err)
	}
}

// badFixtures are the fixtures cloudassembly.Load rejects; see its badFixtures.
var badFixtures = map[string]bool{
	"cloud-assembly-api/invalid-depends":                      true,
	"cloud-assembly-api/invalid-manifest-type-cloudformation": true,
	"cloud-assembly-api/invalid-manifest-type-tree":           true,
	"cloud-assembly-api/stack-without-params":                 true,
	"cloud-assembly-api/tree-no-file-property":                true,
	"cloud-assembly-api/logical-id-map":                       true,
	"cloud-assembly-api/invalid-env-format":                   true,
	"manifest-from-the-future":                                true,
}

func TestFromDirectoryFixtures(t *testing.T) {
	// Loading needs no Node, or anything else on the PATH.
	t.Setenv("PATH", "")
	for _, name := range fixtures.Assemblies() {
		dir := fixtures.CloudAssembly(t, name)
		io, rec := newHelper()
		a, err := FromDirectory(t.Context(), io, dir, DirectoryOptions{AllowMissingContext: true})
		if err != nil {
			if !badFixtures[name] {
				t.Errorf("%s: %v", name, err)
			}
			wantUnlocked(t, dir)
			continue
		}
		if a.Dir != dir {
			t.Errorf("%s: Dir = %s", name, a.Dir)
		}
		wantReadLocked(t, dir)
		if err := a.Close(); err != nil {
			t.Errorf("%s: Close: %v", name, err)
		}
		if err := a.Close(); err != nil {
			t.Errorf("%s: second Close: %v", name, err)
		}
		wantUnlocked(t, dir)
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("%s: Close removed the directory: %v", name, err)
		}

		msgs := rec.WithCode(iohost.AssemblyI0150.ID)
		if len(msgs) != 1 || msgs[0].Text != "Using the pre-synthesized cloud assembly in "+dir {
			t.Errorf("%s: I0150 messages = %+v", name, msgs)
		}
	}
}

func TestFromDirectoryMissingContext(t *testing.T) {
	dir := fixtures.CloudAssembly(t, "assembly-missing-context")
	io, _ := newHelper()
	_, err := FromDirectory(t.Context(), io, dir, DirectoryOptions{})
	var e *cdkerr.Error
	if !errors.As(err, &e) || e.Kind != cdkerr.KindAssembly || e.Code != "AssemblyError" || !strings.Contains(err.Error(), "Missing context keys: '") {
		t.Errorf("error = %v, want an AssemblyError naming the missing keys", err)
	}
	wantUnlocked(t, dir)

	a, err := FromDirectory(t.Context(), io, dir, DirectoryOptions{AllowMissingContext: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(MissingKeys(a.Assembly)) == 0 {
		t.Error("the fixture lists no missing context")
	}
	a.Close()
}

func TestFromDirectoryVersionMismatch(t *testing.T) {
	dir := fixtures.CloudAssembly(t, "manifest-from-the-future")
	io, rec := newHelper()
	_, err := FromDirectory(t.Context(), io, dir, DirectoryOptions{})
	if !errors.Is(err, cdkerr.ErrAssemblyVersionMismatch) {
		t.Errorf("error = %v, want a version mismatch", err)
	}
	msgs := rec.WithCode(iohost.AssemblyE1111.ID)
	if len(msgs) != 1 || !strings.Contains(msgs[0].Text, "Please upgrade") {
		t.Fatalf("E1111 messages = %+v", msgs)
	}
	if p, ok := iohost.AssemblyE1111.Data(msgs[0]); !ok || !errors.Is(p.Err, cdkerr.ErrAssemblyVersionMismatch) {
		t.Errorf("E1111 payload = %+v", msgs[0].Data)
	}
	wantUnlocked(t, dir)

	a, err := FromDirectory(t.Context(), io, dir, DirectoryOptions{SkipVersionCheck: true})
	if err != nil {
		t.Fatalf("SkipVersionCheck: %v", err)
	}
	a.Close()
}

func TestFromDirectoryLocked(t *testing.T) {
	dir := fixtures.CloudAssembly(t, "stages")
	w, err := lock.Write(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Release()
	io, _ := newHelper()
	if _, err := FromDirectory(t.Context(), io, dir, DirectoryOptions{}); !errors.Is(err, cdkerr.ErrLock) {
		t.Errorf("error = %v, want a lock error", err)
	}
}

func TestFromDirectoryErrors(t *testing.T) {
	io, _ := newHelper()
	missing := filepath.Join(t.TempDir(), "cdk.out")
	if _, err := FromDirectory(t.Context(), io, missing, DirectoryOptions{}); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing directory: error = %v", err)
	}
	if _, err := os.Stat(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the missing directory was created: %v", err)
	}

	dir := fixtures.CloudAssembly(t, "cloud-assembly-api/invalid-depends")
	if _, err := FromDirectory(t.Context(), io, dir, DirectoryOptions{}); !errors.Is(err, cdkerr.ErrAssembly) {
		t.Errorf("malformed assembly: error = %v", err)
	}
	wantUnlocked(t, dir)

	// A failing host fails the source.
	hostErr := errors.New("host failed")
	io = iohelper.New(&toolkittest.Recorder{Err: hostErr}, iohost.ActionSynth)
	if _, err := FromDirectory(t.Context(), io, fixtures.CloudAssembly(t, "stages"), DirectoryOptions{}); !errors.Is(err, hostErr) {
		t.Errorf("failing host: error = %v", err)
	}
}

func TestCloseRemovesTemporaryDirectory(t *testing.T) {
	dir := fixtures.CloudAssembly(t, "stages")
	io, _ := newHelper()
	a, err := FromDirectory(t.Context(), io, dir, DirectoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	a.remove = a.Dir
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Close left the temporary directory: %v", err)
	}
}
