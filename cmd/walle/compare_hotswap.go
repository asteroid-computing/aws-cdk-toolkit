// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// hotswap runs the hotswap step on a stack of its own, walle-compare-hotswap-<suffix>, which it deletes at the end, whatever happened.
//
// The CLI deploys the stack, a Lambda function whose inline code returns "v1"; the toolkit hotswaps it to return "v2", and CloudFormation must still hold the first template.
// Then each tool hotswaps the function back to "v1" after the other hotswapped it to "v2", in one assembly directory, where each keeps its hotswap cache.
// Since CloudFormation still holds "v1", a tool that didn't read the other's cache would find nothing to deploy and leave the function returning "v2", so the function returning "v1" shows that the cache was read.
func (c *compareDeployCmd) hotswap(work, suffix string, deploycheck func(...string) (string, error), app func(...string) (appResult, error), cli func(string, string, ...string) error, want func(string, string, string, ...string) error) (err error) {
	stack := "walle-compare-hotswap-" + suffix
	// The template CloudFormation must go on holding, in a directory of its own, which no hotswap writes a cache in.
	original, err := writeDeployTemplate(work, "hotswap-original", stack, hotswapTemplate("v1"))
	if err != nil {
		return err
	}
	defer func() {
		fmt.Fprintf(os.Stderr, "==> deleting stack %s\n", stack)
		if _, derr := deploycheck("destroy", original, stack); derr != nil {
			err = fmt.Errorf("%w; and deleting stack %s failed, so delete it yourself: %v", err, stack, derr)
		}
	}()

	// write rewrites the one assembly directory both tools deploy from, keeping its hotswap cache, with the function returning version.
	dir := filepath.Join(work, "hotswap")
	write := func(version string) error {
		_, err := writeDeployTemplate(work, "hotswap", stack, hotswapTemplate(version))
		return err
	}
	returns := func(version string) error {
		out, err := deploycheck("invoke", stack, "Handler")
		if err != nil {
			return err
		}
		var got struct {
			Payload any `json:"payload"`
		}
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			return fmt.Errorf("deploycheck invoke: %w", err)
		}
		if got.Payload != version {
			return fmt.Errorf("the function of %s returned %v, want %s", stack, got.Payload, version)
		}
		return nil
	}
	// unchanged checks that the stack is as the CLI deployed it, CloudFormation holding the first template, which a deployment would have replaced.
	unchanged := func() error {
		if err := want(original, stack, "CREATE_COMPLETE", "Handler", "HandlerRole"); err != nil {
			return err
		}
		out, err := deploycheck("skip", original, stack)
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
			return fmt.Errorf("CloudFormation no longer holds %s's first template, so a hotswap deployed it", stack)
		}
		return nil
	}
	cached := func() error {
		matches, err := filepath.Glob(filepath.Join(dir, ".hotswap-cache", stack+".*.json"))
		if err != nil {
			return err
		}
		if len(matches) != 1 {
			return fmt.Errorf("the hotswap cache of %s has %d files, want 1", stack, len(matches))
		}
		return nil
	}
	toolkitHotswaps := func(version string) error {
		if err := write(version); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "==> toolkit hotswaps %s to %s\n", stack, version)
		res, err := app("-method", "hotswap", "deploy-app", dir)
		if err != nil {
			return err
		}
		if res.Error != "" || len(res.Stacks) != 1 || res.Stacks[0].NoOp {
			return fmt.Errorf("the toolkit's hotswap of %s to %s gave %+v, want it hotswapped", stack, version, res)
		}
		return nil
	}
	cliHotswaps := func(version string) error {
		if err := write(version); err != nil {
			return err
		}
		return cli(dir, stack, "--hotswap")
	}
	// check runs the steps in turn, stopping at the first that fails.
	check := func(steps ...func() error) error {
		for _, step := range steps {
			if err := step(); err != nil {
				return err
			}
		}
		return nil
	}
	is := func(version string) func() error { return func() error { return returns(version) } }

	if err := write("v1"); err != nil {
		return err
	}
	if err := check(func() error { return cli(dir, stack) }, unchanged, is("v1")); err != nil {
		return err
	}
	if err := check(func() error { return toolkitHotswaps("v2") }, is("v2"), unchanged, cached); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "walle: the toolkit hotswaps a Lambda function's code, leaving the stack as it was")

	fmt.Fprintln(os.Stderr, "==> the CLI reverts the toolkit's hotswap, from the toolkit's cache")
	if err := check(func() error { return cliHotswaps("v1") }, is("v1"), unchanged, cached); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "==> the toolkit reverts the CLI's hotswap, from the CLI's cache")
	if err := check(func() error { return cliHotswaps("v2") }, is("v2"), cached, func() error { return toolkitHotswaps("v1") }, is("v1"), unchanged, cached); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "walle: the toolkit and the CLI read each other's hotswap cache")
	return nil
}

// hotswapTemplate returns the resources of the hotswap step's stack: a Lambda function whose inline code returns version, and its role, which has no permissions, so the function writes no logs and leaves nothing behind.
func hotswapTemplate(version string) map[string]any {
	return map[string]any{
		"HandlerRole": map[string]any{"Type": "AWS::IAM::Role", "Properties": map[string]any{"AssumeRolePolicyDocument": map[string]any{
			"Version":   "2012-10-17",
			"Statement": []any{map[string]any{"Effect": "Allow", "Principal": map[string]any{"Service": "lambda.amazonaws.com"}, "Action": "sts:AssumeRole"}},
		}}},
		"Handler": map[string]any{"Type": "AWS::Lambda::Function", "Properties": map[string]any{
			"Runtime": "python3.12",
			"Handler": "index.handler",
			"Role":    map[string]any{"Fn::GetAtt": []string{"HandlerRole", "Arn"}},
			"Timeout": 30,
			"Code":    map[string]any{"ZipFile": "def handler(event, context):\n    return " + strconv.Quote(version) + "\n"},
		}},
	}
}
