// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package watch

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// quiet is how long a test waits to see that nothing more is reported: well past the watcher's windows.
const quiet = 400 * time.Millisecond

// tree makes a directory with the given files, each path "/"-separated, and returns its path.
func tree(t *testing.T, files ...string) string {
	t.Helper()
	root := t.TempDir()
	// The temporary directory may be under a symbolic link, as on macOS, where /var is /private/var, and the watcher's paths are relative to the root as given.
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		write(t, root, f, "x")
	}
	return root
}

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func start(t *testing.T, root string, include, exclude []string) *Watcher {
	t.Helper()
	m, err := NewMatcher(include, exclude)
	if err != nil {
		t.Fatal(err)
	}
	w, err := Start(root, m)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := w.Close(); err != nil {
			t.Error(err)
		}
	})
	return w
}

// ev makes an event from a "/"-separated path.
func ev(op Op, rel string) Event {
	return Event{Op: op, Path: filepath.FromSlash(rel)}
}

// expect waits for the watcher to report want, in any order, then for it to report nothing more.
func expect(t *testing.T, w *Watcher, want ...Event) {
	t.Helper()
	var got []Event
	deadline := time.After(5 * time.Second)
	for len(got) < len(want) {
		select {
		case e := <-w.Events():
			got = append(got, e)
		case <-deadline:
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	select {
	case e := <-w.Events():
		got = append(got, e)
	case <-time.After(quiet):
	}
	sort := func(es []Event) []Event {
		es = slices.Clone(es)
		slices.SortFunc(es, func(a, b Event) int {
			if a.Path != b.Path {
				if a.Path < b.Path {
					return -1
				}
				return 1
			}
			if a.Op < b.Op {
				return -1
			}
			if a.Op > b.Op {
				return 1
			}
			return 0
		})
		return es
	}
	if !slices.Equal(sort(got), sort(want)) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestInitial(t *testing.T) {
	root := tree(t, "app.ts", "src/lib.ts", "src/sub/deep.ts", "node_modules/pkg/index.js", ".gitignore", "README.md", "src/a.ts~")
	if err := os.Mkdir(filepath.Join(root, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	w := start(t, root, nil, []string{"README.md", ".*", "**/node_modules/**"})
	want := []Event{ev(AddDir, ""), ev(Add, "app.ts"), ev(AddDir, "empty"), ev(AddDir, "src"), ev(Add, "src/lib.ts"), ev(AddDir, "src/sub"), ev(Add, "src/sub/deep.ts")}
	if got := w.Initial(); !slices.Equal(got, want) {
		t.Errorf("Initial() = %v, want %v", got, want)
	}
	expect(t, w)
}

func TestInitialPrunes(t *testing.T) {
	root := tree(t, "src/a.ts", "src/a.js", "lib/b.ts")
	w := start(t, root, []string{"src/**/*.ts"}, nil)
	want := []Event{ev(AddDir, ""), ev(AddDir, "src"), ev(Add, "src/a.ts")}
	if got := w.Initial(); !slices.Equal(got, want) {
		t.Errorf("Initial() = %v, want %v", got, want)
	}
}

func TestStartFailsOnAMissingRoot(t *testing.T) {
	m, err := NewMatcher(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if w, err := Start(filepath.Join(t.TempDir(), "missing"), m); err == nil {
		w.Close()
		t.Fatal("Start of a missing root succeeded")
	}
}

// Each way an editor or a tool saves or moves files is reported as chokidar reports it, which the run of upstream's watch on chokidar 4.0.3 showed.
func TestEvents(t *testing.T) {
	cases := []struct {
		name string
		do   func(t *testing.T, root string)
		want []Event
	}{
		{"write in place", func(t *testing.T, root string) { write(t, root, "app.ts", "changed") }, []Event{ev(Change, "app.ts")}},
		{"write twice at once", func(t *testing.T, root string) {
			write(t, root, "app.ts", "changed")
			write(t, root, "app.ts", "changed again")
		}, []Event{ev(Change, "app.ts")}},
		{"write a temporary file and rename it over", func(t *testing.T, root string) {
			write(t, root, "app.ts.tmp", "changed")
			rename(t, root, "app.ts.tmp", "app.ts")
		}, []Event{ev(Change, "app.ts")}},
		{"remove and write again", func(t *testing.T, root string) {
			remove(t, root, "src/lib.ts")
			write(t, root, "src/lib.ts", "changed")
		}, []Event{ev(Change, "src/lib.ts")}},
		{"change the mode", func(t *testing.T, root string) {
			if err := os.Chmod(filepath.Join(root, "app.ts"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, nil},
		{"add a directory with a file", func(t *testing.T, root string) { write(t, root, "newdir/x.ts", "x") }, []Event{ev(AddDir, "newdir"), ev(Add, "newdir/x.ts")}},
		{"remove a tree", func(t *testing.T, root string) {
			if err := os.RemoveAll(filepath.Join(root, "src")); err != nil {
				t.Fatal(err)
			}
		}, []Event{ev(UnlinkDir, "src/sub"), ev(UnlinkDir, "src"), ev(Unlink, "src/lib.ts"), ev(Unlink, "src/sub/deep.ts")}},
		{"remove a file", func(t *testing.T, root string) { remove(t, root, "app.ts") }, []Event{ev(Unlink, "app.ts")}},
		{"add a file", func(t *testing.T, root string) { write(t, root, "src/new.ts", "n") }, []Event{ev(Add, "src/new.ts")}},
		{"rename a file", func(t *testing.T, root string) { rename(t, root, "app.ts", "renamed.ts") }, []Event{ev(Add, "renamed.ts"), ev(Unlink, "app.ts")}},
		{"touch", func(t *testing.T, root string) {
			later := time.Now().Add(time.Hour)
			if err := os.Chtimes(filepath.Join(root, "app.ts"), later, later); err != nil {
				t.Fatal(err)
			}
		}, []Event{ev(Change, "app.ts")}},
		{"write an editor's backup", func(t *testing.T, root string) { write(t, root, "app.ts~", "x") }, nil},
		{"write an excluded file", func(t *testing.T, root string) {
			write(t, root, "README.md", "x")
			write(t, root, "node_modules/pkg/index.js", "x")
		}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := tree(t, "app.ts", "src/lib.ts", "src/sub/deep.ts", "README.md", "node_modules/pkg/a.js")
			w := start(t, root, nil, []string{"README.md", "**/node_modules/**"})
			// Some file systems keep modification times to the second, and a change within the second of the write before it would be no change.
			time.Sleep(10 * time.Millisecond)
			c.do(t, root)
			expect(t, w, c.want...)
		})
	}
}

// A file added to a directory added since the start is reported, so the directory is watched.
func TestNewDirectoryIsWatched(t *testing.T) {
	root := tree(t, "app.ts")
	w := start(t, root, nil, nil)
	write(t, root, "newdir/x.ts", "x")
	expect(t, w, ev(AddDir, "newdir"), ev(Add, "newdir/x.ts"))
	write(t, root, "newdir/y.ts", "y")
	expect(t, w, ev(Add, "newdir/y.ts"))
	write(t, root, "newdir/x.ts", "changed")
	expect(t, w, ev(Change, "newdir/x.ts"))
}

// A directory the matcher prunes is never watched.
func TestPrunedDirectoryIsNotWatched(t *testing.T) {
	root := tree(t, "src/a.ts", "lib/b.ts")
	w := start(t, root, []string{"src/**/*.ts"}, nil)
	write(t, root, "lib/b.ts", "changed")
	write(t, root, "lib/c.ts", "new")
	write(t, root, "other/d.ts", "new")
	expect(t, w)
	write(t, root, "src/a.ts", "changed")
	expect(t, w, ev(Change, "src/a.ts"))
}

// Close stops the reports and can be called again.
func TestClose(t *testing.T) {
	root := tree(t, "app.ts")
	w := start(t, root, nil, nil)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	write(t, root, "app.ts", "changed")
	select {
	case e := <-w.Events():
		t.Errorf("got %v after Close", e)
	case <-time.After(quiet):
	}
	if err := w.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

// The matcher is given paths relative to the root, "/"-separated, and the events carry them with the platform's separators.
func TestRelativePath(t *testing.T) {
	w := &Watcher{root: filepath.FromSlash("/project")}
	for _, c := range []struct {
		p    string
		want string
		ok   bool
	}{
		{"/project", "", true},
		{"/project/src/a.ts", "src/a.ts", true},
		{"/elsewhere/a.ts", "", false},
		{"/project-other/a.ts", "", false},
	} {
		got, ok := w.rel(filepath.FromSlash(c.p))
		if got != c.want || ok != c.ok {
			t.Errorf("rel(%q) = %q, %v, want %q, %v", c.p, got, ok, c.want, c.ok)
		}
	}
	w.emit(Add, "src/a.ts")
	if want := filepath.Join("src", "a.ts"); w.queue[0].Path != want {
		t.Errorf("emitted path %q, want %q", w.queue[0].Path, want)
	}
}

func rename(t *testing.T, root, from, to string) {
	t.Helper()
	if err := os.Rename(filepath.Join(root, filepath.FromSlash(from)), filepath.Join(root, filepath.FromSlash(to))); err != nil {
		t.Fatal(err)
	}
}

func remove(t *testing.T, root, rel string) {
	t.Helper()
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
		t.Fatal(err)
	}
}

// A directory removed and created again is watched again: what is under it is reported, and a change to it afterwards too.
func TestRecreatedDirectoryIsWatched(t *testing.T) {
	root := tree(t, "src/lib.ts")
	w := start(t, root, nil, nil)
	if err := os.RemoveAll(filepath.Join(root, "src")); err != nil {
		t.Fatal(err)
	}
	write(t, root, "src/lib.ts", "again")
	drain(w)
	write(t, root, "src/lib.ts", "changed after")
	expect(t, w, ev(Change, "src/lib.ts"))
}

// drain reads what the watcher reports until it has been quiet for a while.
func drain(w *Watcher) {
	for {
		select {
		case <-w.Events():
		case <-time.After(quiet):
			return
		}
	}
}
