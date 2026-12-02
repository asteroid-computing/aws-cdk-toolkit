// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package watch

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// Op is what happened to a path: chokidar's event names, which upstream's messages carry.
type Op string

// The ops.
const (
	Add       Op = "add"
	AddDir    Op = "addDir"
	Change    Op = "change"
	Unlink    Op = "unlink"
	UnlinkDir Op = "unlinkDir"
)

// Event is one change to a file or directory under the watched root.
type Event struct {
	Op Op
	// Path is relative to the root, with the platform's separators; the root itself is "".
	Path string
}

// The windows chokidar 4 coalesces events in, with its default atomic option.
const (
	// atomicWindow is how long a removed file's unlink is held, so that a file an editor removes and writes again, as an atomic save does, is one change.
	atomicWindow = 100 * time.Millisecond
	// changeThrottle is how long after a file's change further changes to it are dropped.
	changeThrottle = 50 * time.Millisecond
)

// editorTemporary matches the paths chokidar ignores with its atomic option: vim's swap files, backups ending in "~", and Sublime Text's temporary files.
var editorTemporary = regexp.MustCompile(`\..*\.(sw[px])$|~$|\.subl.*\.tmp`)

// Watcher observes a directory tree, as chokidar does for upstream's watch: it watches every directory the matcher keeps, follows directories as they are added and removed, and reports chokidar's events for the files and directories the matcher keeps, coalesced as chokidar coalesces them.
//
//   - A file written or touched changes once per 50 milliseconds at most, and only when its size or modification time changed, so that a change of its mode alone is no change.
//   - A file removed is reported 100 milliseconds later, unless it is back by then, when it is a change instead, as an editor's atomic save is.
//   - A file added to a directory already watched is reported 100 milliseconds later, if it is still there, so that an editor's temporary file, written and renamed over the file it saves, is never reported; a file found when its directory is added is reported at once.
//   - A directory removed is reported at once, its subdirectories first, and the files under it as removed files are; one created again in its place is added again, with what it holds.
//   - Editors' temporary files, as chokidar's atomic option ignores them, are never reported.
//
// It doesn't follow symbolic links, which it reports as files, where chokidar follows them.
// It drops the errors the operating system reports, as upstream's watch drops chokidar's error events; after an overflow of the operating system's event queue, changes it lost go unreported until the files change again.
type Watcher struct {
	root    string
	matcher *Matcher
	fsw     *fsnotify.Watcher
	initial []Event
	events  chan Event
	done    chan struct{}
	stopped chan struct{}
	close   sync.Once

	// Owned by the goroutine of run.
	known     map[string]entry     // the paths reported, "/"-separated
	unlinks   map[string]time.Time // removed files, and when their unlink is reported
	adds      map[string]time.Time // files added, and when their add is reported if they are still there
	throttled map[string]time.Time // changed files, and until when further changes are dropped
	queue     []Event
}

// entry is a path reported: a directory, or a file with what its last change is told apart by.
type entry struct {
	dir     bool
	size    int64
	modTime time.Time
}

// Start walks root, watching each directory m keeps, and starts reporting changes.
// root must be an absolute path to a directory.
// The paths found are [Watcher.Initial]'s, and the changes after them arrive on [Watcher.Events] until [Watcher.Close].
//
// It fails with a [cdkerr.Error] of Kind [cdkerr.KindToolkit] when root can't be read or a directory can't be watched, such as when the process has too few file descriptors for the tree.
func Start(root string, m *Matcher) (*Watcher, error) {
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: "starting to watch " + root, Err: err}
	}
	w := &Watcher{
		root:      root,
		matcher:   m,
		fsw:       fsw,
		events:    make(chan Event),
		done:      make(chan struct{}),
		stopped:   make(chan struct{}),
		known:     map[string]entry{},
		unlinks:   map[string]time.Time{},
		adds:      map[string]time.Time{},
		throttled: map[string]time.Time{},
	}
	if err := w.addTree("", true); err != nil {
		fsw.Close()
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: "watching " + root, Err: err}
	}
	w.initial, w.queue = w.queue, nil
	go w.run()
	return w, nil
}

// Initial returns what Start found: the root, then each file and directory kept, a directory before what is in it, in lexical order, all as adds, as chokidar reports them before it is ready.
func (w *Watcher) Initial() []Event {
	return w.initial
}

// Events returns the channel the changes arrive on, in the order they happened, after Initial's.
func (w *Watcher) Events() <-chan Event {
	return w.events
}

// Close stops watching and waits until nothing more is reported.
// It returns the error, if any, of releasing the operating system's watches.
// Closing again does nothing.
func (w *Watcher) Close() error {
	var err error
	w.close.Do(func() {
		close(w.done)
		<-w.stopped
		err = w.fsw.Close()
	})
	return err
}

func (w *Watcher) run() {
	defer close(w.stopped)
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		w.arm(timer)
		var out chan<- Event
		var next Event
		if len(w.queue) > 0 {
			out, next = w.events, w.queue[0]
		}
		select {
		case <-w.done:
			return
		case ev, ok := <-w.fsw.Events:
			if !ok {
				return
			}
			w.handle(ev)
		case _, ok := <-w.fsw.Errors:
			if !ok {
				return
			}
		case now := <-timer.C:
			w.flush(now)
		case out <- next:
			w.queue = w.queue[1:]
		}
	}
}

// arm sets timer for the first unlink or add held, or stops it when none is.
func (w *Watcher) arm(timer *time.Timer) {
	var first time.Time
	for _, held := range []map[string]time.Time{w.unlinks, w.adds} {
		for _, at := range held {
			if first.IsZero() || at.Before(first) {
				first = at
			}
		}
	}
	if first.IsZero() {
		timer.Stop()
		return
	}
	timer.Reset(time.Until(first))
}

// flush reports the unlinks and adds held until now or before, and forgets the throttles that have run out.
func (w *Watcher) flush(now time.Time) {
	for _, rel := range sortedDue(w.unlinks, now) {
		delete(w.unlinks, rel)
		w.emit(Unlink, rel)
	}
	for _, rel := range sortedDue(w.adds, now) {
		delete(w.adds, rel)
		info, err := os.Lstat(w.abs(rel))
		if err != nil || info.IsDir() || w.matcher.IgnoreFile(rel) {
			// It was a temporary file, gone again or replaced by a directory, whose own event reports the directory.
			continue
		}
		w.known[rel] = fileEntry(info)
		w.emit(Add, rel)
	}
	for rel, until := range w.throttled {
		if !now.Before(until) {
			delete(w.throttled, rel)
		}
	}
}

func sortedDue(held map[string]time.Time, now time.Time) []string {
	var due []string
	for rel, at := range held {
		if !now.Before(at) {
			due = append(due, rel)
		}
	}
	slices.Sort(due)
	return due
}

// handle turns one of the operating system's events into the watcher's.
// It looks at the path as it is now, rather than trusting the event's kind, since the platforms report the same change differently.
func (w *Watcher) handle(ev fsnotify.Event) {
	rel, ok := w.rel(ev.Name)
	// The root's own events, such as a change to its mode, are about no file or directory under it.
	if !ok || rel == "" || editorTemporary.MatchString(rel) {
		return
	}
	info, err := os.Lstat(ev.Name)
	exists := err == nil
	e, known := w.known[rel]
	if ev.Op == fsnotify.Chmod {
		// An attribute changed: a file touched, whose modification time is new, has changed, and one whose mode alone changed hasn't.
		if known && !e.dir && exists && !info.IsDir() {
			if now := fileEntry(info); now != e {
				w.known[rel] = now
				w.change(rel)
			}
		}
		return
	}
	switch {
	case known && e.dir:
		// A directory created again where one was removed is a new directory, which the operating system's watch of the old one doesn't cover.
		if exists && info.IsDir() && !ev.Op.Has(fsnotify.Create) && !ev.Op.Has(fsnotify.Remove) && !ev.Op.Has(fsnotify.Rename) {
			return
		}
		w.removeDir(rel)
		if exists {
			w.newPath(rel, info)
		}
	case known:
		if !exists {
			delete(w.known, rel)
			w.unlinks[rel] = time.Now().Add(atomicWindow)
			return
		}
		if info.IsDir() {
			delete(w.known, rel)
			w.unlinks[rel] = time.Now().Add(atomicWindow)
			w.newPath(rel, info)
			return
		}
		if now := fileEntry(info); now != e {
			w.known[rel] = now
			w.change(rel)
		}
	case !exists:
		// A file added and gone again within the window was temporary.
		delete(w.adds, rel)
	default:
		w.newPath(rel, info)
	}
}

// newPath handles a path not reported yet, which exists: a directory is added with what is in it, and a file is held for the window, or is a change when its unlink is still held.
func (w *Watcher) newPath(rel string, info fs.FileInfo) {
	if !w.parentWatched(rel) {
		return
	}
	if info.IsDir() {
		if !w.matcher.IgnoreDir(rel) {
			// A directory that can't be watched, such as one removed again already, is left out, as chokidar leaves it out.
			_ = w.addTree(rel, false)
		}
		return
	}
	if w.matcher.IgnoreFile(rel) {
		return
	}
	if _, ok := w.unlinks[rel]; ok {
		delete(w.unlinks, rel)
		w.known[rel] = fileEntry(info)
		w.change(rel)
		return
	}
	if _, ok := w.adds[rel]; !ok {
		w.adds[rel] = time.Now().Add(atomicWindow)
	}
}

// parentWatched reports whether rel's directory is one the watcher reports, so that an event that arrives for a directory just removed is dropped.
func (w *Watcher) parentWatched(rel string) bool {
	parent := ""
	if i := strings.LastIndexByte(rel, '/'); i >= 0 {
		parent = rel[:i]
	}
	e, ok := w.known[parent]
	return ok && e.dir
}

// change reports a change to the file at rel, unless one was reported within the throttle.
func (w *Watcher) change(rel string) {
	now := time.Now()
	if until, ok := w.throttled[rel]; ok && now.Before(until) {
		return
	}
	w.throttled[rel] = now.Add(changeThrottle)
	w.emit(Change, rel)
}

// removeDir reports the removal of the directory at rel and of everything under it: the directories at once, the deepest first, and the files after the window.
func (w *Watcher) removeDir(rel string) {
	var dirs []string
	deadline := time.Now().Add(atomicWindow)
	for p, e := range w.known {
		if p != rel && !strings.HasPrefix(p, rel+"/") {
			continue
		}
		delete(w.known, p)
		if e.dir {
			dirs = append(dirs, p)
		} else {
			w.unlinks[p] = deadline
		}
	}
	for p := range w.adds {
		if strings.HasPrefix(p, rel+"/") {
			delete(w.adds, p)
		}
	}
	slices.SortFunc(dirs, func(a, b string) int {
		return strings.Compare(b, a)
	})
	for _, d := range dirs {
		// The operating system may have dropped the watch already.
		_ = w.fsw.Remove(w.abs(d))
		w.emit(UnlinkDir, d)
	}
}

// addTree watches the directory at rel and every directory under it the matcher keeps, and reports each as added, with the files the matcher keeps, as they are found.
// A directory that can't be read or watched fails the walk at the start, and is left out later.
func (w *Watcher) addTree(rel string, starting bool) error {
	return filepath.WalkDir(w.abs(rel), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if starting {
				return err
			}
			return nil
		}
		r, ok := w.rel(p)
		if !ok || editorTemporary.MatchString(r) {
			return nil
		}
		if _, ok := w.known[r]; ok && r != rel {
			// Reported already, by an earlier event.
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if r != "" && w.matcher.IgnoreDir(r) {
				return filepath.SkipDir
			}
			if err := w.fsw.Add(p); err != nil {
				if starting {
					return err
				}
				return filepath.SkipDir
			}
			w.known[r] = entry{dir: true}
			w.emit(AddDir, r)
			return nil
		}
		if w.matcher.IgnoreFile(r) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		delete(w.adds, r)
		if _, ok := w.unlinks[r]; ok {
			delete(w.unlinks, r)
			w.known[r] = fileEntry(info)
			w.change(r)
			return nil
		}
		w.known[r] = fileEntry(info)
		w.emit(Add, r)
		return nil
	})
}

func (w *Watcher) emit(op Op, rel string) {
	w.queue = append(w.queue, Event{Op: op, Path: filepath.FromSlash(rel)})
}

// rel returns p relative to the root, "/"-separated, and reports whether p is under the root or is the root.
func (w *Watcher) rel(p string) (string, bool) {
	r, err := filepath.Rel(w.root, p)
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", false
	}
	if r == "." {
		return "", true
	}
	return filepath.ToSlash(r), true
}

func (w *Watcher) abs(rel string) string {
	return filepath.Join(w.root, filepath.FromSlash(rel))
}

func fileEntry(info fs.FileInfo) entry {
	return entry{size: info.Size(), modTime: info.ModTime()}
}
