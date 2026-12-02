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

// compareWatchCmd checks against a real account that the toolkit's watch deploys a change to an app by a hotswap.
//
// The toolkit deploys walle-compare-watch-<random>, a Lambda function whose inline code returns "v1", and its role, which has no permissions, so the function writes no logs.
// Then Toolkit.WatchDeploy watches the app's directory, by a hotswap, its default: the first deployment finds nothing to change, and is a no-op; then the app changes, its function returning "v2", and the watch must hotswap that change, the function returning "v2" while CloudFormation goes on holding the first template.
// The stack is deleted at the end, whatever happened, and nothing costs anything at rest; the CDK CLI isn't used.
type compareWatchCmd struct {
	Profile string `help:"AWS profile to use; empty means the default credentials, which may come from instance metadata."`
	Region  string `help:"AWS region to use; empty means AWS_REGION or AWS_DEFAULT_REGION, one of which must then be set."`
}

// watchResult is what deploycheck's watch-app command prints.
type watchResult struct {
	Deployments int `json:"deployments"`
	Stacks      []struct {
		Name string `json:"name"`
		NoOp bool   `json:"noOp"`
	} `json:"stacks"`
	Errors []string `json:"errors"`
	Codes  []string `json:"codes"`
	Error  string   `json:"error"`
}

func (c *compareWatchCmd) Run(r *repo) (err error) {
	region, env, err := awsEnv(c.Profile, c.Region)
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "walle-compare-watch-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	suffix := make([]byte, 4)
	rand.Read(suffix)
	stack := "walle-compare-watch-" + hex.EncodeToString(suffix)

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

	// The watched app: its assembly, which the watch ignores as the assembly's directory, and the file app.txt, whose edit is the change.
	dir := filepath.Join(work, "app")
	assembly, err := writeDeployTemplate(dir, "assembly", stack, hotswapTemplate("v1"))
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "app.txt"), []byte("v1"), 0o644); err != nil {
		return err
	}
	// The template CloudFormation must go on holding, in a directory of its own, which no hotswap writes a cache in.
	original, err := writeDeployTemplate(work, "original", stack, hotswapTemplate("v1"))
	if err != nil {
		return err
	}
	next, err := writeDeployTemplate(work, "next", stack, hotswapTemplate("v2"))
	if err != nil {
		return err
	}
	defer func() {
		fmt.Fprintf(os.Stderr, "==> deleting stack %s\n", stack)
		if _, derr := deploycheck("destroy", original, stack); derr != nil {
			err = errors.Join(err, fmt.Errorf("deleting stack %s failed, so delete it yourself: %w", stack, derr))
		}
	}()

	fmt.Fprintln(os.Stderr, "==> Toolkit.Deploy")
	if _, err := deploycheck("deploy-app", assembly); err != nil {
		return err
	}

	fmt.Fprintln(os.Stderr, "==> Toolkit.WatchDeploy, and a change to the app")
	out, err := deploycheck("-for", "5m", "watch-app", dir, next)
	var res watchResult
	if jerr := json.Unmarshal([]byte(out), &res); jerr != nil {
		return errors.Join(err, fmt.Errorf("deploycheck watch-app: %w", jerr))
	}
	if err != nil {
		return err
	}
	if len(res.Errors) != 0 {
		return fmt.Errorf("the watch sent errors: %q", res.Errors)
	}
	if res.Deployments != 2 || len(res.Stacks) != 2 || !res.Stacks[0].NoOp || res.Stacks[1].NoOp {
		return fmt.Errorf("the watch deployed %+v in %d deployments, want a no-op, then the change", res.Stacks, res.Deployments)
	}
	for _, code := range []string{"CDK_TOOLKIT_I5314", "CDK_TOOLKIT_I5312", "CDK_TOOLKIT_W5400", "CDK_TOOLKIT_I5402"} {
		if !slices.Contains(res.Codes, code) {
			return fmt.Errorf("the watch sent no %s: messages %q", code, res.Codes)
		}
	}

	out, err = deploycheck("invoke", stack, "Handler")
	if err != nil {
		return err
	}
	var got struct {
		Payload any `json:"payload"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		return fmt.Errorf("deploycheck invoke: %w", err)
	}
	if got.Payload != "v2" {
		return fmt.Errorf("the function of %s returned %v after the watch, want v2", stack, got.Payload)
	}
	out, err = deploycheck("skip", original, stack)
	if err != nil {
		return err
	}
	var skip struct {
		Skip bool `json:"skip"`
	}
	if err := json.Unmarshal([]byte(out), &skip); err != nil {
		return fmt.Errorf("deploycheck skip: %w", err)
	}
	if !skip.Skip {
		return fmt.Errorf("CloudFormation no longer holds %s's first template, so the watch deployed it through CloudFormation", stack)
	}
	fmt.Fprintln(os.Stderr, "walle: the toolkit's watch hotswapped a change to the app, leaving the stack as it was")
	return nil
}
