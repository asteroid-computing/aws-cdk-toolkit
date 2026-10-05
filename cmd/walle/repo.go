package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// walleModuleDir is this module's directory, relative to the repository root.
// findRepo recognises the root by it, and the gate uses it to run the tools pinned in this module's go.mod.
const walleModuleDir = "cmd/walle"

// repo is the checkout walle acts on.
type repo struct {
	root string // absolute path of the repository root
}

// module is one Go module in the repository.
type module struct {
	name string // shown in progress lines and errors
	dir  string // absolute path of the directory holding its go.mod
}

// modules returns every Go module in the repository the gate covers: the library first, then walle, then the docker credential helper.
// A module added to the repository must be added here, or no gate or test covers it.
// The fixture app in internal/fixtures/apps is left out, since it requires the library through a replace directive and its tests are opt in.
func (r *repo) modules() []module {
	return []module{
		{name: "library", dir: r.root},
		{name: "walle", dir: filepath.Join(r.root, walleModuleDir)},
		{name: "docker-credential-cdk-assets", dir: filepath.Join(r.root, "cmd", "docker-credential-cdk-assets")},
	}
}

// findRepo locates the repository root by walking up from the working directory to the first directory holding both a go.mod and walle's own go.mod.
// The wrapper starts walle inside its module (go -C cmd/walle), so the root is normally two levels up, but walking keeps `go run .` from any subdirectory working too.
func findRepo() (*repo, error) {
	dir, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	for {
		if isFile(filepath.Join(dir, "go.mod")) && isFile(filepath.Join(dir, walleModuleDir, "go.mod")) {
			return &repo{root: dir}, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil, errors.New("not inside the aws-cdk-toolkit repository (no go.mod beside cmd/walle/go.mod in any parent directory)")
		}
		dir = parent
	}
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// run executes name with args in dir, streaming stdout and stderr to walle's own.
// The child inherits walle's environment.
func run(dir, name string, args ...string) error {
	return runEnv(dir, nil, name, args...)
}

// runEnv is run with env, a list of "KEY=value" entries, added to the environment the child inherits.
func runEnv(dir string, env []string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %v: %w", name, args, err)
	}
	return nil
}

// output executes name with args in dir and returns its stdout; stderr streams to walle's own so diagnostics stay visible.
func output(dir, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s %v: %w", name, args, err)
	}
	return string(out), nil
}
