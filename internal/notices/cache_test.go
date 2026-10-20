// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package notices

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// fakeSource returns its notices, or its error, and counts the calls.
type fakeSource struct {
	notices []Notice
	err     error
	calls   int
}

func (s *fakeSource) Fetch(context.Context) ([]Notice, error) {
	s.calls++
	return s.notices, s.err
}

func newCache(t *testing.T, file string, src Source) (*Cache, *toolkittest.Recorder) {
	t.Helper()
	h, r := testIO()
	return &Cache{IO: h, File: file, Source: src}, r
}

func fetch(t *testing.T, c *Cache) []int {
	t.Helper()
	got, err := c.Fetch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var out []int
	for _, n := range got {
		out = append(out, n.IssueNumber)
	}
	return out
}

func cacheFile(t *testing.T, expiration int64, notices ...string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "notices.json")
	writeTestJSON(t, file, fmt.Sprintf(`{"expiration": %d, "notices": [%s]}`, expiration, strings.Join(notices, ",")))
	return file
}

func debugTexts(r *toolkittest.Recorder) []string {
	var out []string
	for _, m := range r.Messages() {
		if m.Level == iohost.LevelDebug {
			out = append(out, m.Text)
		}
	}
	return out
}

// Ported from upstream's CachedDataSource tests.
func TestCache(t *testing.T) {
	fresh := time.Now().Add(10 * time.Second).UnixMilli()
	t.Run("empty file", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "notices.json")
		writeTestJSON(t, file, "")
		c, r := newCache(t, file, &fakeSource{notices: notices(t, multipleNotice)})
		if got := fetch(t, c); !reflect.DeepEqual(got, []int{17061}) {
			t.Errorf("Fetch = %v, want the source's", got)
		}
		if d := debugTexts(r); len(d) != 1 || !strings.HasPrefix(d[0], "Failed to load notices from cache: ") {
			t.Errorf("debug messages = %q, want the failure to load", d)
		}
	})
	t.Run("fresh", func(t *testing.T) {
		file := cacheFile(t, fresh, basicNotice)
		src := &fakeSource{notices: notices(t, multipleNotice)}
		c, r := newCache(t, file, src)
		if got := fetch(t, c); !reflect.DeepEqual(got, []int{16603}) || src.calls != 0 {
			t.Errorf("Fetch = %v after %d calls, want the cached notice and no call", got, src.calls)
		}
		if d := debugTexts(r); !reflect.DeepEqual(d, []string{"Reading cached notices from " + file}) {
			t.Errorf("debug messages = %q", d)
		}
	})
	t.Run("expired", func(t *testing.T) {
		c, _ := newCache(t, cacheFile(t, 0, basicNotice), &fakeSource{notices: notices(t, multipleNotice)})
		if got := fetch(t, c); !reflect.DeepEqual(got, []int{17061}) {
			t.Errorf("Fetch = %v, want the source's", got)
		}
	})
	t.Run("missing file", func(t *testing.T) {
		c, r := newCache(t, filepath.Join(t.TempDir(), "does-not-exist.json"), &fakeSource{notices: notices(t, multipleNotice)})
		if got := fetch(t, c); !reflect.DeepEqual(got, []int{17061}) {
			t.Errorf("Fetch = %v, want the source's", got)
		}
		if msgs := r.Messages(); len(msgs) != 0 {
			t.Errorf("messages = %+v, want none", msgs)
		}
	})
	t.Run("forced", func(t *testing.T) {
		c, _ := newCache(t, cacheFile(t, fresh, basicNotice), &fakeSource{notices: notices(t, multipleNotice)})
		c.Force = true
		if got := fetch(t, c); !reflect.DeepEqual(got, []int{17061}) {
			t.Errorf("Fetch = %v, want the source's", got)
		}
	})
	t.Run("source error is the cause", func(t *testing.T) {
		cause := errors.New("fetching failed")
		file := cacheFile(t, 0, basicNotice)
		c, r := newCache(t, file, &fakeSource{err: cause})
		c.Force = true
		_, err := c.Fetch(t.Context())
		wantCode(t, err, "NoticesFetchFailed", "Failed to load CDK notices. Please try again later.")
		if !errors.Is(err, cause) {
			t.Errorf("error = %v, want it to wrap the source's", err)
		}
		if d := debugTexts(r); !reflect.DeepEqual(d, []string{"Could not refresh notices: fetching failed"}) {
			t.Errorf("debug messages = %q", d)
		}
	})
	t.Run("unreadable notice", func(t *testing.T) {
		c, r := newCache(t, cacheFile(t, fresh, `{"issueNumber": "x"}`), &fakeSource{notices: notices(t, multipleNotice)})
		if got := fetch(t, c); !reflect.DeepEqual(got, []int{17061}) {
			t.Errorf("Fetch = %v, want the source's", got)
		}
		if d := debugTexts(r); len(d) != 1 || !strings.HasPrefix(d[0], "Failed to load notices from cache: ") {
			t.Errorf("debug messages = %q, want the failure to load", d)
		}
	})
}

// Ported from upstream's cached-data-source.test.ts.
func TestCacheSave(t *testing.T) {
	raw := `{"title": "Test Notice", "unknown": {"b": 1.0, "2": [true]}}`
	file := filepath.Join(t.TempDir(), "nonexistent-dir", "cache.json")
	c, _ := newCache(t, file, &fakeSource{notices: notices(t, raw)})
	synctest.Test(t, func(t *testing.T) {
		fetch(t, c)
		b, err := os.ReadFile(file)
		// The notice is written as JSON.stringify writes what it received: every field kept, in JavaScript's order and number form.
		want := fmt.Sprintf(`{"expiration":%d,"notices":[{"title":"Test Notice","unknown":{"2":[true],"b":1}}]}`+"\n", time.Now().Add(time.Hour).UnixMilli())
		if err != nil || string(b) != want {
			t.Errorf("cache file = %q, %v; want %q", b, err, want)
		}

		// The same code reads the file back, with the unknown field kept.
		c.Source = &fakeSource{err: errors.New("unused")}
		got, err := c.Fetch(t.Context())
		if err != nil || len(got) != 1 || got[0].Title != "Test Notice" || !strings.Contains(string(got[0].Raw), `"unknown"`) {
			t.Errorf("Fetch from the file = %+v, %v; want the notice with its unknown field", got, err)
		}
	})

	// A directory that can't be made is a debug message, and the notices are still returned.
	parent := filepath.Join(t.TempDir(), "file")
	writeTestJSON(t, parent, "")
	c, r := newCache(t, filepath.Join(parent, "cache.json"), &fakeSource{notices: notices(t, raw)})
	if got := fetch(t, c); len(got) != 1 {
		t.Errorf("Fetch = %v, want the source's notice", got)
	}
	if d := debugTexts(r); len(d) != 1 || !strings.HasPrefix(d[0], "Failed to store notices in the cache: ") {
		t.Errorf("debug messages = %q, want the failure to store", d)
	}
}

// M.7-D5: without a file, nothing is written and every fetch asks the source.
func TestCacheWithoutFile(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	src := &fakeSource{notices: notices(t, basicNotice)}
	c, r := newCache(t, "", src)
	fetch(t, c)
	fetch(t, c)
	src.err = errors.New("down")
	if _, err := c.Fetch(t.Context()); !errors.Is(err, src.err) {
		t.Errorf("Fetch = %v, want the source's error", err)
	}
	if src.calls != 3 {
		t.Errorf("source called %d times, want 3", src.calls)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("files written: %v", entries)
	}
	if d := debugTexts(r); !reflect.DeepEqual(d, []string{"Could not refresh notices: down"}) {
		t.Errorf("debug messages = %q", d)
	}
}

// The time-to-live rules: an hour after a success, and a minute of no notices after a failure, replacing what was cached (M.7-D7).
func TestCacheTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "notices.json")
		src := &fakeSource{notices: notices(t, basicNotice)}
		c, _ := newCache(t, file, src)
		check := func(want []int, wantCalls int) {
			t.Helper()
			got, _ := c.Fetch(t.Context())
			var issues []int
			for _, n := range got {
				issues = append(issues, n.IssueNumber)
			}
			if !reflect.DeepEqual(issues, want) || src.calls != wantCalls {
				t.Errorf("at %v: Fetch = %v after %d calls, want %v after %d", time.Now().UTC(), issues, src.calls, want, wantCalls)
			}
		}
		check([]int{16603}, 1)
		time.Sleep(time.Hour)
		check([]int{16603}, 1)
		time.Sleep(time.Millisecond)
		src.err = errors.New("down")
		check(nil, 2)
		b, err := os.ReadFile(file)
		if want := fmt.Sprintf(`{"expiration":%d,"notices":[]}`+"\n", time.Now().Add(time.Minute).UnixMilli()); err != nil || string(b) != want {
			t.Errorf("cache file after a failure = %q, %v; want %q", b, err, want)
		}
		src.err = nil
		time.Sleep(time.Minute)
		check(nil, 2)
		time.Sleep(time.Millisecond)
		check([]int{16603}, 3)
	})
}

// M.7-D11: a cancelled fetch leaves the cache as it was, and fails with the context's error.
func TestCacheCancelled(t *testing.T) {
	file := cacheFile(t, 0, basicNotice)
	before, _ := os.ReadFile(file)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c, r := newCache(t, file, &fakeSource{err: fmt.Errorf("fetching: %w", context.Canceled)})
	_, err := c.Fetch(ctx)
	if !errors.Is(err, context.Canceled) || errors.Is(err, &cdkerr.Error{}) {
		t.Errorf("Fetch = %v, want the context's error alone", err)
	}
	if after, _ := os.ReadFile(file); string(after) != string(before) {
		t.Errorf("cache file = %s, want it unchanged: %s", after, before)
	}
	if msgs := r.Messages(); len(msgs) != 0 {
		t.Errorf("messages = %+v, want none", msgs)
	}
}

// failingHost fails every message whose text starts with prefix.
type failingHost struct {
	toolkittest.Recorder
	prefix string
}

var errHost = errors.New("host failed")

func (h *failingHost) Notify(ctx context.Context, msg iohost.Message) error {
	if strings.HasPrefix(msg.Text, h.prefix) {
		return errHost
	}
	return h.Recorder.Notify(ctx, msg)
}

// Every debug message the cache sends fails the fetch when the host fails it.
func TestCacheHostError(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "file")
	writeTestJSON(t, parent, "")
	for _, c := range []struct {
		prefix string
		file   string
		src    *fakeSource
	}{
		{"Reading cached notices", cacheFile(t, time.Now().Add(time.Minute).UnixMilli(), basicNotice), &fakeSource{}},
		{"Failed to load", cacheFile(t, 0, `{"issueNumber": "x"}`), &fakeSource{}},
		{"Could not refresh", "", &fakeSource{err: errors.New("down")}},
		{"Failed to store", filepath.Join(parent, "notices.json"), &fakeSource{notices: notices(t, basicNotice)}},
		{"Failed to store", filepath.Join(parent, "notices.json"), &fakeSource{err: errors.New("down")}},
	} {
		cache := &Cache{IO: iohelper.New(&failingHost{prefix: c.prefix}, iohost.ActionNotices), File: c.file, Source: c.src}
		if _, err := cache.Fetch(t.Context()); err != errHost {
			t.Errorf("failing %q, source error %v: Fetch = %v, want the host's error", c.prefix, c.src.err, err)
		}
	}
}
