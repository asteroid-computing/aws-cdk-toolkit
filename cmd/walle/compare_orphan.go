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
	"slices"
)

// compareOrphanCmd checks against a real account that a resource the toolkit's Orphan detaches from its stack survives the stack's deletion (M.5-D10).
//
// The toolkit deploys walle-compare-orphan-<random>, a stack holding an S3 bucket of the same name and a Lambda function, with a role that has no permissions, whose environment references the bucket by Ref and by Fn::GetAtt, so that all three of Orphan's steps run.
// Orphan detaches the bucket, which must leave the stack holding only the function and its role, and report the bucket's name as its import identifier; the toolkit then destroys the stack, and the bucket must still exist, by HeadBucket.
// The bucket is deleted at the end, and the stack too if it is left, whatever happened; the CDK CLI isn't used, and nothing costs anything at rest.
type compareOrphanCmd struct {
	Profile string `help:"AWS profile to use; empty means the default credentials, which may come from instance metadata."`
	Region  string `help:"AWS region to use; empty means AWS_REGION or AWS_DEFAULT_REGION, one of which must then be set."`
}

// orphanResult is what deploycheck's orphan-app command prints.
type orphanResult struct {
	Stack     string                       `json:"stack"`
	Resources []string                     `json:"resources"`
	Mapping   map[string]map[string]string `json:"mapping"`
	Error     string                       `json:"error"`
}

func (c *compareOrphanCmd) Run(r *repo) (err error) {
	region, env, err := awsEnv(c.Profile, c.Region)
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "walle-compare-orphan-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	suffix := make([]byte, 4)
	rand.Read(suffix)
	name := "walle-compare-orphan-" + hex.EncodeToString(suffix)

	deploycheck := func(args ...string) (string, error) {
		flags := []string{"run", "./internal/tools/deploycheck", "-region", region}
		if c.Profile != "" {
			flags = append(flags, "-profile", c.Profile)
		}
		cmd := exec.Command("go", append(flags, args...)...)
		cmd.Dir = r.root
		cmd.Env = append(os.Environ(), env...)
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if err != nil {
			return string(out), fmt.Errorf("deploycheck %v: %w", args, err)
		}
		return string(out), nil
	}
	exists := func() (bool, error) {
		out, err := deploycheck("bucket", name)
		if err != nil {
			return false, err
		}
		var got struct {
			Exists bool `json:"exists"`
		}
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			return false, fmt.Errorf("deploycheck bucket: %w", err)
		}
		return got.Exists, nil
	}

	dir, err := writeOrphanAssembly(work, name)
	if err != nil {
		return err
	}
	defer func() {
		fmt.Fprintf(os.Stderr, "==> deleting stack %s, if it is left, and bucket %s\n", name, name)
		if _, derr := deploycheck("destroy-app", dir); derr != nil {
			err = errors.Join(err, fmt.Errorf("deleting stack %s failed, so delete it yourself: %w", name, derr))
		}
		if found, berr := exists(); berr != nil || found {
			if _, derr := deploycheck("delete-bucket", name); derr != nil {
				err = errors.Join(err, fmt.Errorf("deleting bucket %s failed, so delete it yourself: %w", name, derr))
			}
		}
	}()

	fmt.Fprintln(os.Stderr, "==> Toolkit.Deploy")
	if _, err := deploycheck("deploy-app", dir); err != nil {
		return err
	}

	fmt.Fprintln(os.Stderr, "==> Toolkit.Orphan")
	out, err := deploycheck("orphan-app", dir, name+"/Bucket")
	var res orphanResult
	if jerr := json.Unmarshal([]byte(out), &res); jerr != nil {
		return errors.Join(err, fmt.Errorf("deploycheck orphan-app: %w", jerr))
	}
	if err != nil {
		return fmt.Errorf("orphaning failed with %s: %w", res.Error, err)
	}
	if res.Stack != name || !slices.Equal(res.Resources, []string{"Bucket"}) || res.Mapping["Bucket"]["BucketName"] != name {
		return fmt.Errorf("the toolkit's Orphan gave %+v, want the bucket orphaned from %s, with its name as its import identifier", res, name)
	}
	statusOut, err := deploycheck("status", dir, name)
	if err != nil {
		return err
	}
	var st struct {
		Status    string   `json:"status"`
		Resources []string `json:"resources"`
	}
	if err := json.Unmarshal([]byte(statusOut), &st); err != nil {
		return fmt.Errorf("deploycheck status: %w", err)
	}
	if st.Status != "UPDATE_COMPLETE" || !slices.Equal(st.Resources, []string{"Function", "FunctionRole"}) {
		return fmt.Errorf("stack %s is %s with resources %q after orphaning, want UPDATE_COMPLETE with Function and FunctionRole", name, st.Status, st.Resources)
	}

	fmt.Fprintln(os.Stderr, "==> Toolkit.Destroy")
	if _, err := deploycheck("destroy-app", dir); err != nil {
		return err
	}
	found, err := exists()
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("bucket %s is gone with its stack, want it to survive", name)
	}
	fmt.Fprintf(os.Stderr, "walle: bucket %s survived the deletion of the stack it was orphaned from\n", name)
	return nil
}

// writeOrphanAssembly writes, in the directory orphan under work, an assembly with one environment-agnostic stack, named name, holding a bucket also named name, and a function, with its role, whose environment references the bucket by Ref and by Fn::GetAtt, with the aws:cdk:logicalId metadata Orphan matches construct paths with; and returns the directory.
func writeOrphanAssembly(work, name string) (string, error) {
	dir := filepath.Join(work, "orphan")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	resources := map[string]any{
		"Bucket": map[string]any{"Type": "AWS::S3::Bucket", "Properties": map[string]any{"BucketName": name}},
		// No policies, so the function writes no logs and leaves nothing behind.
		"FunctionRole": map[string]any{"Type": "AWS::IAM::Role", "Properties": map[string]any{"AssumeRolePolicyDocument": map[string]any{
			"Version":   "2012-10-17",
			"Statement": []any{map[string]any{"Effect": "Allow", "Principal": map[string]any{"Service": "lambda.amazonaws.com"}, "Action": "sts:AssumeRole"}},
		}}},
		"Function": map[string]any{"Type": "AWS::Lambda::Function", "Properties": map[string]any{
			"Runtime":     "python3.12",
			"Handler":     "index.handler",
			"Role":        map[string]any{"Fn::GetAtt": []string{"FunctionRole", "Arn"}},
			"Code":        map[string]any{"ZipFile": "def handler(event, context):\n    return None\n"},
			"Environment": map[string]any{"Variables": map[string]any{"BUCKET": map[string]string{"Ref": "Bucket"}, "BUCKET_ARN": map[string]any{"Fn::GetAtt": []string{"Bucket", "Arn"}}}},
		}},
	}
	template, err := json.Marshal(map[string]any{"Resources": resources}, json.Deterministic(true))
	if err != nil {
		return "", err
	}
	metadata := map[string]any{}
	for path, id := range map[string]string{"/" + name + "/Bucket/Resource": "Bucket", "/" + name + "/FunctionRole/Resource": "FunctionRole", "/" + name + "/Function/Resource": "Function"} {
		metadata[path] = []any{map[string]string{"type": "aws:cdk:logicalId", "data": id}}
	}
	manifest, err := json.Marshal(map[string]any{
		"version": "54.0.0",
		"artifacts": map[string]any{name: map[string]any{
			"type":        "aws:cloudformation:stack",
			"environment": "aws://unknown-account/unknown-region",
			"properties":  map[string]string{"templateFile": name + ".template.json"},
			"metadata":    metadata,
		}},
	}, json.Deterministic(true))
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, name+".template.json"), template, 0o644); err != nil {
		return "", err
	}
	return dir, os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0o644)
}
