// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package watch

import (
	"encoding/json/v2"
	"errors"
	"os"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// The matcher agrees with upstream's on picomatch 4.0.7 for every case and path oracle.mjs answers; regenerate the golden file with oracle.mjs.
func TestMatcherGolden(t *testing.T) {
	data, err := os.ReadFile("testdata/picomatch/matcher.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Paths []string `json:"paths"`
		Cases []struct {
			Include []string `json:"include"`
			Exclude []string `json:"exclude"`
			Files   string   `json:"files"`
			Dirs    string   `json:"dirs"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &golden); err != nil {
		t.Fatal(err)
	}
	for _, c := range golden.Cases {
		m, err := NewMatcher(c.Include, c.Exclude)
		if err != nil {
			t.Errorf("NewMatcher(%q, %q): %v", c.Include, c.Exclude, err)
			continue
		}
		for i, p := range golden.Paths {
			if got, want := m.IgnoreFile(p), c.Files[i] == '1'; got != want {
				t.Errorf("include %q, exclude %q: IgnoreFile(%q) = %v, picomatch says %v", c.Include, c.Exclude, p, got, want)
			}
			if c.Dirs[i] == '-' {
				continue
			}
			if got, want := m.IgnoreDir(p), c.Dirs[i] == '1'; got != want {
				t.Errorf("include %q, exclude %q: IgnoreDir(%q) = %v, picomatch says %v", c.Include, c.Exclude, p, got, want)
			}
		}
	}
}

func TestMatcherRefusesExtglobs(t *testing.T) {
	for _, p := range []string{"!(a)", "@(a|b)", "src/+(x).ts", "*(a)", "?(a)", "src/!(test)/**"} {
		_, err := NewMatcher(nil, []string{p})
		if !isToolkitError(err) {
			t.Errorf("NewMatcher(exclude %q) = %v, want a toolkit error", p, err)
			continue
		}
		if want := `watch pattern "` + p + `" uses an extglob, which is not supported`; err.Error() != want {
			t.Errorf("NewMatcher(exclude %q) = %q, want %q", p, err, want)
		}
	}
	// An escaped parenthesis is no extglob.
	if _, err := NewMatcher([]string{`\!(a)`}, nil); err != nil {
		t.Errorf("NewMatcher of an escaped pattern: %v", err)
	}
}

func TestMatcherRefusesInvalidPatterns(t *testing.T) {
	for _, p := range []string{"src/[a", "x{1..9..2}"} {
		if _, err := NewMatcher([]string{p}, nil); !isToolkitError(err) {
			t.Errorf("NewMatcher(%q) = %v, want a toolkit error", p, err)
		}
	}
}

func TestMatcherIgnoresNoRoot(t *testing.T) {
	m, err := NewMatcher([]string{"src/**/*.ts"}, []string{"**"})
	if err != nil {
		t.Fatal(err)
	}
	if m.IgnoreDir("") {
		t.Error("IgnoreDir(\"\") = true, want the root never ignored")
	}
}

func isToolkitError(err error) bool {
	e, ok := errors.AsType[*cdkerr.Error](err)
	return ok && e.Kind == cdkerr.KindToolkit
}

// upstreamCase is one test of upstream's glob-matcher.test.ts: the paths the matcher must ignore, and those it must observe, as files and as directories.
type upstreamCase struct {
	name             string
	include, exclude []string
	ignoredFiles     []string
	observedFiles    []string
	ignoredDirs      []string
	observedDirs     []string
}

// Upstream's glob-matcher.test.ts, test by test.
// Its no-stats tests are not ported, since the watcher always knows whether a path is a file or a directory; nor are its rootDir and Windows-path tests, since the watcher passes the matcher paths relative to the root and separated by "/", which TestRelativePath covers.
func TestMatcherUpstream(t *testing.T) {
	cases := []upstreamCase{
		{name: "matches all files when no patterns specified", observedFiles: []string{"file.ts", "src/file.ts", "deep/nested/path/file.ts"}},
		{name: "matches all files when include is empty array", include: []string{}, observedFiles: []string{"file.ts", "src/file.ts"}},
		{name: "matches files with ** pattern", include: []string{"**"}, observedFiles: []string{"file.ts", "src/file.ts", "a/b/c/d/file.ts"}},
		{name: "matches TypeScript files with **/*.ts pattern", include: []string{"**/*.ts"}, observedFiles: []string{"file.ts", "src/file.ts", "deep/nested/file.ts"}, ignoredFiles: []string{"file.js", "file.json", "README.md"}},
		{name: "matches files in specific directory with src/** pattern", include: []string{"src/**"}, observedFiles: []string{"src/file.ts", "src/nested/file.ts"}, ignoredFiles: []string{"file.ts", "test/file.ts", "lib/file.ts"}},
		{name: "supports multiple include patterns", include: []string{"**/*.ts", "**/*.js"}, observedFiles: []string{"file.ts", "file.js", "src/file.ts", "src/file.js"}, ignoredFiles: []string{"file.json", "file.md"}},
		{name: "does not prune ancestor directories of a file glob", include: []string{"src/**/*.ts"}, observedDirs: []string{"src", "src/sub", "src/sub/deep"}, observedFiles: []string{"src/a.ts", "src/sub/b.ts"}, ignoredFiles: []string{"src/a.js", "src/sub/b.css"}},
		{name: "prunes directories that cannot contain matching files", include: []string{"src/**/*.ts"}, ignoredDirs: []string{"lib", "test"}},
		{name: "directories are only pruned by excludes, never by the include filter", include: []string{"**/*.ts"}, exclude: []string{"**/node_modules/**"}, observedDirs: []string{"src", "any/deep/dir"}, ignoredDirs: []string{"node_modules", "src/node_modules"}},
		{name: "handles multiple file globs across separate directory trees", include: []string{"src/**/*.ts", "cdk/**/*.ts"}, observedDirs: []string{"src", "cdk", "src/sub"}, ignoredDirs: []string{"lib"}, observedFiles: []string{"src/a.ts", "cdk/b.ts"}, ignoredFiles: []string{"lib/c.ts"}},
		{name: "**-leading globs keep every directory and match files by their own name", include: []string{"**/my-dir/*"}, ignoredFiles: []string{"other-dir/file.ts"}, observedFiles: []string{"nested/my-dir/file.ts"}, observedDirs: []string{"nested", "other-dir"}},
		{name: "excludes files matching exclude pattern", exclude: []string{"**/node_modules/**"}, ignoredFiles: []string{"node_modules/package/index.js", "src/node_modules/package/index.js"}, observedFiles: []string{"src/file.ts", "file.ts"}},
		{name: "excludes dotfiles with .* pattern", exclude: []string{".*"}, ignoredFiles: []string{".gitignore", ".eslintrc"}, observedFiles: []string{"file.ts", "src/file.ts"}},
		{name: "excludes nested dotfiles with **/.*/** pattern", exclude: []string{"**/.*/**"}, ignoredFiles: []string{".git/config", "src/.hidden/file.ts"}, observedFiles: []string{"file.ts", "src/file.ts"}},
		{name: "supports multiple exclude patterns", exclude: []string{"**/node_modules/**", "**/dist/**", "**/*.test.ts"}, ignoredFiles: []string{"node_modules/pkg/index.js", "dist/bundle.js", "src/file.test.ts"}, observedFiles: []string{"src/file.ts", "lib/index.ts"}},
		{name: "exclude takes precedence over include", include: []string{"**/*.ts"}, exclude: []string{"**/*.test.ts"}, observedFiles: []string{"file.ts", "src/file.ts"}, ignoredFiles: []string{"file.test.ts", "src/file.test.ts", "file.js"}},
		{name: "realistic watch configuration", include: []string{"**"}, exclude: []string{"**/node_modules/**", "**/cdk.out/**", ".*", "**/.*", "**/.*/**"}, observedFiles: []string{"src/index.ts", "lib/stack.ts", "bin/app.ts"}, ignoredFiles: []string{"node_modules/aws-cdk/index.js", "cdk.out/manifest.json", ".gitignore", ".git/config"}},
		{name: "handles empty string path", include: []string{"**"}, ignoredFiles: []string{""}},
		{name: "handles paths with special characters", include: []string{"**"}, observedFiles: []string{"file with spaces.ts", "file-with-dashes.ts", "file_with_underscores.ts"}},
		{name: "handles deeply nested paths", include: []string{"**/*.ts"}, observedFiles: []string{"a/b/c/d/e/f/g/h/i/j/file.ts"}, ignoredFiles: []string{"a/b/c/d/e/f/g/h/i/j/file.js"}},
		{name: "handles root-level files", include: []string{"**/*.ts"}, exclude: []string{"**/test/**"}, observedFiles: []string{"index.ts", "app.ts"}},
		{name: "directory name without glob is treated as directory/** for include", include: []string{"my-dir"}, observedFiles: []string{"my-dir/file.ts", "my-dir/nested/file.ts"}, ignoredFiles: []string{"other-dir/file.ts", "file.ts"}},
		{name: "directory name without glob is treated as directory/** for exclude", exclude: []string{"my-dir"}, ignoredFiles: []string{"my-dir/file.ts", "my-dir/nested/file.ts"}, observedFiles: []string{"other-dir/file.ts", "file.ts"}},
		{name: "directory with trailing slash is normalized", include: []string{"my-dir/"}, observedFiles: []string{"my-dir/file.ts", "my-dir/nested/file.ts"}, ignoredFiles: []string{"other-dir/file.ts"}},
		{name: "patterns with glob characters are not normalized", include: []string{"src/*.ts"}, observedFiles: []string{"src/file.ts"}, ignoredFiles: []string{"src/nested/file.ts", "src/file.js"}},
		{name: "dot pattern is treated as directory", include: []string{"."}, observedFiles: []string{"file.ts", "src/file.ts", "deep/nested/file.ts"}},
		{name: "multiple directory patterns work together", include: []string{"src", "lib"}, observedFiles: []string{"src/file.ts", "lib/file.ts", "src/nested/file.ts"}, ignoredFiles: []string{"test/file.ts", "file.ts"}},
		{name: "converts absolute paths to relative paths when rootDir is provided, relative here", include: []string{"**"}, exclude: []string{"README.md", "cdk*.json"}, ignoredFiles: []string{"README.md", "cdk.json", "cdk.context.json"}, observedFiles: []string{"src/index.ts", "lib/stack.ts"}},
		{name: "realistic chokidar v4 scenario, relative here", include: []string{"**"}, exclude: []string{"README.md", "cdk*.json", "**/*.d.ts", "**/*.js", "tsconfig.json", "package*.json", "yarn.lock", "node_modules", "test", "cdk.out/**", "**/.*", "**/.*/**", "**/node_modules/**"}, ignoredFiles: []string{"README.md", "cdk.json", "cdk.context.json", "package.json", "yarn.lock", "tsconfig.json", "node_modules/pkg/index.js", ".gitignore", ".git/config", "cdk.out/manifest.json", "src/index.js", "lib/stack.d.ts", "test/stack.test.ts"}, observedFiles: []string{"src/index.ts", "lib/stack.ts", "bin/app.ts"}},
		// From watch.test.ts's chokidar configuration tests, which call upstream's matcher through chokidar's ignored option.
		{name: "ignored function filters files based on include patterns", include: []string{"**/*.ts"}, exclude: []string{}, observedFiles: []string{"file.ts", "src/file.ts"}, ignoredFiles: []string{"file.js", "file.json"}},
		{name: "ignored function filters files based on exclude patterns", include: []string{"**"}, exclude: []string{"**/node_modules/**", "**/*.test.ts"}, ignoredFiles: []string{"node_modules/pkg/index.js", "src/file.test.ts"}, observedFiles: []string{"src/file.ts", "lib/index.ts"}},
		{name: "ignored function descends into ancestor directories of a user-supplied file glob", include: []string{"src/**/*.ts"}, exclude: []string{}, observedDirs: []string{"src", "src/nested"}, ignoredDirs: []string{"lib"}, observedFiles: []string{"src/file.ts", "src/nested/file.ts"}, ignoredFiles: []string{"src/file.js"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, err := NewMatcher(c.include, c.exclude)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range c.ignoredFiles {
				if !m.IgnoreFile(p) {
					t.Errorf("IgnoreFile(%q) = false, want true", p)
				}
			}
			for _, p := range c.observedFiles {
				if m.IgnoreFile(p) {
					t.Errorf("IgnoreFile(%q) = true, want false", p)
				}
			}
			for _, p := range c.ignoredDirs {
				if !m.IgnoreDir(p) {
					t.Errorf("IgnoreDir(%q) = false, want true", p)
				}
			}
			for _, p := range c.observedDirs {
				if m.IgnoreDir(p) {
					t.Errorf("IgnoreDir(%q) = true, want false", p)
				}
			}
		})
	}
}
