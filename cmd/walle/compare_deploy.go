package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/upstream"
)

// compareDeployCmd deploys a stack without assets with change sets that one tool prepares and the other executes, both ways, against a real account: G.1's interoperability check, which replaces its sandbox suite (G.1-D11).
//
// First the toolkit prepares a change set that creates the stack and the CLI executes it, with --method=execute-change-set; then the CLI prepares one that updates it, with --method=prepare-change-set, and the toolkit executes it.
// After each, the stack must be in the status the deployment leaves it in, with the resources its template declares.
// The stack is named walle-compare-deploy-<random>, holds only wait condition handles, which cost nothing, and is deleted at the end, whatever happened.
type compareDeployCmd struct {
	Profile string `help:"AWS profile to use; empty means the default credentials, which may come from instance metadata."`
	Region  string `help:"AWS region to use; empty means AWS_REGION or AWS_DEFAULT_REGION, one of which must then be set."`
}

func (c *compareDeployCmd) Run(r *repo) (err error) {
	cdk, err := pinnedCDK(r)
	if err != nil {
		return err
	}
	region, env, err := awsEnv(c.Profile, c.Region)
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "walle-compare-deploy-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	suffix := make([]byte, 4)
	rand.Read(suffix)
	stack := "walle-compare-deploy-" + hex.EncodeToString(suffix)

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
	cli := func(dir string, args ...string) error {
		fmt.Fprintf(os.Stderr, "==> cdk %s deploy %v\n", upstream.CLIVersion, args)
		return runEnv(work, env, cdk, append([]string{"deploy", stack, "--app", dir, "--require-approval", "never", "--no-notices"}, args...)...)
	}
	want := func(dir, status string, resources ...string) error {
		out, err := deploycheck("status", dir, stack)
		if err != nil {
			return err
		}
		var got struct {
			Status    string   `json:"status"`
			Resources []string `json:"resources"`
		}
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			return fmt.Errorf("deploycheck status: %w", err)
		}
		if got.Status != status || !slices.Equal(got.Resources, resources) {
			return fmt.Errorf("stack %s is %s with resources %q, want %s with %q", stack, got.Status, got.Resources, status, resources)
		}
		return nil
	}

	first, err := writeDeployAssembly(work, "first", stack, "First")
	if err != nil {
		return err
	}
	second, err := writeDeployAssembly(work, "second", stack, "First", "Second")
	if err != nil {
		return err
	}
	defer func() {
		fmt.Fprintf(os.Stderr, "==> deleting stack %s\n", stack)
		if _, derr := deploycheck("destroy", first, stack); derr != nil {
			err = fmt.Errorf("%w; and deleting stack %s failed, so delete it yourself: %v", err, stack, derr)
		}
	}()

	fmt.Fprintf(os.Stderr, "==> toolkit prepares, in %s\n", region)
	if _, err := deploycheck("prepare", first, stack, "walle-toolkit-prepared"); err != nil {
		return err
	}
	if err := cli(first, "--method=execute-change-set", "--change-set-name", "walle-toolkit-prepared"); err != nil {
		return err
	}
	if err := want(first, "CREATE_COMPLETE", "First"); err != nil {
		return err
	}

	if err := cli(second, "--method=prepare-change-set", "--change-set-name", "walle-cli-prepared"); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "==> toolkit executes")
	if _, err := deploycheck("execute", second, stack, "walle-cli-prepared"); err != nil {
		return err
	}
	if err := want(second, "UPDATE_COMPLETE", "First", "Second"); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "walle: change sets prepared by either tool deploy with the other")
	return nil
}

// writeDeployAssembly writes, in the directory name under work, an assembly with one environment-agnostic stack, named stack, that holds a wait condition handle for each of resources, and returns the directory.
func writeDeployAssembly(work, name, stack string, resources ...string) (string, error) {
	dir := filepath.Join(work, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	res := map[string]any{}
	for _, r := range resources {
		res[r] = map[string]string{"Type": "AWS::CloudFormation::WaitConditionHandle"}
	}
	template, err := json.Marshal(map[string]any{"Resources": res})
	if err != nil {
		return "", err
	}
	manifest, err := json.Marshal(map[string]any{
		"version": "54.0.0",
		"artifacts": map[string]any{stack: map[string]any{
			"type":        "aws:cloudformation:stack",
			"environment": "aws://unknown-account/unknown-region",
			"properties":  map[string]string{"templateFile": stack + ".template.json"},
		}},
	})
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, stack+".template.json"), template, 0o644); err != nil {
		return "", err
	}
	return dir, os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0o644)
}
