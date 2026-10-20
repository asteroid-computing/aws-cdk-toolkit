// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package notices

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The notices upstream's notices.test.ts uses.
const (
	basicBootstrapNotice = `{"title": "Exccessive permissions on file asset publishing role", "issueNumber": 16600, "overview": "FilePublishingRoleDefaultPolicy has too many permissions in {resolve:ENVIRONMENTS}", "components": [{"name": "bootstrap", "version": "<25"}], "schemaVersion": "1"}`
	basicDynamicNotice   = `{"title": "Toggling off auto_delete_objects for Bucket empties the bucket", "issueNumber": 16603, "overview": "{resolve:DYNAMIC1} this is a notice with dynamic values {resolve:DYNAMIC2}", "components": [{"name": "cli", "version": "<=1.126.0"}], "schemaVersion": "1"}`
	basicNotice          = `{"title": "Toggling off auto_delete_objects for Bucket empties the bucket", "issueNumber": 16603, "overview": "If a stack is deployed with an S3 bucket with auto_delete_objects=True, and then re-deployed with auto_delete_objects=False, all the objects in the bucket will be deleted.", "components": [{"name": "cli", "version": "<=1.126.0"}], "schemaVersion": "1"}`
	multipleNotice       = `{"title": "Error when building EKS cluster with monocdk import", "issueNumber": 17061, "overview": "When using monocdk/aws-eks to build a stack containing an EKS cluster, error is thrown about missing lambda-layer-node-proxy-agent/layer/package.json.", "components": [{"name": "cli", "version": "<1.130.0 >=1.126.0"}], "schemaVersion": "1"}`
	frameworkNotice      = `{"title": "Regression on module foobar", "issueNumber": 1234, "overview": "Some bug description", "components": [{"name": "framework", "version": "<= 2.1.0"}], "schemaVersion": "1"}`
	apigatewayv2Notice   = `{"title": "Regression on module foobar", "issueNumber": 1234, "overview": "Some bug description", "components": [{"name": "@aws-cdk/aws-apigatewayv2-alpha.", "version": "<= 2.13.0-alpha.0"}], "schemaVersion": "1"}`
	identityPoolNotice   = `{"title": "Regression on module foobar", "issueNumber": 1234, "overview": "Some bug description", "components": [{"name": "@aws-cdk/aws-cognito-identitypool-alpha.IdentityPool", "version": ">=2.74.0-alpha.0 <2.179.0-alpha.0"}], "schemaVersion": "1"}`
	apigatewayNotice     = `{"title": "Regression on module foobar", "issueNumber": 1234, "overview": "Some bug description", "components": [{"name": "@aws-cdk/aws-apigateway", "version": "<= 2.13.0-alpha.0"}], "schemaVersion": "1"}`
	cfnStageNotice       = `{"title": "Regression on module foobar", "issueNumber": 1234, "overview": "Some bug description", "components": [{"name": "aws-cdk-lib.aws_apigatewayv2.CfnStage", "version": "<= 2.13.0-alpha.0"}], "schemaVersion": "1"}`
)

// nodeVersion stands in for upstream's process.version in the tests that match node, since an empty NodeVersion adds no node component (M.7-D4).
const nodeVersion = "v24.21.0"

func notice(t *testing.T, raw string) Notice {
	t.Helper()
	n, err := ParseNotice([]byte(raw))
	if err != nil {
		t.Fatalf("ParseNotice(%s): %v", raw, err)
	}
	return n
}

func notices(t *testing.T, raws ...string) []Notice {
	t.Helper()
	var out []Notice
	for _, raw := range raws {
		out = append(out, notice(t, raw))
	}
	return out
}

func testIO() (*iohelper.Helper, *toolkittest.Recorder) {
	r := &toolkittest.Recorder{}
	return iohelper.New(r, iohost.ActionNotices), r
}

// treeDir returns a directory holding the tree.json of one of upstream's cloud-assembly-trees fixtures.
func treeDir(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tree.json"), fixtures.ReadFile(t, "cloud-assembly-trees/"+name+"/tree.json"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func filter(t *testing.T, opts FilterOptions) []Filtered {
	t.Helper()
	io, _ := testIO()
	got, err := Filter(t.Context(), io, opts)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func titles(fs []Filtered) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Notice.Title)
	}
	return out
}

func issues(fs []Filtered) []int {
	var out []int
	for _, f := range fs {
		out = append(out, f.Notice.IssueNumber)
	}
	return out
}

func formatAll(fs []Filtered) string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Format())
	}
	return strings.Join(out, "\n")
}

func env(version, name string) Environment {
	return Environment{Version: version, Environment: cloudassembly.Environment{Name: name, Account: "account", Region: "region-" + name}}
}

// Ported from upstream's FilteredNotice format tests, whose inline snapshots are the expected texts.
func TestFormat(t *testing.T) {
	dynamic := Filtered{Notice: notice(t, basicDynamicNotice), DynamicValues: map[string]string{"DYNAMIC1": "dynamic-value1", "DYNAMIC2": "dynamic-value2"}}
	for _, c := range []struct {
		name string
		f    Filtered
		want string
	}{
		{"resolves dynamic values", dynamic, "16603\tToggling off auto_delete_objects for Bucket empties the bucket\n\n\tOverview: dynamic-value1 this is a notice with dynamic values\n\t          dynamic-value2\n\n\tAffected versions: cli: <=1.126.0\n\n\tMore information at: https://github.com/aws/aws-cdk/issues/16603\n"},
		{"single version range", Filtered{Notice: notice(t, basicNotice)}, "16603\tToggling off auto_delete_objects for Bucket empties the bucket\n\n\tOverview: If a stack is deployed with an S3 bucket with\n\t          auto_delete_objects=True, and then re-deployed with\n\t          auto_delete_objects=False, all the objects in the bucket\n\t          will be deleted.\n\n\tAffected versions: cli: <=1.126.0\n\n\tMore information at: https://github.com/aws/aws-cdk/issues/16603\n"},
		{"multiple version ranges", Filtered{Notice: notice(t, multipleNotice)}, "17061\tError when building EKS cluster with monocdk import\n\n\tOverview: When using monocdk/aws-eks to build a stack containing an\n\t          EKS cluster, error is thrown about missing\n\t          lambda-layer-node-proxy-agent/layer/package.json.\n\n\tAffected versions: cli: <1.130.0 >=1.126.0\n\n\tMore information at: https://github.com/aws/aws-cdk/issues/17061\n"},
	} {
		if got := c.f.Format(); got != c.want {
			t.Errorf("%s: Format() =\n%q\nwant\n%q", c.name, got, c.want)
		}
	}
}

func TestFormatAffectedVersions(t *testing.T) {
	n := notice(t, `{"title": "t", "issueNumber": 1, "overview": "o", "schemaVersion": "2", "components": [], "componentsV2": [[{"name": "language:typescript", "version": "*"}, {"name": "cli", "version": "<2"}], {"name": "language:rust", "version": "*"}, {"name": "node"}]}`)
	want := "\tAffected versions: TypeScript apps AND cli: <2, rust apps, node: undefined\n"
	if got := (Filtered{Notice: n}).Format(); !strings.Contains(got, want) {
		t.Errorf("Format() = %q, want it to contain %q", got, want)
	}
}

func TestWrap(t *testing.T) {
	a := strings.Repeat("a", 30)
	b := strings.Repeat("b", 30)
	for _, c := range []struct{ in, want string }{
		{"", ""},
		{"a b", "a b"}, // the rest is one short line
		{a[:29] + " " + b[:29], a[:29] + " " + b[:29]},                            // 59 characters
		{a[:29] + " " + b, a[:29] + " " + b},                                      // 60 characters
		{a + " " + b, a + "\n" + b},                                               // 61 characters
		{a + " " + b + " x", a + "\n" + b + " x"},                                 // white space after 60 characters is out of reach
		{"aa bb " + strings.Repeat("c", 60), "aa bb\n" + strings.Repeat("c", 60)}, // the longest run before white space
		{strings.Repeat("a", 70) + " b", strings.Repeat("a", 70) + "\nb"},
		{strings.Repeat("a", 70), strings.Repeat("a", 70)},
		{strings.Repeat("a", 61) + " ", strings.Repeat("a", 61) + "\n"},        // found one character on, where the rest is 61 characters
		{strings.Repeat("a", 58) + "\nb c", strings.Repeat("a", 58) + "\nb c"}, // a line can't run on past a newline
		{"short line\nanother", "short line\nanother"},
		{a[:29] + " " + b + "\nnext", a[:29] + " " + b + "\nnext"},
		{a + " " + b + "\nnext", a + "\n" + b + "\nnext"},
		{a + " " + b + "x\nnext", a + "\n" + b + "x\nnext"},
		{a + "\t" + b + "x", a + "\n" + b + "x"},
		{a + "\u00a0" + b, a + "\n" + b},
		{a + "\u2005" + b, a + "\n" + b},
		{a + "\u200b" + b, a + "\u200b" + b},                                    // a zero-width space isn't white space to JavaScript
		{strings.Repeat("😀", 15) + " " + b, strings.Repeat("😀", 15) + "\n" + b}, // each emoji is two UTF-16 code units
	} {
		if got := wrap(c.in); got != c.want {
			t.Errorf("wrap(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestIsJSSpace(t *testing.T) {
	for _, r := range "\t\n\v\f\r \u00a0\u1680\u2000\u2001\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff" {
		if !isJSSpace(uint16(r)) {
			t.Errorf("isJSSpace(%U) = false", r)
		}
	}
	for _, r := range "a\u0085\u180e\u200b\u1fff\u200c" {
		if isJSSpace(uint16(r)) {
			t.Errorf("isJSSpace(%U) = true", r)
		}
	}
}

func TestFilterCLI(t *testing.T) {
	data := notices(t, basicNotice, multipleNotice)
	dir := treeDir(t, "built-with-2_12_0")
	for _, c := range []struct {
		version string
		want    []int
	}{
		{"1.0.0", []int{16603}},
		{"1.129.0", []int{17061}},
		{"1.126.0", []int{16603, 17061}},
		{"1.130.0", nil},
		{"", nil}, // M.7-D3: no CLI version matches no notice about the CLI
	} {
		got := issues(filter(t, FilterOptions{Notices: data, CLIVersion: c.version, AssemblyDirectory: dir}))
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("CLI version %q: matched %v, want %v", c.version, got, c.want)
		}
	}
}

func TestFilterFramework(t *testing.T) {
	data := notices(t, frameworkNotice)
	if got := filter(t, FilterOptions{Notices: data, CLIVersion: "1.0.0", AssemblyDirectory: treeDir(t, "built-with-2_12_0")}); len(got) != 0 {
		t.Errorf("built with 2.12.0: matched %v, want none", titles(got))
	}
	if got := filter(t, FilterOptions{Notices: data, CLIVersion: "1.0.0", AssemblyDirectory: treeDir(t, "built-with-1_144_0")}); len(got) != 1 {
		t.Errorf("built with 1.144.0: matched %v, want the framework notice", titles(got))
	}
}

func TestFilterModule(t *testing.T) {
	experimental := treeDir(t, "experimental-module")
	for _, c := range []struct {
		name, notice, dir string
		want              bool
	}{
		{"module-level match", apigatewayv2Notice, experimental, true},
		{"no apigatewayv2 in the tree", apigatewayv2Notice, treeDir(t, "built-with-2_12_0"), false},
		{"module name mismatch", apigatewayNotice, experimental, false},
		{"construct-level match", cfnStageNotice, experimental, true},
		{"module with a prerelease version", identityPoolNotice, treeDir(t, "experimental-module-pre-release-semver"), true},
	} {
		got := filter(t, FilterOptions{Notices: notices(t, c.notice), CLIVersion: "1.0.0", AssemblyDirectory: c.dir})
		if (len(got) == 1) != c.want {
			t.Errorf("%s: matched %d notices, want match %v", c.name, len(got), c.want)
		}
	}
}

func TestFilterBootstrap(t *testing.T) {
	got := filter(t, FilterOptions{
		Notices:           notices(t, basicBootstrapNotice),
		CLIVersion:        "1.0.0",
		AssemblyDirectory: treeDir(t, "built-with-2_12_0"),
		Environments:      []Environment{env("22", "env1"), env("21", "env2"), env("28", "env3")},
	})
	if len(got) != 1 {
		t.Fatalf("matched %v, want the bootstrap notice", titles(got))
	}
	if !strings.Contains(got[0].Format(), "permissions in\n\t          env1,env2\n") {
		t.Errorf("Format() = %q, want it to name env1,env2", got[0].Format())
	}
	if want := map[string]string{"ENVIRONMENTS": "env1,env2"}; !reflect.DeepEqual(got[0].DynamicValues, want) {
		t.Errorf("DynamicValues = %v, want %v", got[0].DynamicValues, want)
	}
}

func TestFilterSeparator(t *testing.T) {
	n := notice(t, `{"title": "t", "issueNumber": 16600, "overview": "in {resolve:ENVIRONMENTS}", "components": [{"name": "bootstrap", "version": "<25"}], "schemaVersion": "1", "dynamicValues": {"ENVIRONMENTS": {"separator": " "}, "OTHER": {"separator": ";"}}}`)
	got := filter(t, FilterOptions{Notices: []Notice{n}, Environments: []Environment{env("22", "env1"), env("22", "env2")}})
	if len(got) != 1 || !strings.Contains(got[0].Format(), "in env1 env2\n") {
		t.Errorf("Format() = %q, want env1 env2", formatAll(got))
	}

	// An empty separator is a separator; only a missing one means ",".
	n = notice(t, `{"title": "t", "issueNumber": 1, "overview": "in {resolve:ENVIRONMENTS}", "components": [{"name": "bootstrap", "version": "<25"}], "schemaVersion": "1", "dynamicValues": {"ENVIRONMENTS": {"separator": ""}}}`)
	got = filter(t, FilterOptions{Notices: []Notice{n}, Environments: []Environment{env("22", "env1"), env("22", "env2")}})
	if len(got) != 1 || !strings.Contains(got[0].Format(), "in env1env2\n") {
		t.Errorf("Format() with an empty separator = %q", formatAll(got))
	}
	n = notice(t, `{"title": "t", "issueNumber": 1, "overview": "in {resolve:ENVIRONMENTS}", "components": [{"name": "bootstrap", "version": "<25"}], "schemaVersion": "1", "dynamicValues": {"ENVIRONMENTS": {"separator": null}}}`)
	got = filter(t, FilterOptions{Notices: []Notice{n}, Environments: []Environment{env("22", "env1"), env("22", "env2")}})
	if len(got) != 1 || !strings.Contains(got[0].Format(), "in env1,env2\n") {
		t.Errorf("Format() with a null separator = %q", formatAll(got))
	}
}

func TestFilterInvalidBootstrapVersion(t *testing.T) {
	io, r := testIO()
	got, err := Filter(t.Context(), io, FilterOptions{Notices: notices(t, basicBootstrapNotice), Environments: []Environment{env("NaN", "env")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("matched %v, want none", titles(got))
	}
	msgs := r.Messages()
	if len(msgs) != 1 || msgs[0].Level != iohost.LevelWarn || msgs[0].Text != "While filtering notices, could not coerce bootstrap version 'NaN' into semver" || msgs[0].Action != iohost.ActionNotices {
		t.Errorf("messages = %+v, want the warning about NaN", msgs)
	}

	r.Err = os.ErrPermission
	if _, err := Filter(t.Context(), io, FilterOptions{Environments: []Environment{env("NaN", "env")}}); err != os.ErrPermission {
		t.Errorf("Filter with a failing host: error = %v, want the host's", err)
	}
}

func TestFilterNodeVersion(t *testing.T) {
	data := notices(t,
		`{"title": "matchme", "overview": "You are running {resolve:node}", "issueNumber": 1, "schemaVersion": "1", "components": [{"name": "node", "version": ">= 14.x"}]}`,
		`{"title": "dontmatchme", "overview": "dontmatchme", "issueNumber": 2, "schemaVersion": "1", "components": [{"name": "node", "version": ">= 999.x"}]}`,
	)
	got := filter(t, FilterOptions{Notices: data, CLIVersion: "1.0.0", NodeVersion: nodeVersion})
	if !reflect.DeepEqual(titles(got), []string{"matchme"}) {
		t.Fatalf("matched %v, want matchme", titles(got))
	}
	if !strings.Contains(got[0].Format(), "You are running 24.21.0\n") {
		t.Errorf("Format() = %q, want the Node version without its v", got[0].Format())
	}
}

// M.7-D4: an empty NodeVersion adds no node component.
// A given version adds one, as upstream always does at process.version, with the leading "v" removed.
func TestNodeComponent(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []actual
	}{
		{"v24.21.0", []actual{{name: "node", version: "24.21.0", dynamicName: "node", dynamicValue: "24.21.0"}}},
		{"22.0.0", []actual{{name: "node", version: "22.0.0", dynamicName: "node", dynamicValue: "22.0.0"}}},
		{"", nil},
	} {
		io, _ := testIO()
		components, err := otherComponents(t.Context(), io, FilterOptions{CLIVersion: "1.0.0", NodeVersion: c.in})
		if err != nil {
			t.Fatal(err)
		}
		var got []actual
		for _, a := range components {
			if a.name == "node" {
				got = append(got, a)
			}
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("NodeVersion %q: node components = %+v, want %+v", c.in, got, c.want)
		}
	}
	// Without a version, no notice about Node matches, not even one for "*".
	data := notices(t, `{"title": "any node", "overview": "o", "issueNumber": 1, "schemaVersion": "1", "components": [{"name": "node", "version": "*"}]}`)
	if got := filter(t, FilterOptions{Notices: data}); len(got) != 0 {
		t.Errorf("no Node version: matched %v, want none", titles(got))
	}
	if got := filter(t, FilterOptions{Notices: data, NodeVersion: "v24.21.0"}); len(got) != 1 {
		t.Errorf("Node version given: matched %v, want the notice", titles(got))
	}
}

func TestFilterLanguage(t *testing.T) {
	data := notices(t,
		`{"title": "title for typescript", "overview": "This affects {resolve:LANGUAGE} users", "issueNumber": 1234, "schemaVersion": "1", "components": [{"name": "language:typescript", "version": "*"}]}`,
		`{"title": "title for python", "overview": "python issue", "issueNumber": 4321, "schemaVersion": "1", "components": [{"name": "language:python", "version": "*"}]}`,
	)
	got := filter(t, FilterOptions{Notices: data, CLIVersion: "1.0.0", Language: "typescript"})
	if !reflect.DeepEqual(titles(got), []string{"title for typescript"}) {
		t.Fatalf("matched %v", titles(got))
	}
	for _, want := range []string{"This affects TypeScript users", "TypeScript apps"} {
		if !strings.Contains(got[0].Format(), want) {
			t.Errorf("Format() = %q, want it to contain %q", got[0].Format(), want)
		}
	}

	if got := filter(t, FilterOptions{Notices: data[:1], CLIVersion: "1.0.0"}); len(got) != 0 {
		t.Errorf("no language: matched %v, want none", titles(got))
	}

	combined := notices(t, `{"title": "combined", "overview": "combined issue", "issueNumber": 1, "schemaVersion": "2", "components": [], "componentsV2": [[{"name": "language:typescript", "version": "*"}, {"name": "cli", "version": "<=1.0.0"}]]}`)
	if got := filter(t, FilterOptions{Notices: combined, CLIVersion: "1.0.0", Language: "typescript"}); len(got) != 1 {
		t.Errorf("language and cli: matched %v, want combined", titles(got))
	}

	// A language upstream has no display name for keeps its identifier.
	rust := notices(t, `{"title": "rust", "overview": "{resolve:LANGUAGE}", "issueNumber": 1, "schemaVersion": "1", "components": [{"name": "language:rust", "version": "*"}]}`)
	if got := filter(t, FilterOptions{Notices: rust, Language: "rust"}); len(got) != 1 || !strings.Contains(got[0].Format(), "Overview: rust\n") {
		t.Errorf("rust: Format() = %q", formatAll(got))
	}
}

func TestLanguageDisplayName(t *testing.T) {
	for in, want := range map[string]string{"typescript": "TypeScript", "javascript": "JavaScript", "python": "Python", "java": "Java", "dotnet": ".NET", "go": "Go", "rust": "rust"} {
		if got := languageDisplayName(in); got != want {
			t.Errorf("languageDisplayName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFilterDisjunctiveNormalForm(t *testing.T) {
	dir := treeDir(t, "built-with-2_12_0")
	for _, c := range []struct {
		components string
		want       bool
	}{
		{`[]`, false}, // no components: no match
		{`[[{"name": "cli", "version": "1.0.0"}], [{"name": "node", "version": ">=999.x"}]]`, true}, // an OR: one is enough
		{`[[{"name": "cli", "version": "1.0.0"}, {"name": "node", "version": ">=999.x"}]]`, false},  // an AND: all must match
		{`[[{"name": "cli", "version": "1.0.0"}, {"name": "node", "version": ">=14.x"}]]`, true},
		{`[[{"name": "cli", "version": "1.0.0"}, {"name": "node", "version": ">=14.x"}], [{"name": "cli", "version": ">999.0.0"}]]`, true},
		{`[[{"name": "aws-cdk-lib.App", "version": "^2"}, {"name": "node", "version": ">=14.x"}]]`, true}, // a construct and the node version together
		{`[[]]`, true}, // an empty conjunction matches, as upstream's matched.every does on no clauses
		{`[{"name": "cli", "version": "1.0.0"}, [{"name": "node", "version": ">=999.x"}]]`, true},   // a single component is a conjunction of one
		{`[[{"name": "framework", "version": "^2"}, {"name": "node", "version": ">=14.x"}]]`, true}, // the framework alias inside a conjunction
		{`[[{"name": "framework", "version": "^2"}, {"name": "cli", "version": "2.0.0"}]]`, false},
		{`[[{"name": "cli"}]]`, false}, // a component without a version matches nothing
		{`[[{"name": "cli", "version": null}]]`, false},
		{`[[{"name": "aws-cdk-lib.", "version": "^2"}]]`, true},
		{`[[{"name": "aws-cdk-lib", "version": "^2"}]]`, false},
		{`[[{"name": "node", "version": ">=999.x"}, {"name": "cli", "version": "1.0.0"}]]`, false}, // the last component matching isn't enough
		{`[[{"name": "language:", "version": "*"}]]`, false},                                       // no language, no language component
	} {
		n := notice(t, `{"title": "match", "overview": "match", "issueNumber": 1, "schemaVersion": "2", "components": [], "componentsV2": `+c.components+`}`)
		got := filter(t, FilterOptions{Notices: []Notice{n}, CLIVersion: "1.0.0", NodeVersion: nodeVersion, AssemblyDirectory: dir})
		if (len(got) == 1) != c.want {
			t.Errorf("components %s: matched %v, want match %v", c.components, titles(got), c.want)
		}
	}
}

func TestFilterDynamicValuesOfAllMatched(t *testing.T) {
	n := notice(t, `{"title": "t", "overview": "{resolve:node} {resolve:ENVIRONMENTS} {resolve:LANGUAGE} {resolve:MISSING}", "issueNumber": 1, "schemaVersion": "2", "components": [], "componentsV2": [[{"name": "cli", "version": ">5"}], [{"name": "node", "version": "*"}, {"name": "bootstrap", "version": "*"}, {"name": "language:go", "version": "*"}, {"name": "cli", "version": "*"}]]}`)
	got := filter(t, FilterOptions{Notices: []Notice{n}, CLIVersion: "1.0.0", NodeVersion: "20.0.0", Language: "go", Environments: []Environment{env("21", "a"), env("6", "b")}})
	want := map[string]string{"node": "20.0.0", "ENVIRONMENTS": "a,b", "LANGUAGE": "Go"}
	if len(got) != 1 || !reflect.DeepEqual(got[0].DynamicValues, want) {
		t.Fatalf("matched %+v, want dynamic values %v", got, want)
	}
	if !strings.Contains(got[0].Format(), "Overview: 20.0.0 a,b Go\n\t          {resolve:MISSING}\n") {
		t.Errorf("Format() = %q", got[0].Format())
	}
}

func TestFilterSchemaVersions(t *testing.T) {
	dir := treeDir(t, "built-with-2_12_0")
	for _, c := range []struct {
		name, raw string
		want      bool
	}{
		{"schemaVersion 1 ignores componentsV2", `{"title": "v1", "overview": "o", "issueNumber": 1, "schemaVersion": "1", "components": [{"name": "cli", "version": ">=999.0.0"}], "componentsV2": [{"name": "cli", "version": "<=1.0.0"}]}`, false},
		{"schemaVersion 2 falls back to components when componentsV2 is absent", `{"title": "v2", "overview": "o", "issueNumber": 1, "schemaVersion": "2", "components": [{"name": "cli", "version": "<=1.0.0"}]}`, true},
		{"schemaVersion 2 falls back to components when componentsV2 is null", `{"title": "v2", "overview": "o", "issueNumber": 1, "schemaVersion": "2", "components": [{"name": "cli", "version": "<=1.0.0"}], "componentsV2": null}`, true},
		{"schemaVersion 2 uses an empty componentsV2", `{"title": "v2", "overview": "o", "issueNumber": 1, "schemaVersion": "2", "components": [{"name": "cli", "version": "<=1.0.0"}], "componentsV2": []}`, false},
		{"schemaVersion 2 uses componentsV2 for DNF matching", `{"title": "v2", "overview": "o", "issueNumber": 1, "schemaVersion": "2", "components": [{"name": "cli", "version": ">=999.0.0"}], "componentsV2": [[{"name": "cli", "version": "<=1.0.0"}, {"name": "node", "version": ">=14.x"}]]}`, true},
	} {
		got := filter(t, FilterOptions{Notices: notices(t, c.raw), CLIVersion: "1.0.0", NodeVersion: nodeVersion, AssemblyDirectory: dir})
		if (len(got) == 1) != c.want {
			t.Errorf("%s: matched %v, want match %v", c.name, titles(got), c.want)
		}
	}
}

func TestFilterTree(t *testing.T) {
	// M.7-D5: no assembly directory reads no tree, and says nothing.
	io, r := testIO()
	if _, err := Filter(t.Context(), io, FilterOptions{}); err != nil || len(r.Messages()) != 0 {
		t.Errorf("Filter without a directory = %v, messages %+v; want no messages", err, r.Messages())
	}

	// A directory without a tree is a trace message, as upstream's missing cdk.out/tree.json is.
	io, r = testIO()
	if _, err := Filter(t.Context(), io, FilterOptions{AssemblyDirectory: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if msgs := r.Messages(); len(msgs) != 1 || msgs[0].Level != iohost.LevelTrace || !strings.HasPrefix(msgs[0].Text, "Failed to get tree.json file: ") || !strings.HasSuffix(msgs[0].Text, ". Proceeding with empty tree.") {
		t.Errorf("messages = %+v, want the trace about tree.json", msgs)
	}
	r.Err = os.ErrPermission
	if _, err := Filter(t.Context(), io, FilterOptions{AssemblyDirectory: t.TempDir()}); err != os.ErrPermission {
		t.Errorf("Filter with a failing host: error = %v, want the host's", err)
	}

	// Only constructs with both a class and a version are components.
	dir := t.TempDir()
	tree := `{"tree": {"id": "App", "path": "", "constructInfo": {"fqn": "aws-cdk-lib.App", "version": ""}, "children": {"A": {"id": "A", "path": "A", "constructInfo": {"fqn": "", "version": "2.0.0"}}, "B": {"id": "B", "path": "B", "constructInfo": {"fqn": "aws-cdk-lib.Stack", "version": "2.0.0"}}}}}`
	if err := os.WriteFile(filepath.Join(dir, "tree.json"), []byte(tree), 0o644); err != nil {
		t.Fatal(err)
	}
	io, _ = testIO()
	got, err := treeComponents(t.Context(), io, dir)
	if want := []actual{{name: "aws-cdk-lib.Stack", version: "2.0.0"}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("treeComponents = %+v, %v; want %+v", got, err, want)
	}
}

func TestParseNotice(t *testing.T) {
	raw := `{"title": "t", "issueNumber": 7, "overview": "o", "components": [{"name": "cli", "version": "1"}, [{"name": "node", "version": "2"}]], "schemaVersion": "1", "severity": "warning", "unknown": {"kept": true}}`
	n := notice(t, raw)
	one, two := "1", "2"
	want := Notice{Title: "t", IssueNumber: 7, Overview: "o", Components: []Conjunction{{{Name: "cli", Version: &one}}, {{Name: "node", Version: &two}}}, SchemaVersion: "1", Severity: "warning", Raw: []byte(raw)}
	if !reflect.DeepEqual(n, want) {
		t.Errorf("ParseNotice = %+v, want %+v", n, want)
	}
	for _, bad := range []string{`[]`, `{"issueNumber": "7"}`, `{"components": [5]}`, `{"components": [[5]]}`} {
		if _, err := ParseNotice([]byte(bad)); err == nil {
			t.Errorf("ParseNotice(%s) succeeded, want an error", bad)
		}
	}
}
