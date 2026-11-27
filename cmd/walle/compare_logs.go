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
	"strconv"
	"strings"
	"time"
)

// compareLogsCmd checks against a real account that the toolkit's log monitor tails the log events a deployment writes.
//
// The toolkit deploys walle-compare-logs-<random>, a stack holding a Lambda function, its log group and a custom resource it backs, so that CloudFormation invokes the function while deploying and the function logs a line naming the request.
// The log monitor then finds the stack's log groups and tails them from before the deployment, and must send the function's line for the Create request as CDK_TOOLKIT_I5033.
// The stack is deleted at the end, whatever happened, and its log group with it; the CDK CLI isn't used, since its deploy never reads the log groups it finds, and nothing costs anything at rest.
type compareLogsCmd struct {
	Profile string `help:"AWS profile to use; empty means the default credentials, which may come from instance metadata."`
	Region  string `help:"AWS region to use; empty means AWS_REGION or AWS_DEFAULT_REGION, one of which must then be set."`
}

// logsResult is what deploycheck's logs command prints.
type logsResult struct {
	Groups []string `json:"groups"`
	Lines  []string `json:"lines"`
	Codes  []string `json:"codes"`
}

func (c *compareLogsCmd) Run(r *repo) (err error) {
	region, env, err := awsEnv(c.Profile, c.Region)
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "walle-compare-logs-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	suffix := make([]byte, 4)
	rand.Read(suffix)
	name := "walle-compare-logs-" + hex.EncodeToString(suffix)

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

	dir, err := writeLogsAssembly(work, name)
	if err != nil {
		return err
	}
	defer func() {
		fmt.Fprintf(os.Stderr, "==> deleting stack %s, if it is left\n", name)
		if _, derr := deploycheck("destroy-app", dir); derr != nil {
			err = errors.Join(err, fmt.Errorf("deleting stack %s failed, so delete it yourself, with its log group /aws/lambda/%s: %w", name, name, derr))
		}
	}()

	// A minute's margin covers the skew between this machine's clock and CloudWatch's.
	since := time.Now().Add(-time.Minute).UnixMilli()
	fmt.Fprintln(os.Stderr, "==> Toolkit.Deploy")
	if _, err := deploycheck("deploy-app", dir); err != nil {
		return err
	}

	fmt.Fprintln(os.Stderr, "==> the log monitor")
	out, err := deploycheck("-since", strconv.FormatInt(since, 10), "-for", "20s", "logs", dir, name)
	var res logsResult
	if jerr := json.Unmarshal([]byte(out), &res); jerr != nil {
		return errors.Join(err, fmt.Errorf("deploycheck logs: %w", jerr))
	}
	if err != nil {
		return err
	}
	group := "/aws/lambda/" + name
	if !slices.Equal(res.Groups, []string{group}) {
		return fmt.Errorf("the log monitor started with the log groups %q, want %s alone", res.Groups, group)
	}
	if !slices.ContainsFunc(res.Lines, func(l string) bool {
		return strings.HasPrefix(l, "["+group+"] ") && strings.HasSuffix(l, " walle-compare-logs Create")
	}) {
		return fmt.Errorf("the log monitor sent the lines %q, want the function's line for the Create request", res.Lines)
	}
	if slices.Contains(res.Codes, "CDK_TOOLKIT_E5035") {
		return fmt.Errorf("the log monitor sent an error, CDK_TOOLKIT_E5035: messages %q", res.Codes)
	}
	fmt.Fprintf(os.Stderr, "walle: the log monitor tailed the Create request's line from %s\n", group)
	return nil
}

// writeLogsAssembly writes, in the directory logs under work, an assembly with one environment-agnostic stack, named name, holding a function, also named name, that logs "walle-compare-logs <request type>" and answers a custom resource's requests, its log group, the role it runs as, and the custom resource; and returns the directory.
// The role may write to the log group but not make one, so that what the function logs while the stack is deleted doesn't make the log group again, without its retention.
func writeLogsAssembly(work, name string) (string, error) {
	dir := filepath.Join(work, "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	code := "import cfnresponse\n\ndef handler(event, context):\n    print('walle-compare-logs ' + event['RequestType'])\n    cfnresponse.send(event, context, cfnresponse.SUCCESS, {})\n"
	resources := map[string]any{
		"LogGroup": map[string]any{"Type": "AWS::Logs::LogGroup", "DeletionPolicy": "Delete", "Properties": map[string]any{"LogGroupName": "/aws/lambda/" + name, "RetentionInDays": 1}},
		"FunctionRole": map[string]any{"Type": "AWS::IAM::Role", "Properties": map[string]any{
			"AssumeRolePolicyDocument": map[string]any{
				"Version":   "2012-10-17",
				"Statement": []any{map[string]any{"Effect": "Allow", "Principal": map[string]any{"Service": "lambda.amazonaws.com"}, "Action": "sts:AssumeRole"}},
			},
			"Policies": []any{map[string]any{"PolicyName": "logs", "PolicyDocument": map[string]any{
				"Version":   "2012-10-17",
				"Statement": []any{map[string]any{"Effect": "Allow", "Action": []string{"logs:CreateLogStream", "logs:PutLogEvents"}, "Resource": map[string]any{"Fn::GetAtt": []string{"LogGroup", "Arn"}}}},
			}}},
		}},
		"Function": map[string]any{"Type": "AWS::Lambda::Function", "Properties": map[string]any{
			"FunctionName": name,
			"Runtime":      "python3.12",
			"Handler":      "index.handler",
			"Timeout":      30,
			"Role":         map[string]any{"Fn::GetAtt": []string{"FunctionRole", "Arn"}},
			"Code":         map[string]any{"ZipFile": code},
		}},
		"Logger": map[string]any{"Type": "Custom::Logger", "DependsOn": []string{"LogGroup"}, "Properties": map[string]any{"ServiceToken": map[string]any{"Fn::GetAtt": []string{"Function", "Arn"}}}},
	}
	template, err := json.Marshal(map[string]any{"Resources": resources}, json.Deterministic(true))
	if err != nil {
		return "", err
	}
	manifest, err := json.Marshal(map[string]any{
		"version": "54.0.0",
		"artifacts": map[string]any{name: map[string]any{
			"type":        "aws:cloudformation:stack",
			"environment": "aws://unknown-account/unknown-region",
			"properties":  map[string]string{"templateFile": name + ".template.json"},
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
