// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/upstream"
)

// releaseManifest is release-please's manifest, which the release pull request moves to the version it proposes.
const releaseManifest = ".release-please-manifest.json"

// notUsablePhrases are phrases, matched without regard to case, that say the library isn't built, in the README and the package comments.
var notUsablePhrases = []string{"is being built", "are being built", "no usable API", "not yet usable"}

// releaseCmd holds the checks on the release pull request.
type releaseCmd struct {
	Check     releaseCheckCmd     `cmd:"" help:"Check that the library is ready to release: LICENSE and NOTICE in place, NOTICE naming the upstream commit, no replace in go.mod and no document saying the API isn't usable."`
	Gorelease releaseGoreleaseCmd `cmd:"" help:"Run gorelease against the previous tag, with the version the release pull request proposes, and fail when the version is too small for the API change."`
}

type releaseCheckCmd struct{}

func (c *releaseCheckCmd) Run(r *repo) error {
	problems, err := releaseChecklist(r.root, upstream.Commit)
	if err != nil {
		return err
	}
	if len(problems) > 0 {
		return fmt.Errorf("the library is not ready to release:\n  %s", strings.Join(problems, "\n  "))
	}
	fmt.Fprintln(os.Stderr, "walle: release checklist passed")
	return nil
}

// releaseChecklist returns what stands between the library at root and a release, one line for each problem.
func releaseChecklist(root, upstreamCommit string) ([]string, error) {
	var problems []string

	for _, name := range licenceFiles {
		b, err := os.ReadFile(filepath.Join(root, name))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			problems = append(problems, name+" is missing")
			continue
		case err != nil:
			return nil, err
		case len(bytes.TrimSpace(b)) == 0:
			problems = append(problems, name+" is empty")
			continue
		}
		if name == "NOTICE" && !bytes.Contains(b, []byte(upstreamCommit)) {
			problems = append(problems, "NOTICE doesn't name the upstream commit "+upstreamCommit+", which cmd/walle/internal/upstream pins")
		}
	}

	gomod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return nil, err
	}
	f, err := modfile.Parse("go.mod", gomod, nil)
	if err != nil {
		return nil, err
	}
	for _, rep := range f.Replace {
		problems = append(problems, fmt.Sprintf("go.mod has a replace directive for %s, which a consumer's build ignores", rep.Old.Path))
	}

	readme, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		return nil, err
	}
	problems = append(problems, notUsable("README.md", string(readme))...)

	files, modules, err := walkGo(root)
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") || inModule(file, modules) {
			continue
		}
		// The package comment is the documentation of a package, wherever in the package it is written.
		parsed, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, filepath.FromSlash(file)), nil, parser.PackageClauseOnly|parser.ParseComments)
		if err != nil {
			return nil, err
		}
		if parsed.Doc != nil {
			problems = append(problems, notUsable(file, parsed.Doc.Text())...)
		}
	}
	return problems, nil
}

// notUsable returns a problem for each of notUsablePhrases that text, the content of the named document, has.
func notUsable(name, text string) []string {
	var problems []string
	text = strings.ToLower(text)
	for _, phrase := range notUsablePhrases {
		if strings.Contains(text, strings.ToLower(phrase)) {
			problems = append(problems, fmt.Sprintf("%s says %q", name, phrase))
		}
	}
	return problems
}

// inModule reports whether file, a slash-separated path, is in one of the modules, which are directories relative to the same root.
func inModule(file string, modules []string) bool {
	for _, m := range modules {
		if strings.HasPrefix(file, m+"/") {
			return true
		}
	}
	return false
}

type releaseGoreleaseCmd struct{}

func (c *releaseGoreleaseCmd) Run(r *repo) error {
	manifest, err := os.ReadFile(filepath.Join(r.root, releaseManifest))
	if err != nil {
		return err
	}
	shallow, err := output(r.root, "git", "rev-parse", "--is-shallow-repository")
	if err != nil {
		return err
	}
	if strings.TrimSpace(shallow) == "true" {
		return errors.New("the repository is a shallow clone, which may lack the tags to compare with; fetch its full history and tags")
	}
	tags, err := output(r.root, "git", "tag", "--list", "v*")
	if err != nil {
		return err
	}
	version, base, err := releaseVersions(manifest, strings.Fields(tags))
	if err != nil {
		return err
	}
	if slices.Contains(strings.Fields(tags), version) {
		fmt.Fprintf(os.Stderr, "walle: %s is already tagged, so there is no release to check\n", version)
		return nil
	}
	if base == "" {
		fmt.Fprintf(os.Stderr, "walle: %s has no earlier tag to compare with\n", version)
		return nil
	}
	gorelease, err := toolPath(r, "gorelease")
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "walle: gorelease -base=%s -version=%s\n", base, version)
	return run(r.root, gorelease, "-base="+base, "-version="+version)
}

// releaseVersions returns the version the release pull request proposes, which is the root package's version in release-please's manifest, and the latest of tags before it, or none when there is no earlier tag.
// Both are in the form of a tag, with a "v".
func releaseVersions(manifest []byte, tags []string) (version, base string, err error) {
	var versions map[string]string
	if err := json.Unmarshal(manifest, &versions); err != nil {
		return "", "", fmt.Errorf("reading %s: %w", releaseManifest, err)
	}
	v, ok := versions["."]
	if !ok {
		return "", "", fmt.Errorf("%s has no version for the root package", releaseManifest)
	}
	version = "v" + v
	if !semver.IsValid(version) {
		return "", "", fmt.Errorf("%s has the version %q, which isn't a semantic version", releaseManifest, v)
	}
	for _, tag := range slices.SortedFunc(slices.Values(tags), semver.Compare) {
		if semver.IsValid(tag) && semver.Compare(tag, version) < 0 {
			base = tag
		}
	}
	return version, base, nil
}
