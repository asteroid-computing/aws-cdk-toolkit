// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
)

// refactorBootstrapVersion is the bootstrap version whose deploy role may refactor stacks.
const refactorBootstrapVersion = 28

// compareRefactorCmd checks against a real account that the toolkit's Refactor moves a resource between two stacks without replacing it.
//
// The toolkit deploys walle-compare-refactor-from-<random>, a stack holding an S3 bucket with a generated name and an SNS topic, and walle-compare-refactor-to-<random>, holding a topic of its own; the topics keep either stack from being empty, which CloudFormation doesn't allow.
// Refactor then moves the bucket to the second stack, under another logical ID, through the bootstrap stack's deploy role, and must report that move alone; a deployment after it must change nothing, and give the bucket the name it had.
// The stacks are deleted at the end, and the bucket with them, whatever happened; the CDK CLI isn't used, and nothing costs anything at rest.
type compareRefactorCmd struct {
	Profile string `help:"AWS profile to use; empty means the default credentials, which may come from instance metadata."`
	Region  string `help:"AWS region to use; empty means AWS_REGION or AWS_DEFAULT_REGION, one of which must then be set."`
}

// refactorResult is what deploycheck's refactor-app command prints.
type refactorResult struct {
	Environments []struct {
		Mappings []struct {
			Type        string `json:"type"`
			Source      string `json:"source"`
			Destination string `json:"destination"`
		} `json:"mappings"`
		Refactored bool `json:"refactored"`
	} `json:"environments"`
	Error string `json:"error"`
}

func (c *compareRefactorCmd) Run(r *repo) (err error) {
	region, env, err := awsEnv(c.Profile, c.Region)
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "walle-compare-refactor-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	suffix := make([]byte, 4)
	rand.Read(suffix)
	from, to := "walle-compare-refactor-from-"+hex.EncodeToString(suffix), "walle-compare-refactor-to-"+hex.EncodeToString(suffix)

	// deploycheck runs a command and reads what it printed into out, which is filled even when the command failed.
	deploycheck := func(out any, args ...string) error {
		flags := []string{"run", "./internal/tools/deploycheck", "-region", region}
		if c.Profile != "" {
			flags = append(flags, "-profile", c.Profile)
		}
		cmd := exec.Command("go", append(flags, args...)...)
		cmd.Dir = r.root
		cmd.Env = append(os.Environ(), env...)
		cmd.Stderr = os.Stderr
		b, err := cmd.Output()
		if out != nil && len(b) > 0 {
			err = errors.Join(err, json.Unmarshal(b, out))
		}
		if err != nil {
			return fmt.Errorf("deploycheck %v: %w", args, err)
		}
		return nil
	}
	// deploy deploys the assembly in dir and returns the bucket's name, from the output of the stack named holder.
	deploy := func(dir, holder string) (bucket string, res appResult, err error) {
		if err := deploycheck(&res, "deploy-app", dir); err != nil {
			return "", res, fmt.Errorf("%w (%s)", err, res.Error)
		}
		for _, s := range res.Stacks {
			if s.Name == holder {
				bucket = s.Outputs["BucketName"]
			}
		}
		if bucket == "" {
			return "", res, fmt.Errorf("the deployment returned %+v, want the bucket's name from stack %s", res.Stacks, holder)
		}
		return bucket, res, nil
	}

	var toolkit struct {
		Version string `json:"version"`
	}
	if err := deploycheck(&toolkit, "toolkit-stack", "CDKToolkit"); err != nil {
		return err
	}
	if v, _ := strconv.Atoi(toolkit.Version); v < refactorBootstrapVersion {
		return fmt.Errorf("the region's bootstrap stack has version %q, and refactoring needs %d or later", toolkit.Version, refactorBootstrapVersion)
	}

	before, err := writeRefactorAssembly(work, "before", from, to, false)
	if err != nil {
		return err
	}
	after, err := writeRefactorAssembly(work, "after", from, to, true)
	if err != nil {
		return err
	}
	var bucket string
	defer func() {
		fmt.Fprintf(os.Stderr, "==> deleting stacks %s and %s, and the bucket\n", from, to)
		if derr := deploycheck(nil, "destroy-app", before); derr != nil {
			err = errors.Join(err, fmt.Errorf("deleting stacks %s and %s failed, so delete them yourself: %w", from, to, derr))
			return
		}
		if bucket == "" {
			return
		}
		var got struct {
			Exists bool `json:"exists"`
		}
		if berr := deploycheck(&got, "bucket", bucket); berr != nil || got.Exists {
			if derr := deploycheck(nil, "delete-bucket", bucket); derr != nil {
				err = errors.Join(err, fmt.Errorf("deleting bucket %s failed, so delete it yourself: %w", bucket, derr))
			}
		}
	}()

	fmt.Fprintln(os.Stderr, "==> Toolkit.Deploy, with the bucket in the first stack")
	if bucket, _, err = deploy(before, from); err != nil {
		return err
	}

	fmt.Fprintln(os.Stderr, "==> Toolkit.Refactor, with the bucket in the second stack")
	var res refactorResult
	if err := deploycheck(&res, "refactor-app", after); err != nil {
		return fmt.Errorf("%w (%s)", err, res.Error)
	}
	if len(res.Environments) != 1 || !res.Environments[0].Refactored || len(res.Environments[0].Mappings) != 1 {
		return fmt.Errorf("the toolkit's Refactor gave %+v, want one move, made", res)
	}
	if m := res.Environments[0].Mappings[0]; m.Type != "AWS::S3::Bucket" || m.Source != from+".Bucket" || m.Destination != to+".Moved" {
		return fmt.Errorf("the toolkit's Refactor moved %+v, want %s.Bucket moved to %s.Moved", m, from, to)
	}

	fmt.Fprintln(os.Stderr, "==> Toolkit.Deploy, which must change nothing")
	moved, again, err := deploy(after, to)
	if err != nil {
		return err
	}
	if moved != bucket {
		return fmt.Errorf("bucket %s was replaced by %s, want it moved", bucket, moved)
	}
	for _, s := range again.Stacks {
		if !s.NoOp {
			return fmt.Errorf("deploying %s after the refactor changed it, want the refactor to have finished it", s.Name)
		}
	}
	fmt.Fprintf(os.Stderr, "walle: the bucket moved from stack %s to stack %s without being replaced\n", from, to)
	return nil
}

// writeRefactorAssembly writes, in the directory name under work, an assembly with two environment-agnostic stacks, named from and to, each holding an SNS topic, with the roles aws-cdk-lib's default synthesizer gives them; and returns the directory.
// An S3 bucket, whose name is the output BucketName, is in from, as Bucket, or, once moved, in to, as Moved.
func writeRefactorAssembly(work, name, from, to string, moved bool) (string, error) {
	dir := filepath.Join(work, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	role := func(name string) string {
		return "arn:${AWS::Partition}:iam::${AWS::AccountId}:role/cdk-hnb659fds-" + name + "-${AWS::AccountId}-${AWS::Region}"
	}
	holder, id := from, "Bucket"
	if moved {
		holder, id = to, "Moved"
	}
	artifacts := map[string]any{}
	for _, stack := range []string{from, to} {
		resources := map[string]any{"Topic": map[string]any{"Type": "AWS::SNS::Topic", "Properties": map[string]string{"DisplayName": stack}}}
		template := map[string]any{"Resources": resources}
		if stack == holder {
			resources[id] = map[string]any{"Type": "AWS::S3::Bucket"}
			template["Outputs"] = map[string]any{"BucketName": map[string]any{"Value": map[string]string{"Ref": id}}}
		}
		b, err := json.Marshal(template, json.Deterministic(true))
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(dir, stack+".template.json"), b, 0o644); err != nil {
			return "", err
		}
		artifacts[stack] = map[string]any{
			"type":        "aws:cloudformation:stack",
			"environment": "aws://unknown-account/unknown-region",
			"properties": map[string]string{
				"templateFile":                   stack + ".template.json",
				"assumeRoleArn":                  role("deploy-role"),
				"cloudFormationExecutionRoleArn": role("cfn-exec-role"),
			},
		}
	}
	manifest, err := json.Marshal(map[string]any{"version": "54.0.0", "artifacts": artifacts}, json.Deterministic(true))
	if err != nil {
		return "", err
	}
	return dir, os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0o644)
}
