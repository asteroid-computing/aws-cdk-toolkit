// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/upstream"
)

// compareValidateCmd compares the toolkit's online validation with the CDK CLI's cdk validate, against a real account (M.10-D9).
//
// Each tool validates two stacks that don't exist: walle-compare-validate-ok-<random>, a wait condition handle, which both must pass, and walle-compare-validate-bad-<random>, an SSM parameter with a property its type doesn't have, which CloudFormation's early validation rejects, so that both must fail.
// The toolkit's Validate must report the problem as a violation of the bad stack's resource Bad in a report named CloudFormation, and the CLI's report, printed as text, must name the same resource and description.
// After each tool's validation, neither stack may exist: online validation deletes its change set, and the stack it created.
// Nothing is deployed and nothing costs anything; a stack left behind by a failure is deleted at the end, whatever happened.
type compareValidateCmd struct {
	Profile string `help:"AWS profile to use; empty means the default credentials, which may come from instance metadata."`
	Region  string `help:"AWS region to use; empty means AWS_REGION or AWS_DEFAULT_REGION, one of which must then be set."`
}

// validateResult is what deploycheck's validate-app command prints.
type validateResult struct {
	Conclusion string           `json:"conclusion"`
	Reports    []validateReport `json:"reports"`
	Error      string           `json:"error"`
}

// validateReport is one plugin's report, as validate-app prints it.
type validateReport struct {
	Plugin     string `json:"plugin"`
	Violations []struct {
		Rule        string `json:"rule"`
		Description string `json:"description"`
		LogicalID   string `json:"logicalId"`
	} `json:"violations"`
}

func (c *compareValidateCmd) Run(r *repo) (err error) {
	cdk, err := pinnedCDK(r)
	if err != nil {
		return err
	}
	region, env, err := awsEnv(c.Profile, c.Region)
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "walle-compare-validate-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	suffix := make([]byte, 4)
	rand.Read(suffix)
	ok, bad := "walle-compare-validate-ok-"+hex.EncodeToString(suffix), "walle-compare-validate-bad-"+hex.EncodeToString(suffix)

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
			return "", fmt.Errorf("deploycheck %v: %w", args, err)
		}
		return string(out), nil
	}
	gone := func(dir, stack string) error {
		out, err := deploycheck("status", dir, stack)
		if err != nil {
			return err
		}
		var got struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			return fmt.Errorf("deploycheck status: %w", err)
		}
		if got.Status != "NOT_FOUND" {
			return fmt.Errorf("stack %s is %s after validation, want it not to exist", stack, got.Status)
		}
		return nil
	}

	okDir, err := writeDeployAssembly(work, "validate-ok", ok, "Handle")
	if err != nil {
		return err
	}
	badDir, err := writeDeployTemplate(work, "validate-bad", bad, map[string]any{
		"Bad": map[string]any{"Type": "AWS::SSM::Parameter", "Properties": map[string]any{"Type": "String", "Value": "x", "NotAProperty": "x"}},
	})
	if err != nil {
		return err
	}
	for s, dir := range map[string]string{ok: okDir, bad: badDir} {
		defer func() {
			if gerr := gone(dir, s); gerr == nil {
				return
			}
			fmt.Fprintf(os.Stderr, "==> deleting stack %s, which validation left\n", s)
			if _, derr := deploycheck("destroy", dir, s); derr != nil {
				err = errors.Join(err, fmt.Errorf("deleting stack %s failed, so delete it yourself: %w", s, derr))
			}
		}()
	}

	fmt.Fprintln(os.Stderr, "==> Toolkit.Validate")
	var okRes, badRes validateResult
	for dir, res := range map[string]*validateResult{okDir: &okRes, badDir: &badRes} {
		out, err := deploycheck("validate-app", dir)
		if err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(out), res); err != nil {
			return fmt.Errorf("deploycheck validate-app: %w", err)
		}
	}
	if okRes.Conclusion != "success" || len(okRes.Reports) != 0 {
		return fmt.Errorf("the toolkit's validation of %s gave %+v, want success with no reports", ok, okRes)
	}
	i := slices.IndexFunc(badRes.Reports, func(r validateReport) bool { return r.Plugin == "CloudFormation" })
	if badRes.Conclusion != "failure" || i < 0 || len(badRes.Reports[i].Violations) == 0 || badRes.Reports[i].Violations[0].LogicalID != "Bad" {
		return fmt.Errorf("the toolkit's validation of %s gave %+v, want a failure with CloudFormation's violation of Bad", bad, badRes)
	}
	violation := badRes.Reports[i].Violations[0]
	for s, dir := range map[string]string{ok: okDir, bad: badDir} {
		if err := gone(dir, s); err != nil {
			return err
		}
	}

	fmt.Fprintf(os.Stderr, "==> cdk %s validate\n", upstream.CLIVersion)
	cli := func(dir string) (string, error) {
		cmd := exec.Command(cdk, "validate", "--unstable=validate", "--app", dir, "--no-notices")
		cmd.Dir = work
		cmd.Env = append(os.Environ(), env...)
		var output bytes.Buffer
		cmd.Stdout, cmd.Stderr = &output, &output
		err := cmd.Run()
		os.Stderr.Write(output.Bytes())
		return output.String(), err
	}
	if _, err := cli(okDir); err != nil {
		return fmt.Errorf("cdk validate of %s failed, want it to pass: %w", ok, err)
	}
	text, err := cli(badDir)
	if err == nil {
		return fmt.Errorf("cdk validate of %s passed, want it to fail", bad)
	}
	if !strings.Contains(text, "(Bad)") || !strings.Contains(text, violation.Description) {
		return fmt.Errorf("cdk validate of %s doesn't report the toolkit's violation of Bad, %q", bad, violation.Description)
	}
	for s, dir := range map[string]string{ok: okDir, bad: badDir} {
		if err := gone(dir, s); err != nil {
			return err
		}
	}
	fmt.Fprintf(os.Stderr, "walle: the CLI and the toolkit report the same violation of %s, %q, and leave nothing behind\n", bad, violation.Description)
	return nil
}
