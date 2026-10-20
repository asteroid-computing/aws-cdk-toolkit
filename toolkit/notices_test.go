// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The notices upstream's notices.test.ts uses.
const (
	basicBootstrapNotice = `{"title": "Exccessive permissions on file asset publishing role", "issueNumber": 16600, "overview": "FilePublishingRoleDefaultPolicy has too many permissions in {resolve:ENVIRONMENTS}", "components": [{"name": "bootstrap", "version": "<25"}], "schemaVersion": "1"}`
	bootstrapNoticeV10   = `{"title": "Bootstrap version 10 is no good", "issueNumber": 16600, "overview": "overview", "components": [{"name": "bootstrap", "version": "=10"}], "schemaVersion": "1"}`
	bootstrapNoticeV11   = `{"title": "Bootstrap version 11 is no good", "issueNumber": 16600, "overview": "overview", "components": [{"name": "bootstrap", "version": "=11"}], "schemaVersion": "1"}`
	basicNotice          = `{"title": "Toggling off auto_delete_objects for Bucket empties the bucket", "issueNumber": 16603, "overview": "If a stack is deployed with an S3 bucket with auto_delete_objects=True, and then re-deployed with auto_delete_objects=False, all the objects in the bucket will be deleted.", "components": [{"name": "cli", "version": "<=1.126.0"}], "schemaVersion": "1"}`
	basicWarningNotice   = `{"title": "Toggling off auto_delete_objects for Bucket empties the bucket", "issueNumber": 16603, "overview": "If a stack is deployed with an S3 bucket with auto_delete_objects=True, and then re-deployed with auto_delete_objects=False, all the objects in the bucket will be deleted.", "components": [{"name": "cli", "version": "<=1.126.0"}], "schemaVersion": "1", "severity": "warning"}`
	basicErrorNotice     = `{"title": "Toggling off auto_delete_objects for Bucket empties the bucket", "issueNumber": 16603, "overview": "If a stack is deployed with an S3 bucket with auto_delete_objects=True, and then re-deployed with auto_delete_objects=False, all the objects in the bucket will be deleted.", "components": [{"name": "cli", "version": "<=1.126.0"}], "schemaVersion": "1", "severity": "error"}`
	multipleNotice       = `{"title": "Error when building EKS cluster with monocdk import", "issueNumber": 17061, "overview": "When using monocdk/aws-eks to build a stack containing an EKS cluster, error is thrown about missing lambda-layer-node-proxy-agent/layer/package.json.", "components": [{"name": "cli", "version": "<1.130.0 >=1.126.0"}], "schemaVersion": "1"}`
)

// The formatted texts of basicNotice and multipleNotice, from upstream's inline snapshots.
const (
	basicNoticeText    = "16603\tToggling off auto_delete_objects for Bucket empties the bucket\n\n\tOverview: If a stack is deployed with an S3 bucket with\n\t          auto_delete_objects=True, and then re-deployed with\n\t          auto_delete_objects=False, all the objects in the bucket\n\t          will be deleted.\n\n\tAffected versions: cli: <=1.126.0\n\n\tMore information at: https://github.com/aws/aws-cdk/issues/16603\n"
	multipleNoticeText = "17061\tError when building EKS cluster with monocdk import\n\n\tOverview: When using monocdk/aws-eks to build a stack containing an\n\t          EKS cluster, error is thrown about missing\n\t          lambda-layer-node-proxy-agent/layer/package.json.\n\n\tAffected versions: cli: <1.130.0 >=1.126.0\n\n\tMore information at: https://github.com/aws/aws-cdk/issues/17061\n"
	footer16603        = `If you don't want to see a notice anymore, use "cdk acknowledge <id>". For example, "cdk acknowledge 16603".`
)

// noticesServer is an httptest stand-in for the notices website, serving the given notices.
type noticesServer struct {
	*httptest.Server
	status int
	body   string
	gets   atomic.Int32
}

func newNoticesServer(t *testing.T, notices ...string) *noticesServer {
	t.Helper()
	s := &noticesServer{status: http.StatusOK, body: `{"notices": [` + strings.Join(notices, ", ") + `]}`}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			return
		}
		s.gets.Add(1)
		w.WriteHeader(s.status)
		io.WriteString(w, s.body)
	}))
	t.Cleanup(s.Close)
	return s
}

// options returns notices options that fetch from the server, with acknowledged as the acknowledged issue numbers.
func (s *noticesServer) options(host iohost.Host, cliVersion string, acknowledged ...string) NoticesOptions {
	ctx := MemoryContext(nil)
	if len(acknowledged) > 0 {
		ctx = MemoryContext(map[string]jsontext.Value{"acknowledged-issue-numbers": jsontext.Value("[" + strings.Join(acknowledged, ",") + "]")})
	}
	return NoticesOptions{Host: host, Context: ctx, CLIVersion: cliVersion, URL: s.URL + "/notices.json", HTTPClient: s.Client()}
}

func newNotices(t *testing.T, opts NoticesOptions) *Notices {
	t.Helper()
	n, err := NewNotices(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// refreshed returns notices refreshed from a server serving the given notices.
func refreshed(t *testing.T, host iohost.Host, cliVersion string, acknowledged []string, notices ...string) *Notices {
	t.Helper()
	n := newNotices(t, newNoticesServer(t, notices...).options(host, cliVersion, acknowledged...))
	if err := n.Refresh(t.Context(), NoticesRefreshOptions{}); err != nil {
		t.Fatal(err)
	}
	return n
}

func filterTitles(t *testing.T, n *Notices, opts NoticesFilterOptions) []string {
	t.Helper()
	got, err := n.Filter(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range got {
		out = append(out, f.Notice.Title)
	}
	return out
}

func display(t *testing.T, n *Notices, opts NoticesDisplayOptions) {
	t.Helper()
	if err := n.Display(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
}

// wantMessage checks that the host received a message with the code and text given.
func wantMessage(t *testing.T, r *toolkittest.Recorder, code, text string) {
	t.Helper()
	for _, m := range r.Messages() {
		if m.Code == code && m.Text == text {
			return
		}
	}
	t.Errorf("no %s message %q among %d messages", code, text, len(r.Messages()))
}

func countCode(r *toolkittest.Recorder, code string) int {
	return len(r.WithCode(code))
}

// Ported from upstream's Notices tests, against an httptest server in place of a data source.
func TestNoticesAcknowledgedSharedIssueNumber(t *testing.T) {
	notice1 := `{"title": "notice1", "issueNumber": 12345, "overview": "notice1-overview", "components": [{"name": "cli", "version": ">=2.0.0 <2.1100.0"}], "schemaVersion": "1"}`
	notice2 := `{"title": "notice2", "issueNumber": 12345, "overview": "notice2-overview", "components": [{"name": "cli", "version": ">=2.0.0 <2.1100.0"}], "schemaVersion": "1"}`
	n := refreshed(t, &toolkittest.Recorder{}, "2.1034.0", []string{"12345"}, notice1, notice2)
	if got := filterTitles(t, n, NoticesFilterOptions{}); len(got) != 0 {
		t.Errorf("Filter = %v, want both acknowledged", got)
	}

	notice2 = `{"title": "notice2", "issueNumber": 12345, "overview": "notice2-overview", "components": [{"name": "cli", "version": "^2.1100.0"}], "schemaVersion": "1"}`
	for _, c := range []struct {
		version string
		want    []string
	}{
		{"2.1034.0", []string{"notice1"}},
		{"2.1100.0", []string{"notice2"}},
		{"2.1100.1", []string{"notice2"}},
		{"1.1034.0", nil},
	} {
		n := refreshed(t, &toolkittest.Recorder{}, c.version, nil, notice1, notice2)
		if got := filterTitles(t, n, NoticesFilterOptions{}); !reflect.DeepEqual(got, c.want) {
			t.Errorf("CLI %s: Filter = %v, want %v", c.version, got, c.want)
		}
	}
}

func TestNoticesBootstrappedEnvironments(t *testing.T) {
	r := &toolkittest.Recorder{}
	n := refreshed(t, r, "2.1005.0", nil, bootstrapNoticeV10, bootstrapNoticeV11)
	env := cloudassembly.Environment{Name: "env", Account: "account", Region: "region"}
	n.AddBootstrappedEnvironment(BootstrappedEnvironment{Version: 10, Environment: env})
	n.AddBootstrappedEnvironment(BootstrappedEnvironment{Version: 11, Environment: env})
	display(t, n, NoticesDisplayOptions{})
	if got := r.WithCode(iohost.ToolkitI0101.ID); len(got) != 2 || !strings.HasPrefix(got[0].Text, "16600\tBootstrap version 10 is no good\n") || !strings.HasPrefix(got[1].Text, "16600\tBootstrap version 11 is no good\n") {
		t.Errorf("notices shown = %+v, want versions 10 and 11", got)
	}
}

func TestNoticesBootstrappedEnvironmentsDeduplicated(t *testing.T) {
	n := refreshed(t, &toolkittest.Recorder{}, "1.0.0", nil, basicBootstrapNotice)
	for _, name := range []string{"env", "env", "other"} {
		n.AddBootstrappedEnvironment(BootstrappedEnvironment{Version: 10, Environment: cloudassembly.Environment{Name: name, Account: "account", Region: "region"}})
	}
	n.AddBootstrappedEnvironment(BootstrappedEnvironment{Version: 11, Environment: cloudassembly.Environment{Name: "env", Account: "account", Region: "region"}})
	got, err := n.Filter(t.Context(), NoticesFilterOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].DynamicValues["ENVIRONMENTS"] != "env,other,env" {
		t.Errorf("Filter = %+v, want env once per version, in the order recorded", got)
	}
}

// Upstream's "deduplicates notices" passes one object twice, which its Set collapses; two equal notices parsed from JSON are distinct objects to upstream, and both show.
func TestNoticesEqualNoticesBothShow(t *testing.T) {
	r := &toolkittest.Recorder{}
	n := refreshed(t, r, "1.0.0", nil, basicNotice, basicNotice)
	display(t, n, NoticesDisplayOptions{})
	if got := r.WithCode(iohost.ToolkitI0101.ID); len(got) != 2 || got[0].Text != basicNoticeText+"\n" || got[1].Text != basicNoticeText+"\n" {
		t.Errorf("notices shown = %+v, want the notice twice", got)
	}
	wantMessage(t, r, iohost.ToolkitI0100.ID, "\nNOTICES         (What's this? https://github.com/aws/aws-cdk/wiki/CLI-Notices)\n")
	wantMessage(t, r, iohost.ToolkitI0100.ID, footer16603)
}

func TestNoticesRefresh(t *testing.T) {
	t.Run("clears notices if empty", func(t *testing.T) {
		r := &toolkittest.Recorder{}
		s := newNoticesServer(t, basicNotice)
		n := newNotices(t, s.options(r, "1.0.0"))
		if err := n.Refresh(t.Context(), NoticesRefreshOptions{}); err != nil {
			t.Fatal(err)
		}
		s.body = `{"notices": []}`
		if err := n.Refresh(t.Context(), NoticesRefreshOptions{}); err != nil {
			t.Fatal(err)
		}
		display(t, n, NoticesDisplayOptions{ShowTotal: true})
		if got := r.WithCode(iohost.ToolkitI0100.ID); countCode(r, iohost.ToolkitI0101.ID) != 0 || len(got) != 1 || got[0].Text != "\nThere are 0 unacknowledged notice(s)." {
			t.Errorf("messages = %+v, want the total alone", r.Messages())
		}
	})
	t.Run("returns the source's error", func(t *testing.T) {
		s := newNoticesServer(t, basicNotice)
		n := newNotices(t, s.options(&toolkittest.Recorder{}, "1.0.0"))
		if err := n.Refresh(t.Context(), NoticesRefreshOptions{}); err != nil {
			t.Fatal(err)
		}
		s.status = http.StatusInternalServerError
		err := n.Refresh(t.Context(), NoticesRefreshOptions{})
		e, ok := errors.AsType[*cdkerr.Error](err)
		if !ok || e.Code != "NoticesFetchFailed" || e.Msg != "Failed to load CDK notices. Please try again later." || !errors.Is(err, &cdkerr.Error{Code: "HttpStatusError"}) {
			t.Errorf("Refresh = %v, want NoticesFetchFailed caused by the status", err)
		}
		// The notices it had are kept.
		if got := filterTitles(t, n, NoticesFilterOptions{}); len(got) != 1 {
			t.Errorf("Filter after a failed refresh = %v, want the earlier notice", got)
		}
	})
	t.Run("acknowledged left out unless asked", func(t *testing.T) {
		r := &toolkittest.Recorder{}
		n := refreshed(t, r, "1.126.0", []string{"17061"}, basicNotice, multipleNotice)
		display(t, n, NoticesDisplayOptions{})
		if got := r.WithCode(iohost.ToolkitI0101.ID); len(got) != 1 || got[0].Text != basicNoticeText+"\n" {
			t.Errorf("notices shown = %+v, want the unacknowledged one", got)
		}
		wantMessage(t, r, iohost.ToolkitI0100.ID, footer16603)

		r = &toolkittest.Recorder{}
		n = refreshed(t, r, "1.126.0", []string{"17061"}, basicNotice, multipleNotice)
		display(t, n, NoticesDisplayOptions{IncludeAcknowledged: true})
		wantMessage(t, r, iohost.ToolkitI0101.ID, basicNoticeText+"\n")
		wantMessage(t, r, iohost.ToolkitI0101.ID, multipleNoticeText+"\n")
		wantMessage(t, r, iohost.ToolkitI0100.ID, footer16603) // the first notice's number
	})
}

func TestNoticesDisplay(t *testing.T) {
	t.Run("envelope", func(t *testing.T) {
		r := &toolkittest.Recorder{}
		n := refreshed(t, r, "1.0.0", nil, basicNotice)
		display(t, n, NoticesDisplayOptions{ShowTotal: true})
		var got []iohost.Message
		for _, m := range r.Messages() {
			if m.Code != "" {
				got = append(got, m)
			}
		}
		want := []struct{ code, text string }{
			{iohost.ToolkitI0100.ID, "\nNOTICES         (What's this? https://github.com/aws/aws-cdk/wiki/CLI-Notices)\n"},
			{iohost.ToolkitI0101.ID, basicNoticeText + "\n"},
			{iohost.ToolkitI0100.ID, footer16603},
			{iohost.ToolkitI0100.ID, "\nThere are 1 unacknowledged notice(s)."},
		}
		if len(got) != len(want) {
			t.Fatalf("messages = %+v, want %d", got, len(want))
		}
		for i, w := range want {
			if got[i].Code != w.code || got[i].Text != w.text || got[i].Action != iohost.ActionNotices || got[i].Data != nil || got[i].Level != iohost.LevelInfo {
				t.Errorf("message %d = %+v, want %s %q at info, for notices, without a payload", i, got[i], w.code, w.text)
			}
		}
	})
	t.Run("nothing when there are no notices", func(t *testing.T) {
		// Upstream's cdk.out has no tree.json in its test, which is one trace message.
		r := &toolkittest.Recorder{}
		n := newNotices(t, NoticesOptions{Host: r, CLIVersion: "2.1005.0", AssemblyDirectory: t.TempDir()})
		display(t, n, NoticesDisplayOptions{})
		if msgs := r.Messages(); len(msgs) != 1 || msgs[0].Level != iohost.LevelTrace || !strings.HasPrefix(msgs[0].Text, "Failed to get tree.json file") {
			t.Errorf("messages = %+v, want the trace about tree.json alone", msgs)
		}
	})
	t.Run("total count when show total is true", func(t *testing.T) {
		r := &toolkittest.Recorder{}
		display(t, newNotices(t, NoticesOptions{Host: r}), NoticesDisplayOptions{ShowTotal: true})
		wantMessage(t, r, iohost.ToolkitI0100.ID, "\nThere are 0 unacknowledged notice(s).")
	})
	for _, c := range []struct {
		notice, code string
		level        iohost.Level
	}{
		{basicWarningNotice, iohost.ToolkitW0101.ID, iohost.LevelWarn},
		{basicErrorNotice, iohost.ToolkitE0101.ID, iohost.LevelError},
		{basicNotice, iohost.ToolkitI0101.ID, iohost.LevelInfo},
	} {
		t.Run("severity "+c.code, func(t *testing.T) {
			r := &toolkittest.Recorder{}
			display(t, refreshed(t, r, "1.0.0", nil, c.notice), NoticesDisplayOptions{})
			if got := r.WithCode(c.code); len(got) != 1 || got[0].Level != c.level || got[0].Text != basicNoticeText+"\n" {
				t.Errorf("notices shown = %+v, want one at %s", got, c.level)
			}
		})
	}
	t.Run("only relevant notices", func(t *testing.T) {
		r := &toolkittest.Recorder{}
		display(t, refreshed(t, r, "1.0.0", nil, basicNotice, multipleNotice), NoticesDisplayOptions{})
		if got := r.WithCode(iohost.ToolkitI0101.ID); len(got) != 1 || got[0].Text != basicNoticeText+"\n" {
			t.Errorf("notices shown = %+v, want the one for CLI 1.0.0", got)
		}
	})
	t.Run("host error", func(t *testing.T) {
		r := &toolkittest.Recorder{}
		n := refreshed(t, r, "1.0.0", nil, basicNotice)
		r.Err = os.ErrPermission
		if err := n.Display(t.Context(), NoticesDisplayOptions{}); err != os.ErrPermission {
			t.Errorf("Display = %v, want the host's error", err)
		}
		n = newNotices(t, NoticesOptions{Host: r, AssemblyDirectory: t.TempDir()})
		if err := n.Display(t.Context(), NoticesDisplayOptions{}); err != os.ErrPermission {
			t.Errorf("Display with a failing filter = %v, want the host's error", err)
		}
		if _, err := n.Filter(t.Context(), NoticesFilterOptions{}); err != os.ErrPermission {
			t.Errorf("Filter = %v, want the host's error", err)
		}
	})
}

func TestNoticesPublicNotice(t *testing.T) {
	raw := `{"title": "t", "issueNumber": 9, "overview": "o", "schemaVersion": "2", "severity": "warning", "components": [{"name": "cli", "version": ">=999"}], "componentsV2": [[{"name": "cli", "version": "*"}, {"name": "node"}], {"name": "language:go", "version": "*"}], "dynamicValues": {"A": {}, "B": {"separator": ""}, "C": {"separator": " | "}}}`
	n := refreshed(t, &toolkittest.Recorder{}, "1.0.0", nil, raw)
	n.opts.Language = "go"
	got, err := n.Filter(t.Context(), NoticesFilterOptions{})
	if err != nil || len(got) != 1 {
		t.Fatalf("Filter = %+v, %v; want the notice", got, err)
	}
	want := Notice{
		Title: "t", IssueNumber: 9, Overview: "o", SchemaVersion: "2", Severity: "warning",
		Components:    [][]NoticeComponent{{{Name: "cli", Version: "*"}, {Name: "node"}}, {{Name: "language:go", Version: "*"}}},
		DynamicValues: map[string]NoticeDynamicValue{"A": {Separator: ","}, "B": {Separator: ""}, "C": {Separator: " | "}},
	}
	if !reflect.DeepEqual(got[0].Notice, want) {
		t.Errorf("Notice = %+v, want %+v", got[0].Notice, want)
	}
	if want := map[string]string{"LANGUAGE": "Go"}; !reflect.DeepEqual(got[0].DynamicValues, want) {
		t.Errorf("DynamicValues = %v, want %v", got[0].DynamicValues, want)
	}
	if !strings.HasPrefix(got[0].Format(), "9\tt\n\n\tOverview: o\n\n\tAffected versions: cli: * AND node: undefined, Go apps\n") {
		t.Errorf("Format() = %q", got[0].Format())
	}
	var empty FilteredNotice
	if got := publicNotice(empty.filtered.Notice); !reflect.DeepEqual(got, Notice{}) {
		t.Errorf("publicNotice of an empty notice = %+v, want the zero Notice", got)
	}
}

// countingContext is a context store that counts its reads.
type countingContext struct {
	ContextStore
	reads int
	err   error
}

func (c *countingContext) Read(ctx context.Context) (map[string]jsontext.Value, error) {
	c.reads++
	if c.err != nil {
		return nil, c.err
	}
	return c.ContextStore.Read(ctx)
}

// M.7-D4: the caller's Node version stands in for process.version, and an empty one adds no node component, so no notice about Node matches.
func TestNoticesNodeVersion(t *testing.T) {
	node := `{"title": "node", "overview": "You are running {resolve:node}", "issueNumber": 1, "schemaVersion": "1", "components": [{"name": "node", "version": ">= 14.x"}]}`
	s := newNoticesServer(t, node)
	for _, c := range []struct {
		version string
		want    int
	}{
		{"v24.21.0", 1},
		{"", 0},
	} {
		r := &toolkittest.Recorder{}
		opts := s.options(r, "1.0.0")
		opts.NodeVersion = c.version
		n := newNotices(t, opts)
		if err := n.Refresh(t.Context(), NoticesRefreshOptions{}); err != nil {
			t.Fatal(err)
		}
		display(t, n, NoticesDisplayOptions{})
		if got := r.WithCode(iohost.ToolkitI0101.ID); len(got) != c.want || (c.want == 1 && !strings.Contains(got[0].Text, "You are running 24.21.0\n")) {
			t.Errorf("Node version %q: notices shown = %+v, want %d", c.version, got, c.want)
		}
	}
}

// M.7-D8: the acknowledgements are read once, when the notices are made.
func TestNoticesAcknowledgementsReadOnce(t *testing.T) {
	store := &countingContext{ContextStore: MemoryContext(map[string]jsontext.Value{"acknowledged-issue-numbers": jsontext.Value("[16603]")})}
	s := newNoticesServer(t, basicNotice, multipleNotice)
	opts := s.options(&toolkittest.Recorder{}, "1.126.0")
	opts.Context = store
	n := newNotices(t, opts)
	if err := n.Refresh(t.Context(), NoticesRefreshOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(t.Context(), []ContextUpdate{{Key: "acknowledged-issue-numbers", Value: jsontext.Value("[17061]")}}); err != nil {
		t.Fatal(err)
	}
	if got := filterTitles(t, n, NoticesFilterOptions{}); !reflect.DeepEqual(got, []string{"Error when building EKS cluster with monocdk import"}) || store.reads != 1 {
		t.Errorf("Filter = %v after %d reads, want the acknowledgement as first read, read once", got, store.reads)
	}

	store.err = errors.New("unreadable")
	if _, err := NewNotices(t.Context(), NoticesOptions{Context: store}); err != store.err {
		t.Errorf("NewNotices with an unreadable store = %v, want its error", err)
	}
}

func TestAcknowledgedIssueNumbers(t *testing.T) {
	for _, c := range []struct {
		value string
		want  map[float64]bool
	}{
		{"", map[float64]bool{}},
		{"null", map[float64]bool{}},
		{`"16603"`, map[float64]bool{}}, // JavaScript's Set iterates the string's characters, which never equal a number
		{`[]`, map[float64]bool{}},
		{`[16603, "17061", 1.5, null, 2e3]`, map[float64]bool{16603: true, 1.5: true, 2000: true}},
	} {
		values := map[string]jsontext.Value{}
		if c.value != "" {
			values["acknowledged-issue-numbers"] = jsontext.Value(c.value)
		}
		got, err := acknowledgedIssueNumbers(t.Context(), MemoryContext(values))
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("acknowledged-issue-numbers %s: %v, %v; want %v", c.value, got, err, c.want)
		}
	}
	for _, bad := range []string{"5", "true", `{"a": 1}`} {
		_, err := acknowledgedIssueNumbers(t.Context(), MemoryContext(map[string]jsontext.Value{"acknowledged-issue-numbers": jsontext.Value(bad)}))
		if !errors.Is(err, &cdkerr.Error{Kind: cdkerr.KindToolkit}) || !strings.Contains(err.Error(), "is not a list: "+bad) {
			t.Errorf("acknowledged-issue-numbers %s: error = %v, want a toolkit error", bad, err)
		}
	}
	if got, err := acknowledgedIssueNumbers(t.Context(), nil); err != nil || len(got) != 0 {
		t.Errorf("no store: %v, %v", got, err)
	}
}

func TestNewNoticesDefaults(t *testing.T) {
	n := newNotices(t, NoticesOptions{})
	if n.opts.URL != "https://cli.cdk.dev-tools.aws.dev/notices.json" || n.opts.HTTPClient != http.DefaultClient || n.opts.Timeout != 3*time.Second || n.io == nil {
		t.Errorf("defaults = %+v", n.opts)
	}
	client := &http.Client{}
	n = newNotices(t, NoticesOptions{URL: "https://mirror.test/n.json", HTTPClient: client, Timeout: time.Second})
	if n.opts.URL != "https://mirror.test/n.json" || n.opts.HTTPClient != client || n.opts.Timeout != time.Second {
		t.Errorf("options = %+v, want those given", n.opts)
	}
}

// M.7-D5: the cache files are written only in the directory named, in the CDK CLI's formats.
func TestNoticesCacheDirectory(t *testing.T) {
	work := t.TempDir()
	t.Chdir(work)
	s := newNoticesServer(t, basicNotice)
	n := newNotices(t, s.options(&toolkittest.Recorder{}, "1.0.0"))
	if err := n.Refresh(t.Context(), NoticesRefreshOptions{}); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(work); len(entries) != 0 {
		t.Errorf("files written without a cache directory: %v", entries)
	}

	opts := s.options(&toolkittest.Recorder{}, "1.0.0")
	opts.CacheDirectory = filepath.Join(t.TempDir(), "cache")
	n = newNotices(t, opts)
	for range 2 {
		if err := n.Refresh(t.Context(), NoticesRefreshOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if s.gets.Load() != 2 {
		t.Errorf("the website was asked %d times, want once more with the cache", s.gets.Load())
	}
	if err := n.Refresh(t.Context(), NoticesRefreshOptions{Force: true}); err != nil || s.gets.Load() != 3 {
		t.Errorf("a forced refresh = %v, after %d requests; want one more", err, s.gets.Load())
	}
	notices, err := os.ReadFile(filepath.Join(opts.CacheDirectory, "notices.json"))
	if err != nil || !strings.HasPrefix(string(notices), `{"expiration":`) || !strings.HasSuffix(string(notices), `,"notices":[{"title":"Toggling off auto_delete_objects for Bucket empties the bucket","issueNumber":16603,"overview":"If a stack is deployed with an S3 bucket with auto_delete_objects=True, and then re-deployed with auto_delete_objects=False, all the objects in the bucket will be deleted.","components":[{"name":"cli","version":"<=1.126.0"}],"schemaVersion":"1"}]}`+"\n") {
		t.Errorf("notices.json = %s, %v", notices, err)
	}
	connection, err := os.ReadFile(filepath.Join(opts.CacheDirectory, "connection.json"))
	if err != nil || !strings.HasPrefix(string(connection), `{"expiration":`) || !strings.HasSuffix(string(connection), `,"hasConnectivity":true}`+"\n") {
		t.Errorf("connection.json = %s, %v", connection, err)
	}
}

// M.7-D11: a cancelled refresh fails with the context's error.
func TestNoticesRefreshCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	n := newNotices(t, newNoticesServer(t, basicNotice).options(&toolkittest.Recorder{}, "1.0.0"))
	if err := n.Refresh(ctx, NoticesRefreshOptions{}); !errors.Is(err, context.Canceled) || errors.Is(err, &cdkerr.Error{}) {
		t.Errorf("Refresh = %v, want the context's error alone", err)
	}
}

// M.7-D2: a toolkit given notices records into them, through the seam K.3's bootstrap registry is bound to.
func TestToolkitRecordsBootstrapVersions(t *testing.T) {
	r := &toolkittest.Recorder{}
	n := refreshed(t, r, "1.0.0", nil, basicBootstrapNotice)
	tk, err := New(Options{Host: &toolkittest.Recorder{}, Notices: n})
	if err != nil {
		t.Fatal(err)
	}
	tk.notices.recordBootstrapVersion(cloudassembly.MakeEnvironment("123456789012", "us-east-1"), 21, true)
	display(t, n, NoticesDisplayOptions{})
	if got := r.WithCode(iohost.ToolkitI0101.ID); len(got) != 1 || !strings.Contains(got[0].Text, "\t          aws://123456789012/us-east-1\n") {
		t.Errorf("notices shown = %+v, want the bootstrap notice naming the environment", got)
	}

	// A toolkit without notices records nothing, and doesn't fail.
	tk, err = New(Options{Host: &toolkittest.Recorder{}})
	if err != nil {
		t.Fatal(err)
	}
	tk.notices.recordBootstrapVersion(cloudassembly.MakeEnvironment("123456789012", "us-east-1"), 21, true)
}

// M.7-D10: a version that isn't a number isn't recorded, so the filter has nothing to warn about.
// Upstream records it as NaN, and its filter warns that it can't coerce 'NaN' into semver and skips it; internal/notices' TestFilterInvalidBootstrapVersion keeps that warning, which the filter still gives for such a version.
func TestRecordBootstrapVersionNaN(t *testing.T) {
	r := &toolkittest.Recorder{}
	n := refreshed(t, r, "1.0.0", nil, basicBootstrapNotice)
	env := cloudassembly.MakeEnvironment("123456789012", "us-east-1")
	n.recordBootstrapVersion(env, 21, false)
	n.recordBootstrapVersion(env, 0, false)
	if len(n.environments) != 0 {
		t.Errorf("environments = %+v, want none recorded", n.environments)
	}
	display(t, n, NoticesDisplayOptions{})
	if got := countCode(r, iohost.ToolkitI0101.ID); got != 0 {
		t.Errorf("%d notices shown, want none", got)
	}
	var warnings []string
	for _, m := range r.Messages() {
		if m.Level == iohost.LevelWarn {
			warnings = append(warnings, m.Text)
		}
	}
	if len(warnings) != 0 {
		t.Errorf("warnings = %q, want none", warnings)
	}

	// A number is recorded as it is.
	n.recordBootstrapVersion(env, 24, true)
	if got := filterTitles(t, n, NoticesFilterOptions{}); len(got) != 1 {
		t.Errorf("Filter = %v, want the bootstrap notice for version 24", got)
	}
}
