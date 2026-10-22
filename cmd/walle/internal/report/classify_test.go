// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/codes"
)

func TestClassify(t *testing.T) {
	tests := map[string]string{
		codes.UpstreamPath: areaRegistry,
		toolkitLib + "lib/api/io/private/level-priority.ts": "toolkit-lib api/io",
		toolkitLib + "lib/api/io/toolkit-action.ts":         "toolkit-lib api/io",
		versionFile:                     areaSchema,
		schemaDir + "integ.schema.json": areaSchema,
		"packages/@aws-cdk/cloud-assembly-schema/lib/manifest.ts": "cloud-assembly-schema",
		bootstrapFile: areaBootstrap,
		"packages/aws-cdk/lib/api/bootstrap/bootstrap-environment.ts":          "",
		toolkitLib + "lib/index.ts":                                            "toolkit-lib exports",
		toolkitLib + "lib/toolkit/toolkit.ts":                                  "toolkit-lib toolkit",
		toolkitLib + "lib/actions/deploy/index.ts":                             "toolkit-lib actions",
		toolkitLib + "lib/payloads/deploy.ts":                                  "toolkit-lib payloads",
		toolkitLib + "lib/api/aws-auth/sdk.ts":                                 "toolkit-lib api/aws-auth",
		toolkitLib + "lib/api/cloud-assembly/source-builder.ts":                "toolkit-lib api/cloud-assembly",
		toolkitLib + "lib/api/tags/tags.ts":                                    "toolkit-lib api/tags",
		toolkitLib + "lib/api/plugin/plugin.ts":                                "toolkit-lib api/plugin",
		toolkitLib + "lib/api/source-tracing/index.ts":                         "toolkit-lib api/source-tracing",
		toolkitLib + "lib/api/deployments/deploy-stack.ts":                     "toolkit-lib engine",
		toolkitLib + "lib/api/rwlock.ts":                                       "toolkit-lib engine",
		toolkitLib + "lib/api/iox.ts":                                          "toolkit-lib engine",
		toolkitLib + "lib/actionsx/a.ts":                                       "toolkit-lib engine",
		toolkitLib + "lib/context-providers/vpcs.ts":                           "toolkit-lib engine",
		"packages/@aws-cdk/cloudformation-diff/lib/diff/types.ts":              "cloudformation-diff",
		"packages/@aws-cdk/cdk-assets-lib/lib/publishing.ts":                   "cdk-assets-lib",
		"packages/@aws-cdk/cloud-assembly-api/lib/cloud-assembly.ts":           "cloud-assembly-api",
		toolkitLib + "test/_fixtures/two-stacks/cdk.out/manifest.json":         areaFixtures,
		toolkitLib + "test/_fixtures/cloud-assembly-trees/v1/tree.json":        areaFixtures,
		"packages/@aws-cdk/cloud-assembly-api/test/fixtures/depends/m.json":    areaFixtures,
		"packages/@aws-cdk/cloud-assembly-schema/test/fixtures/high/m.json":    areaFixtures,
		toolkitLib + "test/_fixtures/two-stacks/index.ts":                      "",
		toolkitLib + "test/actions/deploy.test.ts":                             "",
		"packages/@aws-cdk/cloudformation-diff/test/diff.test.ts":              "",
		toolkitLib + "NOTICE":                                                  areaLicensing,
		"packages/aws-cdk/NOTICE":                                              areaLicensing,
		"packages/aws-cdk/THIRD_PARTY_LICENSES":                                areaLicensing,
		"packages/@aws-cdk/cdk-assets-lib/THIRD_PARTY_LICENSES":                areaLicensing,
		"packages/@aws-cdk/integ-runner/THIRD_PARTY_LICENSES":                  "",
		"packages/cdk-assets/NOTICE":                                           "",
		"packages/@aws-cdk/integ-runner/lib/runner.ts":                         "",
		"packages/@aws-cdk/user-input-gen/lib/index.ts":                        "",
		"packages/@aws-cdk-testing/cli-integ/lib/with-cdk-app.ts":              "",
		"packages/aws-cdk/lib/cli/cli.ts":                                      "",
		toolkitLib + "package.json":                                            "",
		yarnLock:                                                               "",
		"packages/@aws-cdk/toolkit-lib-x/lib/index.ts":                         "",
		"packages/@aws-cdk/cloud-assembly-schema/schema-x/cloud-assembly.json": "",
	}
	for name, want := range tests {
		if got := classify(name); got != want {
			t.Errorf("classify(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestDiffedAndKept(t *testing.T) {
	for _, a := range []string{areaBootstrap, "toolkit-lib toolkit", "toolkit-lib actions", "toolkit-lib payloads", "toolkit-lib api/io"} {
		if !diffed(a) {
			t.Errorf("diffed(%q) = false, want true", a)
		}
	}
	for _, a := range []string{areaRegistry, areaSchema, areaFixtures, areaLicensing, "toolkit-lib engine", "toolkit-lib exports", "toolkit-lib api/aws-auth", "cloudformation-diff", ""} {
		if diffed(a) {
			t.Errorf("diffed(%q) = true, want false", a)
		}
	}
	for name, want := range map[string]bool{
		yarnLock:                                   true,
		codes.UpstreamPath:                         true,
		versionFile:                                true,
		bootstrapFile:                              true,
		toolkitLib + "lib/payloads/x.ts":           true,
		toolkitLib + "lib/api/deployments/x.ts":    false,
		toolkitLib + "NOTICE":                      false,
		"packages/aws-cdk/lib/cli/cli.ts":          false,
		toolkitLib + "test/actions/deploy.test.ts": false,
	} {
		if got := keepContent(name); got != want {
			t.Errorf("keepContent(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestAreaOrder(t *testing.T) {
	want := []string{areaRegistry, areaSchema, areaBootstrap, "toolkit-lib exports", "toolkit-lib toolkit", "toolkit-lib actions", "toolkit-lib payloads", "toolkit-lib api/io", "toolkit-lib api/aws-auth", "toolkit-lib api/cloud-assembly", "toolkit-lib api/tags", "toolkit-lib api/plugin", "toolkit-lib api/source-tracing", "toolkit-lib engine", "cloudformation-diff", "cdk-assets-lib", "cloud-assembly-api", "cloud-assembly-schema", areaFixtures, areaLicensing}
	for i, a := range want {
		if got := areaOrder(a); got != i {
			t.Errorf("areaOrder(%q) = %d, want %d", a, got, i)
		}
	}
	if got := areaOrder("unknown"); got != len(want) {
		t.Errorf("areaOrder(unknown) = %d, want %d", got, len(want))
	}
}

// watchedTree is base with a change in every watched area.
var watchedTree = base.with(
	codes.UpstreamPath, registry("CDK_TOOLKIT_I1000 info Duration Provides synthesis times.", "CDK_TOOLKIT_I1001 trace AssemblyData Cloud assembly is ready.", "CDK_TOOLKIT_I1003 warn - A new warning."),
	versionFile, `{"schemaHash": "def", "$comment": "Do not hold back the version.", "revision": 55}`,
	schemaDir+"cloud-assembly.schema.json", `{"$schema": "x", "new": true}`,
	schemaDir+"integ.schema.json", `{}`,
	bootstrapFile, bootstrapTemplate("33"),
	toolkitLib+"lib/actions/deploy/index.ts", "export interface DeployOptions {\n  readonly stacks: StackSelector;\n  readonly roleArn?: string;\n  readonly changeSetName?: string;\n}\n",
	toolkitLib+"lib/api/deployments/deploy-stack.ts", "export async function deployStack(options) {}\n",
	toolkitLib+"lib/api/deployments/hotswap.ts", "export {}\n",
	"packages/@aws-cdk/cloudformation-diff/lib/diff/types.ts", "-",
	toolkitLib+"test/_fixtures/two-stacks/cdk.out/manifest.json", `{"version": "55.0.0"}`,
	toolkitLib+"NOTICE", "AWS Cloud Development Kit (AWS CDK)\nCopyright Amazon.com, Inc.\nThird party: x\n",
	yarnLock, yarnLockFile("0.1.213", "2.6.1", "1.0.0"),
	toolkitLib+"test/actions/deploy.test.ts", "test('deploys again', () => {});\n",
	".github/workflows/release.yml", "name: release2\n",
)

func TestCompare(t *testing.T) {
	c := compare(base.snapshot(t), watchedTree.snapshot(t))
	if !c.watched() {
		t.Error("watched() = false, want true")
	}
	var got []string
	for _, a := range slices.Sorted(maps.Keys(c.Areas)) {
		for _, f := range c.Areas[a] {
			got = append(got, fmt.Sprintf("%s: %s %s", a, f.Kind, f.Path))
		}
	}
	want := []string{
		"bootstrap: modified " + bootstrapFile,
		"cloudformation-diff: removed packages/@aws-cdk/cloudformation-diff/lib/diff/types.ts",
		"fixtures: modified " + toolkitLib + "test/_fixtures/two-stacks/cdk.out/manifest.json",
		"licensing: modified " + toolkitLib + "NOTICE",
		"registry: modified " + codes.UpstreamPath,
		"schema: modified " + schemaDir + "cloud-assembly.schema.json",
		"schema: added " + schemaDir + "integ.schema.json",
		"schema: modified " + versionFile,
		"toolkit-lib actions: modified " + toolkitLib + "lib/actions/deploy/index.ts",
		"toolkit-lib engine: modified " + toolkitLib + "lib/api/deployments/deploy-stack.ts",
		"toolkit-lib engine: added " + toolkitLib + "lib/api/deployments/hotswap.ts",
	}
	if !slices.Equal(got, want) {
		t.Errorf("areas =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if c.Unwatched != 2 {
		t.Errorf("Unwatched = %d, want 2 (the test and the workflow; yarn.lock counts through its versions)", c.Unwatched)
	}

	r := c.Registry
	if r.Err != "" {
		t.Fatalf("Registry.Err = %s", r.Err)
	}
	if len(r.Added) != 1 || r.Added[0].Code != "CDK_TOOLKIT_I1003" || r.Added[0].Maker != "warn" {
		t.Errorf("Added = %+v, want CDK_TOOLKIT_I1003 at warn", r.Added)
	}
	if len(r.Removed) != 1 || r.Removed[0].Code != "CDK_ASSEMBLY_E1002" {
		t.Errorf("Removed = %+v, want CDK_ASSEMBLY_E1002", r.Removed)
	}
	wantChanged := []entryChange{{Code: "CDK_TOOLKIT_I1001", Fields: []string{"level: debug → trace", "payload: none → AssemblyData", "description: Cloud assembly ready. → Cloud assembly is ready."}}}
	if fmt.Sprint(r.Changed) != fmt.Sprint(wantChanged) {
		t.Errorf("Changed = %v, want %v", r.Changed, wantChanged)
	}

	if c.Revision != [2]string{"54", "55"} {
		t.Errorf("Revision = %v, want [54 55]", c.Revision)
	}
	if c.Bootstrap != [2]string{"32", "33"} {
		t.Errorf("Bootstrap = %v, want [32 33]", c.Bootstrap)
	}
	wantDeps := []depChange{{"@aws-cdk/aws-service-spec", []string{"0.1.212"}, []string{"0.1.213"}}, {"mime", []string{"1.6.0", "2.6.0"}, []string{"1.6.0", "2.6.1"}}}
	if fmt.Sprint(c.Deps) != fmt.Sprint(wantDeps) {
		t.Errorf("Deps = %v, want %v", c.Deps, wantDeps)
	}
	if got := slices.Sorted(maps.Keys(c.Diffs)); !slices.Equal(got, []string{toolkitLib + "lib/actions/deploy/index.ts", bootstrapFile}) {
		t.Errorf("diffed files = %v, want the bootstrap template and the action", got)
	}
	if d := c.Diffs[toolkitLib+"lib/actions/deploy/index.ts"]; !strings.Contains(d, "\n+  readonly changeSetName?: string;\n") {
		t.Errorf("the action's diff doesn't add changeSetName:\n%s", d)
	}
}

func TestCompareNothingWatched(t *testing.T) {
	next := base.with(
		toolkitLib+"test/actions/deploy.test.ts", "test('deploys again', () => {});\n",
		toolkitLib+"test/_fixtures/two-stacks/index.ts", "new App({});\n",
		toolkitLib+"package.json", `{"version": "0.0.0", "dependencies": {}}`,
		"packages/@aws-cdk/integ-runner/lib/runner.ts", "-",
		"packages/aws-cdk/lib/cli/cli.ts", "export async function exec(args) {}\n",
		yarnLock, yarnLockFile("0.1.212", "2.6.0", "1.1.0"),
	)
	c := compare(base.snapshot(t), next.snapshot(t))
	if c.watched() {
		t.Errorf("watched() = true, want false; areas %v, deps %v", c.Areas, c.Deps)
	}
	if c.Unwatched != 5 {
		t.Errorf("Unwatched = %d, want 5", c.Unwatched)
	}
	if c.Revision != [2]string{"54", "54"} || c.Bootstrap != [2]string{"32", "32"} {
		t.Errorf("Revision = %v, Bootstrap = %v; want them unchanged", c.Revision, c.Bootstrap)
	}

	// A dependency's version alone is a watched change.
	c = compare(base.snapshot(t), base.with(yarnLock, yarnLockFile("0.1.213", "2.6.0", "1.0.0")).snapshot(t))
	if !c.watched() || len(c.Areas) != 0 || len(c.Deps) != 1 {
		t.Errorf("a service spec bump: watched() = %v, areas %v, deps %v; want watched through deps alone", c.watched(), c.Areas, c.Deps)
	}
}

func TestCompareRegistry(t *testing.T) {
	// A change to the registry file that changes no entry still shows the area.
	c := compare(base.snapshot(t), base.with(codes.UpstreamPath, base[codes.UpstreamPath]+"// trailing comment\n").snapshot(t))
	if _, ok := c.Areas[areaRegistry]; !ok || c.Registry.Added != nil || c.Registry.Removed != nil || c.Registry.Changed != nil || c.Registry.Err != "" {
		t.Errorf("areas %v, registry %+v; want the area with no entry changes", c.Areas, c.Registry)
	}
	if !c.watched() {
		t.Error("a changed area with no dependency change: watched() = false, want true")
	}

	// A registry the parser no longer understands is reported, not fatal.
	c = compare(base.snapshot(t), base.with(codes.UpstreamPath, "export const IO = {\n  CDK_TOOLKIT_I1000: make.shout({\n  }),\n};\n").snapshot(t))
	if !strings.Contains(c.Registry.Err, "unknown maker make.shout") {
		t.Errorf("Registry.Err = %q, want the parser's error", c.Registry.Err)
	}
	c = compare(base.with(codes.UpstreamPath, "nonsense").snapshot(t), base.snapshot(t))
	if !strings.HasPrefix(c.Registry.Err, "the earlier registry: ") {
		t.Errorf("Registry.Err = %q, want it to name the earlier registry", c.Registry.Err)
	}

	// The registry is not compared when it didn't change.
	c = compare(base.snapshot(t), base.snapshot(t))
	if c.Registry.Added != nil || c.Registry.Err != "" || c.watched() || c.Unwatched != 0 {
		t.Errorf("identical trees: %+v", c)
	}
}

func TestSchemaRevision(t *testing.T) {
	for in, want := range map[string]string{
		`{"revision": 54}`:                   "54",
		`{"schemaHash": "x", "revision": 7}`: "7",
		`{"revision": "54"}`:                 "",
		`{}`:                                 "",
		`not json`:                           "",
	} {
		if got := schemaRevision([]byte(in)); got != want {
			t.Errorf("schemaRevision(%s) = %q, want %q", in, got, want)
		}
	}
	if got := schemaRevision(nil); got != "" {
		t.Errorf("schemaRevision(nil) = %q", got)
	}
}

func TestBootstrapVersion(t *testing.T) {
	if got := bootstrapVersion([]byte(bootstrapTemplate("32"))); got != "32" {
		t.Errorf("bootstrapVersion = %q, want 32", got)
	}
	// The SSM parameter's value, CdkBootstrapVersion, is not the output.
	if got := bootstrapVersion([]byte("Resources:\n  CdkBootstrapVersion:\n    Type: AWS::SSM::Parameter\n    Value: '31'\n")); got != "" {
		t.Errorf("bootstrapVersion of a template without the output = %q, want empty", got)
	}
	if got := bootstrapVersion([]byte("Outputs:\n  BootstrapVersion:\n    Description: x\n  Other:\n    Value: '30'\n")); got != "" {
		t.Errorf("bootstrapVersion took another output's value: %q", got)
	}
}

func TestResolved(t *testing.T) {
	lock := []byte(yarnLockFile("0.1.212", "2.6.0", "1.0.0"))
	for pkg, want := range map[string][]string{
		"@aws-cdk/aws-service-spec":       {"0.1.212"},
		"@aws-cdk/aws-service-spec-types": {"0.0.278"},
		"mime":                            {"1.6.0", "2.6.0"},
		"mime-types":                      {"2.1.35"},
		"other":                           {"1.0.0"},
		"missing":                         nil,
	} {
		if got := resolved(lock, pkg); !slices.Equal(got, want) {
			t.Errorf("resolved(%s) = %v, want %v", pkg, got, want)
		}
	}
	if got := resolved([]byte("\"mime@npm:^2\":\r\n  version: \"2.6.0\"\r\n"), "mime"); !slices.Equal(got, []string{"2.6.0"}) {
		t.Errorf("resolved with CRLF and a quoted version = %v", got)
	}
	// Versions are sorted and listed once, whatever the entries' order.
	lock = []byte("\"mime@npm:^3\":\n  version: 3.0.0\n\n\"mime@npm:^2\":\n  version: 2.6.0\n\n\"mime@npm:2.6.0\":\n  version: 2.6.0\n")
	if got := resolved(lock, "mime"); !slices.Equal(got, []string{"2.6.0", "3.0.0"}) {
		t.Errorf("resolved = %v, want [2.6.0 3.0.0]", got)
	}
	// An entry can begin with another package's alias of this one.
	lock = []byte("\"mime-cjs@npm:mime@^2, mime@npm:^2.6\":\n  version: 2.6.0\n")
	if got := resolved(lock, "mime"); !slices.Equal(got, []string{"2.6.0"}) {
		t.Errorf("resolved behind an alias = %v, want [2.6.0]", got)
	}
}
