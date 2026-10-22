// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/codes"
)

// tree is a synthetic upstream tree: file contents by path from the repository root.
type tree map[string]string

// with returns a copy of t with the given files set, or removed where the content is "-".
func (t tree) with(kv ...string) tree {
	c := maps.Clone(t)
	for i := 0; i < len(kv); i += 2 {
		if kv[i+1] == "-" {
			delete(c, kv[i])
		} else {
			c[kv[i]] = kv[i+1]
		}
	}
	return c
}

// tarball builds a gzipped tarball of t shaped like GitHub's, with a directory entry and every file under one top-level directory.
func (t tree) tarball(tb testing.TB) []byte {
	tb.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "aws-cdk-cli-abc/", Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
		tb.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(t)) {
		body := t[name]
		if err := tw.WriteHeader(&tar.Header{Name: "aws-cdk-cli-abc/" + name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}); err != nil {
			tb.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			tb.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		tb.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		tb.Fatal(err)
	}
	return buf.Bytes()
}

// snapshot reads t back through readSnapshot.
func (t tree) snapshot(tb testing.TB) *snapshot {
	tb.Helper()
	s, err := readSnapshot(bytes.NewReader(t.tarball(tb)))
	if err != nil {
		tb.Fatal(err)
	}
	return s
}

// registry writes a message registry in upstream's shape, from entries of "key maker payload description".
func registry(entries ...string) string {
	var b strings.Builder
	b.WriteString("import * as make from './message-maker';\n\nexport const IO = {\n  // Default\n")
	for _, e := range entries {
		f := strings.SplitN(e, " ", 4)
		typ := ""
		if f[2] != "-" {
			typ = "<" + f[2] + ">"
		}
		b.WriteString("  " + f[0] + ": make." + f[1] + typ + "({\n    code: '" + f[0] + "',\n    description: '" + f[3] + "',\n  }),\n")
	}
	b.WriteString("};\n")
	return b.String()
}

func bootstrapTemplate(version string) string {
	return "Resources:\n  CdkBootstrapVersion:\n    Type: AWS::SSM::Parameter\n    Properties:\n      Type: String\n      Value: '" + version + "'\nOutputs:\n  BucketName:\n    Value: x\n  BootstrapVersion:\n    Description: The version of the bootstrap resources that are currently mastered\n      in this stack\n    # This value is purposely duplicated here.\n    Value: '" + version + "'\n"
}

func yarnLockFile(serviceSpec, mime, other string) string {
	return "# This file is generated.\n\n__metadata:\n  version: 8\n\n\"@aws-cdk/aws-service-spec@npm:^0.1.212\":\n  version: " + serviceSpec + "\n  resolution: \"@aws-cdk/aws-service-spec@npm:" + serviceSpec + "\"\n\n\"@aws-cdk/aws-service-spec-types@npm:^0.0.278\":\n  version: 0.0.278\n\n\"mime@npm:1.6.0\":\n  version: 1.6.0\n\n\"mime@npm:^2, mime@npm:^2.5\":\n  version: " + mime + "\n\n\"mime-types@npm:^2.1.12\":\n  version: 2.1.35\n\n\"other@npm:^1\":\n  version: " + other + "\n"
}

// base is the synthetic tree at the pin: one file in each watched area, and some that aren't watched.
var base = tree{
	codes.UpstreamPath:                                                registry("CDK_TOOLKIT_I1000 info Duration Provides synthesis times.", "CDK_TOOLKIT_I1001 debug - Cloud assembly ready.", "CDK_ASSEMBLY_E1002 error - The app failed."),
	versionFile:                                                       `{"schemaHash": "abc", "$comment": "Do not hold back the version.", "revision": 54}`,
	schemaDir + "cloud-assembly.schema.json":                          `{"$schema": "x"}`,
	schemaDir + "assets.schema.json":                                  `{"$schema": "y"}`,
	bootstrapFile:                                                     bootstrapTemplate("32"),
	toolkitLib + "lib/index.ts":                                       "export * from './toolkit';\n",
	toolkitLib + "lib/actions/deploy/index.ts":                        "export interface DeployOptions {\n  readonly stacks: StackSelector;\n  readonly roleArn?: string;\n}\n",
	toolkitLib + "lib/api/deployments/deploy-stack.ts":                "export async function deployStack() {}\n",
	toolkitLib + "lib/api/aws-auth/sdk.ts":                            "export class SDK {}\n",
	toolkitLib + "test/actions/deploy.test.ts":                        "test('deploys', () => {});\n",
	toolkitLib + "test/_fixtures/two-stacks/cdk.out/manifest.json":    `{"version": "54.0.0"}`,
	toolkitLib + "test/_fixtures/two-stacks/index.ts":                 "new App();\n",
	toolkitLib + "NOTICE":                                             "AWS Cloud Development Kit (AWS CDK)\nCopyright Amazon.com, Inc.\n",
	toolkitLib + "package.json":                                       `{"version": "0.0.0"}`,
	"packages/@aws-cdk/cloudformation-diff/lib/diff/types.ts":         "export class TemplateDiff {}\n",
	"packages/@aws-cdk/integ-runner/lib/runner.ts":                    "export class Runner {}\n",
	"packages/aws-cdk/lib/cli/cli.ts":                                 "export async function exec() {}\n",
	yarnLock:                                                          yarnLockFile("0.1.212", "2.6.0", "1.0.0"),
	".github/workflows/release.yml":                                   "name: release\n",
	"packages/@aws-cdk/cloud-assembly-schema/test/fixtures/x/a.json":  `{}`,
	"packages/@aws-cdk/cloud-assembly-api/test/fixtures/y/manifest.j": `{}`,
}
