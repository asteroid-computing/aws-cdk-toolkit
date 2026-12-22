// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/upstream"
)

// lookupAppDir is the CDK app whose synthesis needs context lookups, relative to the repository root.
const lookupAppDir = "internal/fixtures/apps/lookups"

// compareCmd groups the commands that compare the toolkit with the TypeScript CDK CLI against a real AWS account.
type compareCmd struct {
	Lookups      compareLookupsCmd      `cmd:"" help:"Synthesize the lookup fixture app with the CDK CLI and with the toolkit's context providers, against a real account, and compare the context values they find. Needs credentials, a bootstrapped region, and the CDK CLI and Node that mise.toml pins."`
	Interop      compareInteropCmd      `cmd:"" help:"Catch the toolkit and the CDK CLI each holding the lock on a cloud assembly directory while the other tries to take it, with an app that blocks. Needs the CDK CLI and Node that mise.toml pins, but no AWS."`
	Actions      compareActionsCmd      `cmd:"" help:"Run the CDK CLI's ls and synth and the toolkit's List and Synth on every fixture assembly, and compare what they report. Needs the CDK CLI and Node that mise.toml pins, but no AWS credentials."`
	Differential compareDifferentialCmd `cmd:"" help:"Run the published toolkit-lib and the toolkit on the same stack selections and template diffs, made from the fixture corpus, and compare the stacks selected and the diffs' models, reporting where the diffs' text differs. Needs Node and npm, and the network for npm ci, but no AWS."`
	Deploy       compareDeployCmd       `cmd:"" help:"Deploy a stack without assets with change sets that the toolkit prepares and the CDK CLI executes, and the other way round, against a real account. Creates and deletes a stack. Needs credentials, and the CDK CLI and Node that mise.toml pins."`
	Assets       compareAssetsCmd       `cmd:"" help:"Publish file assets with the toolkit and deploy them with the CDK CLI, and the other way round, against a real account, compare the two tools' zips, and check the toolkit's PublishAssets against the CLI's publish-assets both ways. Creates and deletes a stack and its objects in the staging bucket. Needs credentials, a region bootstrapped with the default qualifier, and the CDK CLI and Node that mise.toml pins."`
	Validate     compareValidateCmd     `cmd:"" help:"Validate a stack that passes and one that CloudFormation's early validation rejects with the toolkit's Validate and with the CDK CLI's cdk validate, against a real account, and compare the violations they report and that both leave nothing behind. Creates and deletes change sets and the empty stacks they make. Needs credentials, and the CDK CLI and Node that mise.toml pins."`
	Images       compareImagesCmd       `cmd:"" help:"Publish a container image asset with the toolkit and with the CDK CLI's publish-assets, each finding the other's image published, against a real account. Pushes and deletes images in the container assets repository. Needs credentials, a region bootstrapped with the default qualifier, docker running, and the CDK CLI and Node that mise.toml pins."`
	Orphan       compareOrphanCmd       `cmd:"" help:"Deploy a stack with an S3 bucket and a function that references it with the toolkit, orphan the bucket with the toolkit's Orphan, destroy the stack, and check that the bucket survives, against a real account. Creates and deletes a stack and a bucket. Needs credentials, but not the CDK CLI."`
	Refactor     compareRefactorCmd     `cmd:"" help:"Deploy two stacks with the toolkit, move an S3 bucket from one to the other with the toolkit's Refactor, and check that it is the same bucket, against a real account. Creates and deletes two stacks and a bucket. Needs credentials and a region bootstrapped with the default qualifier at version 28 or later, but not the CDK CLI."`
	Logs         compareLogsCmd         `cmd:"" help:"Deploy a stack whose custom resource's function logs a line while it deploys with the toolkit, find the stack's log groups and tail them with the toolkit's log monitor, and check that the line is sent, against a real account. Creates and deletes a stack and its log group. Needs credentials, but not the CDK CLI."`
	Watch        compareWatchCmd        `cmd:"" help:"Deploy a stack holding a Lambda function with the toolkit, then watch its app with Toolkit.WatchDeploy, change the function's code, and check that the watch hotswaps the change and leaves CloudFormation's template as it was, against a real account. Creates and deletes a stack. Needs credentials, but not the CDK CLI."`
}

// compareLookupsCmd compares the context the CDK CLI and the toolkit look up for the lookup fixture app (Epic D's D.2-D6, and the comparison #28 and #32 wait for).
//
// Both synthesize the app from the same cdk.json in a temporary directory, so nothing is written to the repository, and neither reads a cdk.context.json, so every lookup runs.
// The CLI writes the values it finds to cdk.context.json; the toolkit's lookupcheck tool prints them.
// The two must hold the same keys with the same values; a lookup that failed in the end is missing from both, and lookupcheck reports it.
type compareLookupsCmd struct {
	Profile string `help:"AWS profile to use; empty means the default credentials, which may come from instance metadata."`
	Region  string `help:"AWS region to use; empty means AWS_REGION or AWS_DEFAULT_REGION, one of which must then be set."`
}

func (c *compareLookupsCmd) Run(r *repo) error {
	cdk, err := pinnedCDK(r)
	if err != nil {
		return err
	}
	region, env, err := awsEnv(c.Profile, c.Region)
	if err != nil {
		return err
	}

	work, err := os.MkdirTemp("", "walle-compare-")
	if err != nil {
		return err
	}
	app := filepath.Join(r.root, filepath.FromSlash(lookupAppDir))
	settings, _ := json.Marshal(map[string]string{"app": "go -C " + shellQuote(app) + " run ."})
	if err := os.WriteFile(filepath.Join(work, "cdk.json"), settings, 0o644); err != nil {
		return err
	}

	fmt.Fprintf(os.Stderr, "==> cdk %s synth\n", upstream.CLIVersion)
	// An absolute output directory, because the app runs in its own directory, where the CLI's default relative cdk.out would land.
	if err := runEnv(work, env, cdk, "synth", "--quiet", "--no-notices", "--output", filepath.Join(work, "cdk.out")); err != nil {
		return fmt.Errorf("%w (kept %s)", err, work)
	}
	theirs, err := os.ReadFile(filepath.Join(work, "cdk.context.json"))
	if err != nil {
		return fmt.Errorf("the CLI wrote no context (kept %s): %w", work, err)
	}

	fmt.Fprintln(os.Stderr, "==> lookupcheck")
	args := []string{"run", "./internal/tools/lookupcheck", "-region", region}
	if c.Profile != "" {
		args = append(args, "-profile", c.Profile)
	}
	cmd := exec.Command("go", append(args, work)...)
	cmd.Dir = r.root
	cmd.Env = append(os.Environ(), env...)
	cmd.Stderr = os.Stderr
	ours, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("lookupcheck: %w (kept %s)", err, work)
	}
	if err := os.WriteFile(filepath.Join(work, "toolkit.context.json"), ours, 0o644); err != nil {
		return err
	}

	diffs, keys, err := compareContext(theirs, ours)
	if err != nil {
		return fmt.Errorf("%w (kept %s)", err, work)
	}
	if len(diffs) > 0 {
		for _, d := range diffs {
			fmt.Fprintln(os.Stderr, d)
		}
		return fmt.Errorf("%d of %d context keys differ; the CLI's values are in cdk.context.json and the toolkit's in toolkit.context.json, in %s", len(diffs), keys, work)
	}
	os.RemoveAll(work)
	fmt.Fprintf(os.Stderr, "walle: the CLI and the toolkit found the same %d context values\n", keys)
	return nil
}

// awsEnv returns the region the CLI and the toolkit are to use, given profile and region, which may be empty, and the environment entries that make the CLI use it and the profile.
func awsEnv(profile, region string) (string, []string, error) {
	for _, k := range []string{"AWS_REGION", "AWS_DEFAULT_REGION"} {
		if region == "" {
			region = os.Getenv(k)
		}
	}
	if region == "" {
		// The Go SDK doesn't read the region from instance metadata, and the CLI only does on EC2, so the two could otherwise disagree.
		return "", nil, errors.New("set --region, AWS_REGION or AWS_DEFAULT_REGION, so the CLI and the toolkit use the same region")
	}
	env := []string{"AWS_REGION=" + region}
	if profile != "" {
		env = append(env, "AWS_PROFILE="+profile)
	}
	if _, ok := os.LookupEnv("AWS_EC2_METADATA_DISABLED"); !ok {
		// Off EC2, the CLI turns instance metadata off unless this is set.
		env = append(env, "AWS_EC2_METADATA_DISABLED=false")
		fmt.Fprintln(os.Stderr, "walle: setting AWS_EC2_METADATA_DISABLED=false, so the CLI can use instance metadata credentials off EC2")
	}
	return region, env, nil
}

// pinnedCDK returns the path of the CDK CLI that mise.toml pins, the release built from the pinned upstream commit, rather than whatever cdk is on the PATH.
// mise picks a version by the directory a command runs in, and the comparisons run the CLI in temporary directories, so its path is resolved here, at the root.
func pinnedCDK(r *repo) (string, error) {
	cdk := "cdk"
	if path, err := output(r.root, "mise", "which", "cdk"); err == nil {
		cdk = strings.TrimSpace(path)
	}
	version, err := output(r.root, cdk, "--version")
	if err != nil || !strings.HasPrefix(version, upstream.CLIVersion+" ") {
		return "", fmt.Errorf("comparing needs the CDK CLI %s, which mise.toml pins; run mise install (found %q)", upstream.CLIVersion, strings.TrimSpace(version))
	}
	return cdk, nil
}

// compareContext compares two context files, the CLI's and the toolkit's, and describes each key they differ on.
// Values are compared as JSON values: object member order doesn't matter, array order does.
// It also returns the number of keys in either.
func compareContext(theirs, ours []byte) ([]string, int, error) {
	var a, b map[string]jsontext.Value
	if err := json.Unmarshal(theirs, &a); err != nil {
		return nil, 0, fmt.Errorf("the CLI's context: %w", err)
	}
	if err := json.Unmarshal(ours, &b); err != nil {
		return nil, 0, fmt.Errorf("the toolkit's context: %w", err)
	}
	keys := maps.Clone(a)
	maps.Copy(keys, b)
	var diffs []string
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		x, inA := a[k]
		y, inB := b[k]
		switch {
		case !inA:
			diffs = append(diffs, fmt.Sprintf("only the toolkit has %s: %s", k, y))
		case !inB:
			diffs = append(diffs, fmt.Sprintf("only the CLI has %s: %s", k, x))
		default:
			cx, err := canonical(x)
			if err != nil {
				return nil, 0, err
			}
			cy, err := canonical(y)
			if err != nil {
				return nil, 0, err
			}
			if !bytes.Equal(cx, cy) {
				diffs = append(diffs, fmt.Sprintf("%s differs:\n  CLI:     %s\n  toolkit: %s", k, cx, cy))
			}
		}
	}
	return diffs, len(keys), nil
}

// canonical returns v with its object members sorted and no insignificant whitespace.
func canonical(v jsontext.Value) ([]byte, error) {
	var x any
	if err := json.Unmarshal(v, &x); err != nil {
		return nil, err
	}
	return json.Marshal(x, json.Deterministic(true))
}

// shellQuote quotes s for the shell the CDK CLI runs an app's command in.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
