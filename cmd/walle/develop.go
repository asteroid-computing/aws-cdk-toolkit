// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/codes"
	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/mimetypes"
	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/spec"
	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/upstream"
)

// checkCmd is the pre-commit gate, and the whole of what CI runs on a pull request.
//
// Every step runs against every module, and the first failure stops the gate: a later step's output is noise until the earlier one is fixed.
type checkCmd struct{}

func (c *checkCmd) Run(r *repo) error {
	if err := gofmtCheck(r); err != nil {
		return err
	}
	if err := generatedCheck(r); err != nil {
		return err
	}
	if err := licenceCheck(r); err != nil {
		return err
	}
	staticcheck, err := toolPath(r, "staticcheck")
	if err != nil {
		return err
	}
	for _, m := range r.modules() {
		steps := []struct {
			label string
			env   []string
			name  string
			args  []string
		}{
			{"go vet", nil, "go", []string{"vet", "./..."}},
			// CI runs on Linux, so this is what type-checks the Windows-only files.
			{"go vet (GOOS=windows)", []string{"GOOS=windows"}, "go", []string{"vet", "./..."}},
			{"staticcheck", nil, staticcheck, []string{"./..."}},
			{"go test -race", nil, "go", []string{"test", "-race", "./..."}},
			// -diff reports what tidy would change and fails if anything would, without touching go.mod or go.sum.
			{"go mod tidy -diff", nil, "go", []string{"mod", "tidy", "-diff"}},
		}
		for _, s := range steps {
			step(m, s.label)
			if err := runEnv(m.dir, s.env, s.name, s.args...); err != nil {
				return fmt.Errorf("%s: %s failed: %w", m.name, s.label, err)
			}
		}
	}
	fmt.Fprintln(os.Stderr, "walle: check passed")
	return nil
}

// gofmtCheck fails if any Go file in the repository is not gofmt-formatted, listing the files.
// gofmt walks directories itself and ignores go.mod boundaries, so one run at the root covers both modules.
func gofmtCheck(r *repo) error {
	fmt.Fprintln(os.Stderr, "==> repository: gofmt -l")
	// The gofmt beside the go command in use, not whichever one PATH happens to find first.
	goroot, err := output(r.root, "go", "env", "GOROOT")
	if err != nil {
		return err
	}
	out, err := output(r.root, filepath.Join(strings.TrimSpace(goroot), "bin", "gofmt"), "-l", ".")
	if err != nil {
		return err
	}
	if files := strings.TrimSpace(out); files != "" {
		return fmt.Errorf("these files are not gofmt-formatted; run ./walle fmt:\n%s", files)
	}
	return nil
}

// generatedCheck fails if a generated file differs from what its generator produces from the inputs checked into the repository.
// It needs no network: the generators' upstream inputs are kept in the repository, except the resource table's, whose header alone is checked.
func generatedCheck(r *repo) error {
	fmt.Fprintln(os.Stderr, "==> repository: generated code")
	src, err := os.ReadFile(filepath.Join(r.root, filepath.FromSlash(codes.SnapshotPath)))
	if err != nil {
		return err
	}
	files, err := codes.Files(src, upstream.Repository, upstream.Commit)
	if err != nil {
		return fmt.Errorf("generating code: %w", err)
	}
	for _, path := range slices.Sorted(maps.Keys(files)) {
		got, err := os.ReadFile(filepath.Join(r.root, filepath.FromSlash(path)))
		if err != nil {
			return err
		}
		if !bytes.Equal(got, files[path]) {
			return fmt.Errorf("%s is out of date; run ./walle upstream codes", path)
		}
	}
	// The resource table's input is megabytes, so it isn't kept here; its header is checked against the pin, and CI regenerates it over the network when it might have changed (J.1-D5).
	table, err := os.ReadFile(filepath.Join(r.root, filepath.FromSlash(spec.TablePath)))
	if err != nil {
		return err
	}
	if err := spec.CheckHeader(table, upstream.Repository, upstream.Commit); err != nil {
		return err
	}
	return mimeCheck(r)
}

// mimeCheck fails if the content-type table differs from what its generator produces from the copy of mime's type lists, or from none, before `./walle upstream mime` has copied them.
func mimeCheck(r *repo) error {
	var lists [2][]byte
	for i, name := range mimetypes.Files[:2] {
		b, err := os.ReadFile(filepath.Join(r.root, filepath.FromSlash(mimetypes.SnapshotDir), path.Base(name)))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		lists[i] = b
	}
	want, err := mimetypes.Generate(lists[0], lists[1])
	if err != nil {
		return fmt.Errorf("generating code: %w", err)
	}
	got, err := os.ReadFile(filepath.Join(r.root, filepath.FromSlash(mimetypes.OutputPath)))
	if err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("%s is out of date; run ./walle upstream mime", mimetypes.OutputPath)
	}
	return nil
}

// toolPath returns the path of a tool pinned by a tool directive in walle's go.mod, building it if it is not already in the build cache.
// The binary then runs in each module's directory, so it analyses that module rather than walle's.
func toolPath(r *repo, name string) (string, error) {
	out, err := output(filepath.Join(r.root, walleModuleDir), "go", "tool", "-n", name)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// testCmd runs the test suites.
type testCmd struct {
	Race bool `help:"Enable the race detector (go test -race), as check does."`
}

func (c *testCmd) Run(r *repo) error {
	args := []string{"test"}
	if c.Race {
		args = append(args, "-race")
	}
	args = append(args, "./...")
	return eachModule(r, "go "+strings.Join(args, " "), "go", args...)
}

// fmtCmd formats every Go source file in place.
type fmtCmd struct{}

func (c *fmtCmd) Run(r *repo) error {
	return eachModule(r, "go fmt", "go", "fmt", "./...")
}

// vetCmd runs go vet.
type vetCmd struct{}

func (c *vetCmd) Run(r *repo) error {
	return eachModule(r, "go vet", "go", "vet", "./...")
}

// eachModule runs one command in every module, stopping at the first failure.
func eachModule(r *repo, label, name string, args ...string) error {
	for _, m := range r.modules() {
		step(m, label)
		if err := run(m.dir, name, args...); err != nil {
			return fmt.Errorf("%s: %s failed: %w", m.name, label, err)
		}
	}
	return nil
}

// step announces the next step on stderr, so the output of a failure can be traced to the module and command that produced it.
func step(m module, label string) {
	fmt.Fprintf(os.Stderr, "==> %s: %s\n", m.name, label)
}
