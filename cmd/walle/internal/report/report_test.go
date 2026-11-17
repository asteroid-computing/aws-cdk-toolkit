// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"bytes"
	"encoding/json/v2"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// TestMain fixes the pin the tests' made-up releases and goldens follow, toolkit-lib 1.42.0 at aws-cdk-cli@00fb6f6 with CLI 2.1143.0, whatever the real pin is.
func TestMain(m *testing.M) {
	pinnedCommit, pinnedVersion, pinnedCLI = "00fb6f633ebd6f4693afd4bc2e1519d6b53e0091", "1.42.0", "2.1143.0"
	os.Exit(m.Run())
}

var update = flag.Bool("update", false, "rewrite the golden issue bodies in testdata")

func rel(tag, commit string) release {
	return release{Tag: tag, Commit: commit, HTMLURL: "https://github.com/aws/aws-cdk-cli/releases/tag/" + tag, Body: "\n## [" + tag + "](https://example.com) (2026-10-01)\n"}
}

func TestReleaseSets(t *testing.T) {
	draft, pre := rel("@aws-cdk/toolkit-lib@v1.44.0", "d"), rel("@aws-cdk/toolkit-lib@v1.43.1-rc.1", "p")
	draft.Draft, pre.Prerelease = true, true
	all := []release{
		rel("aws-cdk@v2.1150.0", "c10"),
		rel("@aws-cdk/toolkit-lib@v1.42.10", "c10"),
		rel("@aws-cdk/cloud-assembly-schema@v55.1.0", "c10"),
		draft,
		pre,
		rel("@aws-cdk/toolkit-lib@v1.42.9", "c9"),
		rel("@aws-cdk/integ-runner@v2.205.9", "c9"),
		rel("@aws-cdk/toolkit-lib@vnot.a.version", "x"),
		rel("aws-cdk@v2.1144.0", "c1"),
		rel("@aws-cdk/toolkit-lib@v1.42.1", "c1"),
		rel("@aws-cdk/toolkit-lib@v1.42.0", "c0"),
		rel("@aws-cdk/toolkit-lib@v1.41.1", "cx"),
		rel("cdk@v2.1150.0", "c10"),
	}
	var got []string
	for _, s := range releaseSets(all, "1.42.0") {
		got = append(got, fmt.Sprintf("%s cli=%s schema=%s", s.version, s.cli, s.schema))
	}
	want := []string{"1.42.1 cli=2.1144.0 schema=", "1.42.9 cli= schema=", "1.42.10 cli=2.1150.0 schema=55.1.0"}
	if !slices.Equal(got, want) {
		t.Errorf("releaseSets =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestReportedVersions(t *testing.T) {
	got := reportedVersions([]issue{
		{Number: 1, Title: "Upstream toolkit-lib 1.42.1 (CLI 2.1144.0, schema package 54.26.0)"},
		{Number: 2, Title: "Upstream toolkit-lib 1.42.2"},
		{Number: 3, Title: "Upstream toolkit-lib 1.42.3x"},
		{Number: 4, Title: "Re: Upstream toolkit-lib 1.42.4"},
		{Number: 5, Title: "Upstream toolkit-lib v1.42.5"},
	})
	if len(got) != 2 || got["1.42.1"].Number != 1 || got["1.42.2"].Number != 2 {
		t.Errorf("reportedVersions = %v, want 1.42.1 → #1 and 1.42.2 → #2", got)
	}
}

func TestPick(t *testing.T) {
	sets := releaseSets([]release{rel("@aws-cdk/toolkit-lib@v1.42.1", "1"), rel("@aws-cdk/toolkit-lib@v1.42.2", "2"), rel("@aws-cdk/toolkit-lib@v1.43.0", "3"), rel("@aws-cdk/toolkit-lib@v1.43.1", "4")}, "1.42.0")
	tests := []struct {
		reported []string
		tag      string
		want     []int
	}{
		{nil, "", []int{0, 1, 2, 3}},
		{[]string{"1.42.1"}, "", []int{1, 2, 3}},
		// The newest reported release is where reporting starts, so an older gap stays a gap.
		{[]string{"1.43.0"}, "", []int{3}},
		{[]string{"1.42.1", "1.43.1"}, "", nil},
		// A reported version above every release, such as one from a hand-made issue, reports nothing.
		{[]string{"9.0.0"}, "", nil},
		{[]string{"1.42.1", "1.43.1"}, "@aws-cdk/toolkit-lib@v1.42.1", []int{0}},
		{nil, "@aws-cdk/toolkit-lib@v1.43.0", []int{2}},
	}
	for _, tt := range tests {
		reported := map[string]issue{}
		for _, v := range tt.reported {
			reported[v] = issue{Title: "Upstream toolkit-lib " + v}
		}
		got, err := pick(sets, reported, tt.tag)
		if err != nil || !slices.Equal(got, tt.want) {
			t.Errorf("pick(reported %v, tag %q) = %v, %v; want %v", tt.reported, tt.tag, got, err, tt.want)
		}
	}
	for _, tag := range []string{"@aws-cdk/toolkit-lib@v1.42.0", "@aws-cdk/toolkit-lib@v9.9.9", "aws-cdk@v2.1144.0"} {
		if _, err := pick(sets, nil, tag); err == nil {
			t.Errorf("pick(%q) succeeded, want an error", tag)
		}
	}
}

// fakeGitHub serves the parts of GitHub's API the report uses, and codeload's tarballs from a second server, recording what is asked of each.
type fakeGitHub struct {
	t        *testing.T
	api      *httptest.Server
	codeload *httptest.Server
	tarballs map[string]tree // by the name codeload serves them under
	issues   []map[string]any

	mu        sync.Mutex
	calls     []string // the API's writes, and the pages and tarballs read
	authed    []string // every request path that carried a token, on either server
	nextIssue int
}

func newFakeGitHub(t *testing.T, tarballs map[string]tree, issues []map[string]any) *fakeGitHub {
	f := &fakeGitHub{t: t, tarballs: tarballs, issues: issues, nextIssue: 10}
	f.codeload = httptest.NewServer(http.HandlerFunc(f.serveCodeload))
	f.api = httptest.NewServer(http.HandlerFunc(f.serveAPI))
	t.Cleanup(f.api.Close)
	t.Cleanup(f.codeload.Close)
	return f
}

func (f *fakeGitHub) record(r *http.Request, call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "" {
		f.authed = append(f.authed, r.URL.Path)
	}
	if call != "" {
		f.calls = append(f.calls, call)
	}
}

func (f *fakeGitHub) serveCodeload(w http.ResponseWriter, r *http.Request) {
	name, _ := strings.CutPrefix(r.URL.Path, "/tar/")
	f.record(r, "tarball "+name)
	tr, ok := f.tarballs[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Write(tr.tarball(f.t))
}

// releases is the fake's release list, newest first, in two pages; the third page holds only older releases, and asking for it is an error.
func (f *fakeGitHub) releases() [][]release {
	tb := func(r release) release {
		r.TarballURL = f.api.URL + "/repos/aws/aws-cdk-cli/tarball/" + r.Tag
		return r
	}
	notWatched := tb(rel("@aws-cdk/toolkit-lib@v1.42.2", "c2"))
	notWatched.Body = ""
	return [][]release{
		{
			tb(rel("cdk@v2.1146.0", "c3")),
			tb(rel("aws-cdk@v2.1146.0", "c3")),
			tb(rel("@aws-cdk/toolkit-lib@v1.43.0", "c3")),
			tb(rel("@aws-cdk/cloud-assembly-schema@v55.0.0", "c3")),
			tb(rel("@aws-cdk/integ-runner@v2.206.0", "c3")),
			tb(rel("aws-cdk@v2.1145.0", "c2")),
			notWatched,
		},
		{
			tb(rel("aws-cdk@v2.1144.0", "c1")),
			tb(rel("@aws-cdk/toolkit-lib@v1.42.1", "c1")),
			tb(rel("@aws-cdk/cloud-assembly-schema@v54.26.0", "c1")),
			tb(rel("aws-cdk@v2.1143.0", "c0")),
			tb(rel("@aws-cdk/toolkit-lib@v1.42.0", "c0")),
		},
		{
			tb(rel("@aws-cdk/toolkit-lib@v1.41.1", "cx")),
		},
	}
}

func (f *fakeGitHub) serveAPI(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	page := r.URL.Query().Get("page")
	writeJSON := func(v any, next string) {
		if next != "" {
			w.Header().Set("Link", `<`+f.api.URL+path+"?"+next+`>; rel="next", <`+f.api.URL+path+`?page=9>; rel="last"`)
		}
		b, err := json.Marshal(v)
		if err != nil {
			f.t.Error(err)
		}
		w.Write(b)
	}
	switch {
	case r.Method == http.MethodGet && path == "/repos/aws/aws-cdk-cli/releases":
		f.record(r, "releases page "+page)
		pages := f.releases()
		switch page {
		case "":
			writeJSON(pages[0], "per_page=100&page=2")
		case "2":
			writeJSON(pages[1], "per_page=100&page=3")
		default:
			f.t.Errorf("listed releases page %s, past the pin", page)
			writeJSON(pages[2], "")
		}
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/aws/aws-cdk-cli/tarball/"):
		f.record(r, "")
		tag := strings.TrimPrefix(path, "/repos/aws/aws-cdk-cli/tarball/")
		http.Redirect(w, r, f.codeload.URL+"/tar/"+tag, http.StatusFound)
	case r.Method == http.MethodGet && path == "/repos/o/r/issues":
		f.record(r, "")
		if q := r.URL.Query(); q.Get("labels") != Label || q.Get("state") != "all" {
			f.t.Errorf("issues listed with %v, want label %s and state all", q, Label)
		}
		if page == "" {
			writeJSON(f.issues, r.URL.RawQuery+"&page=2")
		} else {
			writeJSON([]any{}, "")
		}
	case r.Method == http.MethodPost && path == "/repos/o/r/issues":
		var in struct {
			Title  string   `json:"title"`
			Body   string   `json:"body"`
			Labels []string `json:"labels"`
		}
		if err := json.UnmarshalRead(r.Body, &in); err != nil {
			f.t.Error(err)
		}
		f.mu.Lock()
		n := f.nextIssue
		f.nextIssue++
		f.mu.Unlock()
		f.record(r, fmt.Sprintf("create #%d %q %v (%d bytes)", n, in.Title, in.Labels, len(in.Body)))
		w.WriteHeader(http.StatusCreated)
		writeJSON(map[string]any{"number": n, "title": in.Title, "html_url": fmt.Sprintf("https://github.com/o/r/issues/%d", n)}, "")
	case r.Method == http.MethodPatch && strings.HasPrefix(path, "/repos/o/r/issues/"):
		b, _ := io.ReadAll(r.Body)
		var in map[string]string
		if err := json.Unmarshal(b, &in); err != nil {
			f.t.Error(err)
		}
		f.record(r, fmt.Sprintf("update #%s state=%s reason=%s", strings.TrimPrefix(path, "/repos/o/r/issues/"), in["state"], in["state_reason"]))
		writeJSON(map[string]any{}, "")
	default:
		f.t.Errorf("unexpected %s %s", r.Method, r.URL)
		http.NotFound(w, r)
	}
}

// releaseTrees are the synthetic trees of the fake's releases: 1.42.1 changes only tests, 1.42.2 only what isn't watched, and 1.43.0 every watched area.
func releaseTrees() map[string]tree {
	t1 := base.with(toolkitLib+"test/actions/deploy.test.ts", "test('deploys again', () => {});\n")
	t2 := t1.with("packages/aws-cdk/lib/cli/cli.ts", "export async function exec(args) {}\n", yarnLock, yarnLockFile("0.1.212", "2.6.0", "1.2.0"))
	t3 := watchedTree.with("packages/aws-cdk/lib/cli/cli.ts", "export async function exec(args) {}\n")
	return map[string]tree{
		"pin":                          base,
		"@aws-cdk/toolkit-lib@v1.42.1": t1,
		"@aws-cdk/toolkit-lib@v1.42.2": t2,
		"@aws-cdk/toolkit-lib@v1.43.0": t3,
	}
}

func runReport(t *testing.T, f *fakeGitHub, o Options) (string, string, error) {
	t.Helper()
	var out, log bytes.Buffer
	o.API, o.Repo, o.PinTarball, o.Out, o.Log = f.api.URL, "o/r", f.codeload.URL+"/tar/pin", &out, &log
	err := Run(t.Context(), o)
	return out.String(), log.String(), err
}

func TestRunOpensIssues(t *testing.T) {
	f := newFakeGitHub(t, releaseTrees(), []map[string]any{
		{"number": 5, "title": "Upstream toolkit-lib 1.42.1 (CLI 2.1144.0, schema package 54.26.0)", "state": "closed", "html_url": "https://github.com/o/r/issues/5"},
		// A pull request's title is not a report, though the issues endpoint lists it.
		{"number": 6, "title": "Upstream toolkit-lib 1.43.0", "state": "open", "pull_request": map[string]any{"url": "x"}},
		{"number": 7, "title": "Something else", "state": "open"},
	})
	out, log, err := runReport(t, f, Options{Token: "secret", Open: true})
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, log)
	}
	want := []string{
		"releases page ",
		"releases page 2",
		"tarball @aws-cdk/toolkit-lib@v1.42.1",
		"tarball @aws-cdk/toolkit-lib@v1.42.2",
		`create #10 "Upstream toolkit-lib 1.42.2 (CLI 2.1145.0)" [upstream-release] (` + fmt.Sprint(len(issueBody(t, out, 0))) + ` bytes)`,
		"update #10 state=closed reason=completed",
		"tarball @aws-cdk/toolkit-lib@v1.43.0",
		`create #11 "Upstream toolkit-lib 1.43.0 (CLI 2.1146.0, schema package 55.0.0)" [upstream-release] (` + fmt.Sprint(len(issueBody(t, out, 1))) + ` bytes)`,
	}
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls =\n%s\nwant\n%s", strings.Join(f.calls, "\n"), strings.Join(want, "\n"))
	}
	for _, p := range f.authed {
		if strings.HasPrefix(p, "/tar/") {
			t.Errorf("the token was sent to codeload, for %s", p)
		}
	}
	if !slices.Contains(f.authed, "/repos/o/r/issues") || !slices.Contains(f.authed, "/repos/aws/aws-cdk-cli/releases") {
		t.Errorf("the token was not sent to the API: %v", f.authed)
	}
	if !strings.Contains(log, "opened https://github.com/o/r/issues/10, closed, since nothing watched changed") {
		t.Errorf("log doesn't say #10 was opened closed:\n%s", log)
	}
	body := issueBody(t, out, 0)
	for _, s := range []string{"compared with `@aws-cdk/toolkit-lib@v1.42.1`", "is 2 releases behind", "**Nothing in the watched areas changed**, so this issue is opened closed; 1 file changed elsewhere.", "The release has no changelog."} {
		if !strings.Contains(body, s) {
			t.Errorf("1.42.2's body lacks %q:\n%s", s, body)
		}
	}
	golden(t, "report-1.43.0.golden", issueBody(t, out, 1))
}

// issueBody returns the body of the nth issue printed in out.
func issueBody(t *testing.T, out string, n int) string {
	t.Helper()
	parts := strings.Split(out, "\n# Upstream toolkit-lib ")
	if n >= len(parts) {
		t.Fatalf("no issue %d in the output:\n%s", n, out)
	}
	_, body, _ := strings.Cut(parts[n], "\n\n")
	return body
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v; run go test -update", err)
	}
	if got != string(want) {
		t.Errorf("the body differs from %s; run go test -update and review the diff:\n%s", path, got)
	}
}

func TestRunPrintsOnly(t *testing.T) {
	f := newFakeGitHub(t, releaseTrees(), []map[string]any{})
	out, log, err := runReport(t, f, Options{})
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, log)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "create") || strings.HasPrefix(c, "update") {
			t.Errorf("printing only wrote to GitHub: %s", c)
		}
	}
	if len(f.authed) != 0 {
		t.Errorf("a token was sent without one being given: %v", f.authed)
	}
	if n := strings.Count(out, "# Upstream toolkit-lib "); n != 3 {
		t.Errorf("printed %d issues, want 3:\n%s", n, out)
	}
	// The first release after the pin is compared with the pinned commit, and the tarballs are each downloaded once.
	if !slices.Equal(f.calls[2:], []string{"tarball pin", "tarball @aws-cdk/toolkit-lib@v1.42.1", "tarball @aws-cdk/toolkit-lib@v1.42.2", "tarball @aws-cdk/toolkit-lib@v1.43.0"}) {
		t.Errorf("calls = %v", f.calls)
	}
	first := issueBody(t, out, 0)
	if !strings.Contains(first, "compared with the pinned commit `"+pinnedCommit[:12]+"`") || !strings.Contains(first, "is 1 release behind") {
		t.Errorf("1.42.1's body doesn't compare with the pin:\n%s", first)
	}
	if got := strings.Count(log, "pass --open-issues to open it"); got != 3 {
		t.Errorf("log names %d issues it would open, want 3:\n%s", got, log)
	}
}

func TestRunRelease(t *testing.T) {
	f := newFakeGitHub(t, releaseTrees(), []map[string]any{
		{"number": 5, "title": "Upstream toolkit-lib 1.43.0 (CLI 2.1146.0, schema package 55.0.0)", "state": "open", "html_url": "https://github.com/o/r/issues/5"},
	})
	// An explicit release is reported even when it is older than the newest one reported, and compared with the pin when it is the first.
	out, log, err := runReport(t, f, Options{Release: "@aws-cdk/toolkit-lib@v1.42.1", Token: "t", Open: true})
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, log)
	}
	if !strings.HasPrefix(out, "# Upstream toolkit-lib 1.42.1 (CLI 2.1144.0, schema package 54.26.0)\n\n") {
		t.Errorf("out = %s", out)
	}
	if !slices.Contains(f.calls, `update #10 state=closed reason=completed`) || !slices.Contains(f.calls, "tarball pin") {
		t.Errorf("calls = %v, want 1.42.1 compared with the pin and opened closed", f.calls)
	}

	// An explicit release already reported is printed, but not opened again.
	f = newFakeGitHub(t, releaseTrees(), []map[string]any{
		{"number": 5, "title": "Upstream toolkit-lib 1.43.0 (CLI 2.1146.0, schema package 55.0.0)", "state": "open", "html_url": "https://github.com/o/r/issues/5"},
	})
	out, log, err = runReport(t, f, Options{Release: "@aws-cdk/toolkit-lib@v1.43.0", Token: "t", Open: true})
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, log)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "create") {
			t.Errorf("reopened a reported release: %s", c)
		}
	}
	if !strings.Contains(out, "# Upstream toolkit-lib 1.43.0") || !strings.Contains(log, "already reported in https://github.com/o/r/issues/5") {
		t.Errorf("out = %s\nlog = %s", out, log)
	}

	// Nothing new to report is not an error.
	_, log, err = runReport(t, f, Options{})
	if err != nil || !strings.Contains(log, "no toolkit-lib release after 1.43.0 to report") {
		t.Errorf("Run = %v, log:\n%s", err, log)
	}
}

func TestRunErrors(t *testing.T) {
	f := newFakeGitHub(t, releaseTrees(), []map[string]any{})
	if _, _, err := runReport(t, f, Options{Open: true}); err == nil || !strings.Contains(err.Error(), "GITHUB_TOKEN") {
		t.Errorf("opening issues without a token: %v", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("calls = %v, want none before the token is checked", f.calls)
	}
	delete(f.tarballs, "@aws-cdk/toolkit-lib@v1.42.2")
	if _, _, err := runReport(t, f, Options{}); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("a missing tarball: %v", err)
	}
}

func TestBodyLimit(t *testing.T) {
	big := strings.Repeat("export const x = 1;\n", 2000)
	bigger := strings.Repeat("export const y = 2;\n", 3000)
	next := base.with(toolkitLib+"lib/actions/big.ts", big, toolkitLib+"lib/toolkit/bigger.ts", bigger, toolkitLib+"lib/payloads/small.ts", "export {}\n")
	e := &entry{set: releaseSet{release: rel("@aws-cdk/toolkit-lib@v1.42.1", "c1"), version: "1.42.1"}, prevName: "the pin", prevRef: "abc", behind: 1, changes: compare(base.snapshot(t), next.snapshot(t))}
	body := e.body("o/r")
	if len(body) > maxBody {
		t.Errorf("body is %d bytes, over %d", len(body), maxBody)
	}
	if strings.Contains(body, "+export const y = 2;") {
		t.Error("the longest diff was kept")
	}
	if !strings.Contains(body, "+export const x = 1;") || !strings.Contains(body, "+export {}") {
		t.Error("a diff that fits was left out")
	}
	if n := strings.Count(body, "Left out to fit GitHub's limit"); n != 1 {
		t.Errorf("%d diffs left out, want 1", n)
	}
	// A diff holding a code fence gets a longer fence.
	e.changes = compare(base.snapshot(t), base.with(toolkitLib+"lib/payloads/doc.ts", "/**\n * ```ts\n * x\n * ```\n */\n").snapshot(t))
	if body := e.body("o/r"); !strings.Contains(body, "````diff\n") {
		t.Errorf("no longer fence around a diff holding one:\n%s", body)
	}
}
