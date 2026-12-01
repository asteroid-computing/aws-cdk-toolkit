// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/bootstrap"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/notices"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost/console"
)

// defaultNoticesTimeout is upstream's timeout for the notices requests outside its own integration tests.
const defaultNoticesTimeout = 3 * time.Second

// NoticesOptions are the options for [NewNotices].
// The zero value fetches the official notices, caches nothing, and matches only the environments the toolkit records; see the Notices section of the package documentation for what each option stands in for.
type NoticesOptions struct {
	// Host receives the notices' messages; nil means [console.Default].
	Host iohost.Host

	// Context holds the issue numbers the user has acknowledged, under "acknowledged-issue-numbers", whose notices are left out; nil means none are (M.7-D8).
	Context ContextStore

	// AssemblyDirectory is the cloud assembly whose tree.json gives the constructs the app uses, such as "cdk.out"; empty means none (M.7-D5).
	AssemblyDirectory string

	// CLIVersion is the version of the cli component, which notices about the CDK CLI match; empty matches none (M.7-D3).
	// The notices' cli ranges describe releases of the TypeScript CLI: this module follows the TypeScript CLI 2.1149.0.
	CLIVersion string

	// NodeVersion is the version of the node component, such as the output of node --version, which notices about Node releases match; empty means no node component at all, so none matches (M.7-D4).
	NodeVersion string

	// Language is the CDK app's language, such as "go", which adds the component language:<Language>; empty adds none.
	Language string

	// URL is the notices document; empty means the official notices.
	URL string

	// HTTPClient makes the requests; nil means [http.DefaultClient], whose transport honours HTTPS_PROXY and NO_PROXY (M.7-D5).
	HTTPClient *http.Client

	// Timeout limits each request; zero means 3 seconds (M.7-D5).
	Timeout time.Duration

	// CacheDirectory, when set, holds notices.json and connection.json, the cached notices and the answer to the connectivity check, in the CDK CLI's formats; empty means no cache (M.7-D5).
	// The CDK CLI uses ~/.cdk/cache.
	CacheDirectory string
}

// Notices fetches, filters and displays CDK notices: upstream's Notices, without its process-wide instance (M.7-D2).
// Make one with [NewNotices], and pass it as [Options.Notices] for the toolkit to record the bootstrap versions it checks.
// It is safe for concurrent use.
type Notices struct {
	io           *iohelper.Helper
	opts         NoticesOptions
	acknowledged map[float64]bool

	mu           sync.Mutex
	data         []notices.Notice
	environments []notices.Environment
}

// NewNotices returns notices with the given options, which has none until [Notices.Refresh] fetches them.
// It reads the acknowledged issue numbers from opts.Context once, as upstream's constructor does (M.7-D8), and fails with the store's error, or with a [cdkerr.Error] of Kind [cdkerr.KindToolkit] when the value isn't a list.
func NewNotices(ctx context.Context, opts NoticesOptions) (*Notices, error) {
	host := opts.Host
	if host == nil {
		host = console.Default()
	}
	if opts.URL == "" {
		opts.URL = notices.URL
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = http.DefaultClient
	}
	if opts.Timeout == 0 {
		opts.Timeout = defaultNoticesTimeout
	}
	acknowledged, err := acknowledgedIssueNumbers(ctx, opts.Context)
	if err != nil {
		return nil, err
	}
	return &Notices{io: iohelper.New(host, iohost.ActionNotices), opts: opts, acknowledged: acknowledged}, nil
}

// acknowledgedIssueNumbers reads the issue numbers in the store's acknowledged-issue-numbers, as upstream's new Set(context.get(...) ?? []) does: the numbers in a list are acknowledged, and a string, whose characters JavaScript would iterate, acknowledges none.
func acknowledgedIssueNumbers(ctx context.Context, store ContextStore) (map[float64]bool, error) {
	out := map[float64]bool{}
	if store == nil {
		return out, nil
	}
	values, err := store.Read(ctx)
	if err != nil {
		return nil, err
	}
	v := values["acknowledged-issue-numbers"]
	switch v.Kind() {
	case 0, 'n', '"':
		return out, nil
	case '[':
		var elems []jsontext.Value
		if err := json.Unmarshal(v, &elems); err != nil {
			return nil, err
		}
		for _, e := range elems {
			if f, err := strconv.ParseFloat(string(e), 64); err == nil {
				out[f] = true
			}
		}
		return out, nil
	}
	return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("context value acknowledged-issue-numbers is not a list: %s", v)}
}

// BootstrappedEnvironment is an environment and its bootstrap version, for notices about bootstrap versions: upstream's BootstrappedEnvironment.
type BootstrappedEnvironment struct {
	Version     int
	Environment cloudassembly.Environment
}

// AddBootstrappedEnvironment records an environment's bootstrap version, which notices about bootstrap versions match, naming the environment for {resolve:ENVIRONMENTS}.
// An environment recorded again with the same version is recorded once.
// The toolkit records the environments it checks into its [Options.Notices]; this is for the environments a caller checks itself.
func (n *Notices) AddBootstrappedEnvironment(e BootstrappedEnvironment) {
	n.add(notices.Environment{Version: strconv.Itoa(e.Version), Environment: e.Environment})
}

// recordBootstrapVersion records env's bootstrap version, which a toolkit's version check read, when it is a number (ok true, as the bootstrap package reads a toolkit stack's BootstrapVersion output).
// It does nothing when n is nil, as upstream's check records nothing before Notices.create has been called.
//
// M.7-D10: a version that isn't a number isn't recorded, a divergence the owner approved (#99): upstream records it, holding it as NaN, and its filter then warns "While filtering notices, could not coerce bootstrap version 'NaN' into semver" and skips that environment.
// The environment gets no bootstrap component either way; only the warning is never shown.
//
// It is the callback of the bootstrap registries that [Toolkit.newRegistry] makes, which call it before a version check can fail.
func (n *Notices) recordBootstrapVersion(env cloudassembly.Environment, version int, ok bool) {
	if n == nil || !ok {
		return
	}
	n.add(notices.Environment{Version: strconv.Itoa(version), Environment: env})
}

// newRegistry returns the bootstrap registry of one action, which records each version its checks read into the toolkit's notices, if it has any.
func (t *Toolkit) newRegistry(io *iohelper.Helper) *bootstrap.Registry {
	return bootstrap.NewRegistry(t.toolkitStackName, io, bootstrap.WithVersionRecorder(t.notices.recordBootstrapVersion))
}

// add records an environment once per version, account, region and name, in the order first recorded, as upstream's map keyed by them does.
func (n *Notices) add(e notices.Environment) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !slices.Contains(n.environments, e) {
		n.environments = append(n.environments, e)
	}
}

// NoticesRefreshOptions are the options for [Notices.Refresh].
type NoticesRefreshOptions struct {
	// Force fetches the notices even when the cache is fresh.
	Force bool
}

// Refresh fetches the notices, from the cache while it is fresh, as upstream's refresh does.
// A program that shouldn't wait for it, as the CDK CLI doesn't, runs it in the background and ignores its error.
//
// When fetching fails, it caches no notices for a minute and fails with a [cdkerr.Error] of Kind [cdkerr.KindToolkit] and Code "NoticesFetchFailed", whose cause says why; the notices it had are kept.
// When ctx is cancelled, the cache is left as it was, and the error satisfies errors.Is(err, ctx.Err()) (M.7-D11).
func (n *Notices) Refresh(ctx context.Context, opts NoticesRefreshOptions) error {
	website := &notices.Website{IO: n.io, URL: n.opts.URL, Client: n.opts.HTTPClient, Timeout: n.opts.Timeout}
	cache := &notices.Cache{IO: n.io, Source: website, Force: opts.Force}
	if dir := n.opts.CacheDirectory; dir != "" {
		website.ConnectionFile = filepath.Join(dir, "connection.json")
		cache.File = filepath.Join(dir, "notices.json")
	}
	data, err := cache.Fetch(ctx)
	if err != nil {
		return err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.data = data
	return nil
}

// NoticesFilterOptions are the options for [Notices.Filter].
type NoticesFilterOptions struct {
	// IncludeAcknowledged keeps the notices the user has acknowledged.
	IncludeAcknowledged bool
}

// Notice is a CDK notice: upstream's Notice.
type Notice struct {
	Title       string
	IssueNumber int
	Overview    string

	// Components are the components the notice affects, in disjunctive normal form, as the filter reads them: the notice matches when every component of one conjunction does.
	Components [][]NoticeComponent

	SchemaVersion string

	// Severity is "warning", "error", or anything else for information.
	Severity string

	// DynamicValues say how to render each {resolve:NAME} placeholder, by name.
	DynamicValues map[string]NoticeDynamicValue
}

// NoticeComponent is a component a notice affects, such as "cli" or "aws-cdk-lib.", and the node-semver range of its versions that are affected.
type NoticeComponent struct {
	Name, Version string
}

// NoticeDynamicValue says how to render one placeholder.
type NoticeDynamicValue struct {
	// Separator joins the values found for the placeholder, such as the names of several environments; it is "," when the notice gives none.
	Separator string
}

// FilteredNotice is a notice that matched: upstream's FilteredNotice.
type FilteredNotice struct {
	Notice Notice

	// DynamicValues are the values the notice's placeholders resolve to, by name, such as "ENVIRONMENTS".
	DynamicValues map[string]string

	filtered notices.Filtered
}

// Format returns the notice as [Notices.Display] shows it: its number and title, its overview wrapped at 60 characters, the versions it affects and a link to its issue, with its placeholders resolved.
func (f FilteredNotice) Format() string {
	return f.filtered.Format()
}

// Filter returns the notices that affect the app, in the order they were fetched: those whose components match the app's constructs, the CLI and Node versions, the language and the environments recorded, as upstream's filter does.
// It leaves out the acknowledged notices unless opts.IncludeAcknowledged is set.
// It fails only with the host's error.
func (n *Notices) Filter(ctx context.Context, opts NoticesFilterOptions) ([]FilteredNotice, error) {
	n.mu.Lock()
	var data []notices.Notice
	for _, d := range n.data {
		if opts.IncludeAcknowledged || !n.acknowledged[float64(d.IssueNumber)] {
			data = append(data, d)
		}
	}
	environments := slices.Clone(n.environments)
	n.mu.Unlock()

	filtered, err := notices.Filter(ctx, n.io, notices.FilterOptions{
		Notices:           data,
		CLIVersion:        n.opts.CLIVersion,
		NodeVersion:       n.opts.NodeVersion,
		Language:          n.opts.Language,
		AssemblyDirectory: n.opts.AssemblyDirectory,
		Environments:      environments,
	})
	if err != nil {
		return nil, err
	}
	var out []FilteredNotice
	for _, f := range filtered {
		out = append(out, FilteredNotice{Notice: publicNotice(f.Notice), DynamicValues: f.DynamicValues, filtered: f})
	}
	return out, nil
}

func publicNotice(n notices.Notice) Notice {
	p := Notice{Title: n.Title, IssueNumber: n.IssueNumber, Overview: n.Overview, SchemaVersion: n.SchemaVersion, Severity: n.Severity}
	for _, ands := range n.DNF() {
		var conjunction []NoticeComponent
		for _, c := range ands {
			var version string
			if c.Version != nil {
				version = *c.Version
			}
			conjunction = append(conjunction, NoticeComponent{Name: c.Name, Version: version})
		}
		p.Components = append(p.Components, conjunction)
	}
	for name, spec := range n.DynamicValues {
		if p.DynamicValues == nil {
			p.DynamicValues = map[string]NoticeDynamicValue{}
		}
		sep := ","
		if spec.Separator != nil {
			sep = *spec.Separator
		}
		p.DynamicValues[name] = NoticeDynamicValue{Separator: sep}
	}
	return p
}

// NoticesDisplayOptions are the options for [Notices.Display].
type NoticesDisplayOptions struct {
	// IncludeAcknowledged shows the notices the user has acknowledged too.
	IncludeAcknowledged bool

	// ShowTotal ends with the number of notices shown.
	ShowTotal bool
}

// Display sends the notices [Notices.Filter] returns to the host, as upstream's display does: when there are any, a header, each notice formatted, and a footer saying how to acknowledge one, all with code CDK_TOOLKIT_I0100 but the notices, which have CDK_TOOLKIT_W0101, CDK_TOOLKIT_E0101 or CDK_TOOLKIT_I0101 by their severity; then, with opts.ShowTotal, their number.
// None of the messages has a payload.
// It fails only with the host's error.
func (n *Notices) Display(ctx context.Context, opts NoticesDisplayOptions) error {
	filtered, err := n.Filter(ctx, NoticesFilterOptions{IncludeAcknowledged: opts.IncludeAcknowledged})
	if err != nil {
		return err
	}
	var msgs []iohost.Message
	if len(filtered) > 0 {
		msgs = append(msgs, iohost.ToolkitI0100.Msg("\nNOTICES         (What's this? https://github.com/aws/aws-cdk/wiki/CLI-Notices)\n", nil))
		for _, f := range filtered {
			code := iohost.ToolkitI0101
			switch f.Notice.Severity {
			case "warning":
				code = iohost.ToolkitW0101
			case "error":
				code = iohost.ToolkitE0101
			}
			msgs = append(msgs, code.Msg(f.Format()+"\n", nil))
		}
		msgs = append(msgs, iohost.ToolkitI0100.Msg(fmt.Sprintf(`If you don't want to see a notice anymore, use "cdk acknowledge <id>". For example, "cdk acknowledge %d".`, filtered[0].Notice.IssueNumber), nil))
	}
	if opts.ShowTotal {
		msgs = append(msgs, iohost.ToolkitI0100.Msg(fmt.Sprintf("\nThere are %d unacknowledged notice(s).", len(filtered)), nil))
	}
	for _, msg := range msgs {
		if err := n.io.Notify(ctx, msg); err != nil {
			return err
		}
	}
	return nil
}
