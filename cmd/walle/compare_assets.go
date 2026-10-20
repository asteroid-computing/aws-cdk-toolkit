// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/zip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/upstream"
)

// compareAssetsCmd checks the toolkit's file asset publishing against a real account, beside the CLI's: H.2's interoperability check, which replaces its "Lambda code assets deploy" and "re-runs skip the upload" (H.2-D9).
//
// It writes an assembly with one stack, walle-compare-assets-<random>, whose Python Lambda function's code is a zip directory asset holding index.py and an executable run.sh, behind a custom resource whose handler fails unless run.sh is executable, and a plain file asset beside it.
// The toolkit publishes both assets, and the CLI deploys the stack, which must succeed, so Lambda took the toolkit's zip with run.sh's mode, and must leave each object with one version, so the CLI found them published.
// Then the code changes, and the CLI's deployment publishes the new asset; the toolkit must find it published, and publishing it must upload nothing.
// Then the toolkit zips the changed code, and its zip must hold the same entries as the CLI's .cache zip of it: the same names, CRCs, sizes and modes, with any difference in their order reported.
// Last, publish-assets is judged by the CLI's cdk publish-assets (H.5-D6): the toolkit's PublishAssets publishes the assets of a two-stack app, and the CLI's command, run on the same assembly, must find them all published; then the CLI publishes the app with one asset changed, and PublishAssets must find nothing left to publish.
//
// The stack is deleted, and every version of the test objects, at the end, whatever happened; it holds a function, its role, which has no permissions, and the custom resource, which cost nothing at rest.
type compareAssetsCmd struct {
	Profile string `help:"AWS profile to use; empty means the default credentials, which may come from instance metadata."`
	Region  string `help:"AWS region to use; empty means AWS_REGION or AWS_DEFAULT_REGION, one of which must then be set."`
}

func (c *compareAssetsCmd) Run(r *repo) (err error) {
	cdk, err := pinnedCDK(r)
	if err != nil {
		return err
	}
	region, env, err := awsEnv(c.Profile, c.Region)
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "walle-compare-assets-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	suffix := make([]byte, 4)
	rand.Read(suffix)
	stack := "walle-compare-assets-" + hex.EncodeToString(suffix)

	assetcheck := func(args ...string) (string, error) {
		flags := []string{"run", "./internal/tools/assetcheck", "-region", region}
		if c.Profile != "" {
			flags = append(flags, "-profile", c.Profile)
		}
		cmd := exec.Command("go", append(flags, args...)...)
		cmd.Dir = r.root
		cmd.Env = append(os.Environ(), env...)
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("assetcheck %v: %w", args, err)
		}
		return string(out), nil
	}
	cli := func(dir string, args ...string) error {
		fmt.Fprintf(os.Stderr, "==> cdk %s %v\n", upstream.CLIVersion, args)
		return runEnv(work, env, cdk, append(args, "--app", dir, "--no-notices")...)
	}

	first, err := writeAssetsAssembly(work, "first", stack, hex.EncodeToString(suffix), "first")
	if err != nil {
		return err
	}
	second, err := writeAssetsAssembly(work, "second", stack, hex.EncodeToString(suffix), "second")
	if err != nil {
		return err
	}
	defer func() {
		fmt.Fprintf(os.Stderr, "==> deleting stack %s and the test objects\n", stack)
		if derr := cli(second, "destroy", stack, "--force"); derr != nil {
			err = fmt.Errorf("%w; and deleting stack %s failed, so delete it yourself: %v", err, stack, derr)
		}
		for _, dir := range []string{first, second} {
			if _, derr := assetcheck("delete", dir); derr != nil {
				err = fmt.Errorf("%w; and deleting the objects of %s failed, so delete them yourself: %v", err, dir, derr)
			}
		}
	}()

	// The toolkit publishes; the CLI deploys, finding everything published.
	if err := wantPublished(assetcheck, first, 2, 0); err != nil {
		return err
	}
	if err := cli(first, "deploy", stack, "--require-approval", "never"); err != nil {
		return fmt.Errorf("the CLI's deployment of the assets the toolkit published failed: %w", err)
	}
	if err := wantVersions(assetcheck, first); err != nil {
		return err
	}

	// The CLI publishes the changed code; the toolkit finds it published and uploads nothing.
	if err := cli(second, "deploy", stack, "--require-approval", "never"); err != nil {
		return err
	}
	out, err := assetcheck("is-published", second)
	if err != nil {
		return err
	}
	var published map[string]bool
	if err := json.Unmarshal([]byte(out), &published); err != nil {
		return fmt.Errorf("assetcheck is-published: %w", err)
	}
	for id, ok := range published {
		if !ok {
			return fmt.Errorf("the toolkit doesn't find asset %s, which the CLI published, published", id)
		}
	}
	if err := wantPublished(assetcheck, second, 0, 2); err != nil {
		return err
	}
	if err := wantVersions(assetcheck, second); err != nil {
		return err
	}

	// The toolkit's zip of the changed code holds the CLI's entries.
	ours := filepath.Join(work, "toolkit.zip")
	if _, err := assetcheck("zip", filepath.Join(second, "asset.code"), ours); err != nil {
		return err
	}
	theirs, err := filepath.Glob(filepath.Join(second, ".cache", "*.zip"))
	if err != nil || len(theirs) != 1 {
		return fmt.Errorf("the CLI left %q in %s, want its one zip: %v", theirs, filepath.Join(second, ".cache"), err)
	}
	if err := sameZipEntries(ours, theirs[0]); err != nil {
		return err
	}
	return comparePublishAssets(work, hex.EncodeToString(suffix), assetcheck, func(dir string) (string, error) {
		args := []string{"publish-assets", "--unstable=publish-assets", "--app", dir, "--no-notices"}
		fmt.Fprintf(os.Stderr, "==> cdk %s %v\n", upstream.CLIVersion, args)
		cmd := exec.Command(cdk, args...)
		cmd.Dir = work
		cmd.Env = append(os.Environ(), env...)
		out, err := cmd.CombinedOutput()
		os.Stderr.Write(out)
		if err != nil {
			return "", fmt.Errorf("cdk publish-assets: %w", err)
		}
		return string(out), nil
	})
}

// comparePublishAssets checks the toolkit's PublishAssets against the CLI's cdk publish-assets, which cliPublishAssets runs on an assembly directory and returns the output of, on a two-stack app written under work for run (H.5-D6).
// The objects of both versions of the app are deleted at the end, whatever happened.
func comparePublishAssets(work, run string, assetcheck func(...string) (string, error), cliPublishAssets func(dir string) (string, error)) (err error) {
	first, err := writePublishAssetsAssembly(work, "publish-first", run, "first")
	if err != nil {
		return err
	}
	second, err := writePublishAssetsAssembly(work, "publish-second", run, "second")
	if err != nil {
		return err
	}
	defer func() {
		for _, dir := range []string{first, second} {
			if _, derr := assetcheck("delete", dir); derr != nil {
				err = fmt.Errorf("%w; and deleting the objects of %s failed, so delete them yourself: %v", err, dir, derr)
			}
		}
	}()

	// The toolkit publishes both stacks' assets; the CLI finds them all published.
	if err := wantPublishAssets(assetcheck, first, 2); err != nil {
		return err
	}
	out, err := cliPublishAssets(first)
	if err != nil {
		return err
	}
	if !strings.Contains(out, "All assets are already published") {
		return fmt.Errorf("the CLI's publish-assets didn't find the assets the toolkit published already published")
	}

	// The CLI publishes the changed asset; the toolkit finds nothing left to publish.
	if out, err = cliPublishAssets(second); err != nil {
		return err
	}
	if !strings.Contains(out, "Assets published successfully") {
		return fmt.Errorf("the CLI's publish-assets didn't publish the changed asset")
	}
	return wantPublishAssets(assetcheck, second, 0)
}

// wantPublishAssets publishes the assets of the assembly in dir with the toolkit's PublishAssets, and fails unless it publishes n of them.
func wantPublishAssets(assetcheck func(...string) (string, error), dir string, n int) error {
	out, err := assetcheck("publish-assets", dir)
	if err != nil {
		return err
	}
	var got struct {
		Published []string `json:"published"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		return fmt.Errorf("assetcheck publish-assets: %w", err)
	}
	if len(got.Published) != n {
		return fmt.Errorf("the toolkit's PublishAssets published %q, want %d assets", got.Published, n)
	}
	return nil
}

// writePublishAssetsAssembly writes, in the directory name under work, an assembly with two environment-agnostic stacks, walle-publish-assets-a and walle-publish-assets-b, published with the default bootstrap's roles and staging bucket, and returns the directory.
// Each stack has one plain file asset, keyed by the SHA-256 of its content and run, so that each run has objects of its own; a's content is the same in every version, and b's holds version, so that only b's asset changes between versions.
// The stacks are never deployed, so their templates are as small as CloudFormation allows.
func writePublishAssetsAssembly(work, name, run, version string) (string, error) {
	dir := filepath.Join(work, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	const qualifier = "hnb659fds"
	role := func(name string) string {
		return "arn:${AWS::Partition}:iam::${AWS::AccountId}:role/cdk-" + qualifier + "-" + name + "-${AWS::AccountId}-${AWS::Region}"
	}
	versionParameter := "/cdk-bootstrap/" + qualifier + "/version"
	artifacts := map[string]any{}
	for _, s := range []struct{ id, content string }{
		{"walle-publish-assets-a", `{"run": "` + run + `"}`},
		{"walle-publish-assets-b", `{"run": "` + run + `", "version": "` + version + `"}`},
	} {
		sum := sha256.Sum256([]byte(s.content + "\x00" + run))
		id := hex.EncodeToString(sum[:])
		file := s.id + ".data.json"
		manifest, err := json.Marshal(map[string]any{
			"version": "54.0.0",
			"files": map[string]any{id: map[string]any{
				"displayName": s.id + " Data",
				"source":      map[string]any{"path": file, "packaging": "file"},
				"destinations": map[string]any{"current_account-current_region": map[string]any{
					"bucketName":    "cdk-" + qualifier + "-assets-${AWS::AccountId}-${AWS::Region}",
					"objectKey":     id + ".json",
					"assumeRoleArn": role("file-publishing-role"),
				}},
			}},
		})
		if err != nil {
			return "", err
		}
		files := map[string]string{
			file:                    s.content,
			s.id + ".assets.json":   string(manifest),
			s.id + ".template.json": `{"Resources": {"Handle": {"Type": "AWS::CloudFormation::WaitConditionHandle"}}}`,
		}
		for f, content := range files {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(content), 0o644); err != nil {
				return "", err
			}
		}
		artifacts[s.id+".assets"] = map[string]any{
			"type":        "cdk:asset-manifest",
			"environment": "aws://unknown-account/unknown-region",
			"properties":  map[string]any{"file": s.id + ".assets.json", "requiresBootstrapStackVersion": 6, "bootstrapStackVersionSsmParameter": versionParameter},
		}
		artifacts[s.id] = map[string]any{
			"type":        "aws:cloudformation:stack",
			"environment": "aws://unknown-account/unknown-region",
			"properties": map[string]any{
				"templateFile":                      s.id + ".template.json",
				"assumeRoleArn":                     role("deploy-role"),
				"cloudFormationExecutionRoleArn":    role("cfn-exec-role"),
				"requiresBootstrapStackVersion":     6,
				"bootstrapStackVersionSsmParameter": versionParameter,
			},
			"dependencies": []string{s.id + ".assets"},
		}
	}
	assembly, err := json.Marshal(map[string]any{"version": "54.0.0", "artifacts": artifacts})
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), assembly, 0o644); err != nil {
		return "", err
	}
	return dir, nil
}

// wantPublished publishes the assets of the assembly in dir with the toolkit, and fails unless it uploads uploaded of them and finds found published already.
func wantPublished(assetcheck func(...string) (string, error), dir string, uploaded, found int) error {
	out, err := assetcheck("publish", dir)
	if err != nil {
		return err
	}
	var got struct {
		Uploaded []string `json:"uploaded"`
		Found    []string `json:"found"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		return fmt.Errorf("assetcheck publish: %w", err)
	}
	if len(got.Uploaded) != uploaded || len(got.Found) != found {
		return fmt.Errorf("the toolkit uploaded %q and found %q published, want %d uploaded and %d found", got.Uploaded, got.Found, uploaded, found)
	}
	return nil
}

// wantVersions fails unless each object of the assembly in dir has exactly one version, so that nobody uploaded what was published already.
func wantVersions(assetcheck func(...string) (string, error), dir string) error {
	out, err := assetcheck("versions", dir)
	if err != nil {
		return err
	}
	var got map[string]int
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		return fmt.Errorf("assetcheck versions: %w", err)
	}
	for id, n := range got {
		if n != 1 {
			return fmt.Errorf("asset %s's object has %d versions, want 1", id, n)
		}
	}
	return nil
}

// sameZipEntries fails unless the zips ours and theirs hold entries with the same names, CRCs, sizes and modes; it reports a difference in their order without failing, since the asset's key, not its bytes, decides what is published (H.2-D3).
func sameZipEntries(ours, theirs string) error {
	type entry struct {
		crc  uint32
		size uint64
		mode os.FileMode
	}
	read := func(path string) ([]string, map[string]entry, error) {
		r, err := zip.OpenReader(path)
		if err != nil {
			return nil, nil, err
		}
		defer r.Close()
		var names []string
		entries := map[string]entry{}
		for _, f := range r.File {
			names = append(names, f.Name)
			entries[f.Name] = entry{f.CRC32, f.UncompressedSize64, f.Mode()}
		}
		return names, entries, nil
	}
	ourNames, ourEntries, err := read(ours)
	if err != nil {
		return err
	}
	theirNames, theirEntries, err := read(theirs)
	if err != nil {
		return err
	}
	var diffs []string
	for _, n := range slices.Compact(slices.Sorted(slices.Values(slices.Concat(ourNames, theirNames)))) {
		o, inOurs := ourEntries[n]
		t, inTheirs := theirEntries[n]
		switch {
		case !inOurs || !inTheirs:
			diffs = append(diffs, fmt.Sprintf("%s: in the toolkit's %v, in the CLI's %v", n, inOurs, inTheirs))
		case o != t:
			diffs = append(diffs, fmt.Sprintf("%s: the toolkit's %+v, the CLI's %+v", n, o, t))
		}
	}
	if !slices.Equal(ourNames, theirNames) {
		fmt.Fprintf(os.Stderr, "==> the zips list their entries in different orders: the toolkit's %q, the CLI's %q\n", ourNames, theirNames)
	}
	if len(diffs) > 0 {
		return fmt.Errorf("the toolkit's zip differs from the CLI's:\n%s", strings.Join(diffs, "\n"))
	}
	fmt.Fprintf(os.Stderr, "==> the zips hold the same %d entries\n", len(ourNames))
	return nil
}

// assetsHandler is the custom resource's handler: it fails unless run.sh, beside it in the function's code, is executable, so that a deployment that succeeds shows Lambda kept the zip's modes.
// A delete always succeeds, so that the stack can be deleted.
const assetsHandler = `import json, os, urllib.request

def handler(event, context):
    executable = os.access(os.path.join(os.environ['LAMBDA_TASK_ROOT'], 'run.sh'), os.X_OK)
    ok = executable or event['RequestType'] == 'Delete'
    body = json.dumps({
        'Status': 'SUCCESS' if ok else 'FAILED',
        'Reason': 'run.sh is executable' if executable else 'run.sh is not executable',
        'PhysicalResourceId': 'walle-compare-assets',
        'StackId': event['StackId'],
        'RequestId': event['RequestId'],
        'LogicalResourceId': event['LogicalResourceId'],
        'Data': {},
    }).encode()
    request = urllib.request.Request(event['ResponseURL'], data=body, method='PUT', headers={'Content-Type': '', 'Content-Length': str(len(body))})
    urllib.request.urlopen(request)
`

// writeAssetsAssembly writes, in the directory name under work, an assembly with one environment-agnostic stack, named stack, published with the default bootstrap's roles and staging bucket, and returns the directory.
// Its code asset, a zip of index.py and run.sh, whose comment holds version, and its plain file asset, data.json, are keyed by the SHA-256 of their content and run, so that each run, and each version, has objects of its own.
func writeAssetsAssembly(work, name, stack, run, version string) (string, error) {
	dir := filepath.Join(work, name)
	code := filepath.Join(dir, "asset.code")
	if err := os.MkdirAll(code, 0o755); err != nil {
		return "", err
	}
	handler := "# " + version + "\n" + assetsHandler
	files := []struct {
		path, content string
		mode          os.FileMode
	}{
		{filepath.Join(code, "index.py"), handler, 0o644},
		{filepath.Join(code, "run.sh"), "#!/bin/sh\necho run\n", 0o755},
		{filepath.Join(dir, "data.json"), `{"run": "` + run + `"}`, 0o644},
	}
	for _, f := range files {
		if err := os.WriteFile(f.path, []byte(f.content), f.mode); err != nil {
			return "", err
		}
		if err := os.Chmod(f.path, f.mode); err != nil {
			return "", err
		}
	}
	hash := func(parts ...string) string {
		s := sha256.Sum256([]byte(strings.Join(append(parts, run), "\x00")))
		return hex.EncodeToString(s[:])
	}
	codeID := hash(handler, "#!/bin/sh\necho run\n")
	dataID := hash(`{"run": "` + run + `"}`)

	const qualifier = "hnb659fds"
	bucket := "cdk-" + qualifier + "-assets-${AWS::AccountId}-${AWS::Region}"
	destination := func(key string) map[string]any {
		return map[string]any{"current_account-current_region": map[string]any{
			"bucketName":    bucket,
			"objectKey":     key,
			"assumeRoleArn": "arn:${AWS::Partition}:iam::${AWS::AccountId}:role/cdk-" + qualifier + "-file-publishing-role-${AWS::AccountId}-${AWS::Region}",
		}}
	}
	assetsFile := stack + ".assets.json"
	manifest, err := json.Marshal(map[string]any{
		"version": "54.0.0",
		"files": map[string]any{
			codeID: map[string]any{"displayName": "Code", "source": map[string]any{"path": "asset.code", "packaging": "zip"}, "destinations": destination(codeID + ".zip")},
			dataID: map[string]any{"displayName": "Data", "source": map[string]any{"path": "data.json", "packaging": "file"}, "destinations": destination(dataID + ".json")},
		},
	})
	if err != nil {
		return "", err
	}
	template, err := json.Marshal(map[string]any{"Resources": map[string]any{
		// No policies, so the function writes no logs and leaves nothing behind.
		"HandlerRole": map[string]any{"Type": "AWS::IAM::Role", "Properties": map[string]any{"AssumeRolePolicyDocument": map[string]any{
			"Version":   "2012-10-17",
			"Statement": []any{map[string]any{"Effect": "Allow", "Principal": map[string]any{"Service": "lambda.amazonaws.com"}, "Action": "sts:AssumeRole"}},
		}}},
		"Handler": map[string]any{"Type": "AWS::Lambda::Function", "Properties": map[string]any{
			"Runtime": "python3.12",
			"Handler": "index.handler",
			"Role":    map[string]any{"Fn::GetAtt": []string{"HandlerRole", "Arn"}},
			"Timeout": 30,
			"Code":    map[string]any{"S3Bucket": map[string]any{"Fn::Sub": bucket}, "S3Key": codeID + ".zip"},
		}},
		"Check": map[string]any{"Type": "Custom::WalleAssets", "Properties": map[string]any{"ServiceToken": map[string]any{"Fn::GetAtt": []string{"Handler", "Arn"}}, "Code": codeID}},
	}}, json.Deterministic(true))
	if err != nil {
		return "", err
	}
	role := func(name string) string {
		return "arn:${AWS::Partition}:iam::${AWS::AccountId}:role/cdk-" + qualifier + "-" + name + "-${AWS::AccountId}-${AWS::Region}"
	}
	versionParameter := "/cdk-bootstrap/" + qualifier + "/version"
	assembly, err := json.Marshal(map[string]any{
		"version": "54.0.0",
		"artifacts": map[string]any{
			stack + ".assets": map[string]any{
				"type":        "cdk:asset-manifest",
				"environment": "aws://unknown-account/unknown-region",
				"properties":  map[string]any{"file": assetsFile, "requiresBootstrapStackVersion": 6, "bootstrapStackVersionSsmParameter": versionParameter},
			},
			stack: map[string]any{
				"type":        "aws:cloudformation:stack",
				"environment": "aws://unknown-account/unknown-region",
				"properties": map[string]any{
					"templateFile":                      stack + ".template.json",
					"assumeRoleArn":                     role("deploy-role"),
					"cloudFormationExecutionRoleArn":    role("cfn-exec-role"),
					"requiresBootstrapStackVersion":     6,
					"bootstrapStackVersionSsmParameter": versionParameter,
				},
				"dependencies": []string{stack + ".assets"},
			},
		},
	})
	if err != nil {
		return "", err
	}
	for file, content := range map[string][]byte{assetsFile: manifest, stack + ".template.json": template, "manifest.json": assembly} {
		if err := os.WriteFile(filepath.Join(dir, file), content, 0o644); err != nil {
			return "", err
		}
	}
	return dir, nil
}
