// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/upstream"
)

// compareDeployCmd checks the toolkit's deployments against a real account, beside the CLI's: G.1's interoperability check, which replaces its sandbox suite (G.1-D11), G.2's checks of direct deployment (G.2-D6), and G.7's of rollback (G.7-D8).
//
// First the toolkit hotswaps, on a stack of its own, walle-compare-hotswap-<random>, which the CLI deploys: a Lambda function whose inline code the toolkit changes without CloudFormation, which must go on holding the stack's first template.
// Then each tool reverts a hotswap the other made, from the same assembly directory, which works only if it reads the other's hotswap cache, since CloudFormation's template matches the one it deploys; see hotswap.
//
// Then the toolkit prepares a change set that creates a stack and the CLI executes it, with --method=execute-change-set; then the CLI prepares one that updates it, with --method=prepare-change-set, and the toolkit executes it.
// The toolkit must then find the stack unchanged, and skip deploying it again, reading the template CloudFormation holds (G.6-D6).
//
// Then a second stack is deployed directly: the CLI's direct deployment onto an empty REVIEW_IN_PROGRESS stack is reported, without judging, since whether CloudFormation accepts it is the service's choice, and the toolkit's replaces such a stack (G.2-D3); the stack is created, redeployed as a no-op, and updated; an update that fails with rollback disabled leaves it UPDATE_FAILED, which the CLI's direct deployment, with rollback, fails on, and the toolkit's says needs a rollback first (G.2-D2); and an update with rollback disabled then deploys.
//
// Then the toolkit rolls back: the second stack, paused in UPDATE_FAILED again, is rolled back, and a second rollback finds nothing to do; and a third stack is put in UPDATE_ROLLBACK_FAILED on purpose, by a custom resource whose handler fails the rollback's update, which a plain rollback can't recover and a forced one does, skipping it.
// On that stack it also reports, without judging, whether CloudFormation creates a change set for a stack in UPDATE_ROLLBACK_FAILED, the question open on #47.
// Along the way GetTemplate must return what the AWS fake's does: a template with no resources for the empty REVIEW_IN_PROGRESS stack while its change set is pending, the failed update's template for the second stack paused in UPDATE_FAILED, and the template from before that update once the stack is rolled back.
//
// Then the toolkit destroys an app of two stacks, deployed by the CLI, in which walle-compare-consumer-<random> imports an output that walle-compare-producer-<random> exports, and so depends on it: Toolkit.Destroy, two stacks at once, must delete the consumer first, since CloudFormation refuses to delete an export in use (G.8-D7).
//
// Then the toolkit's deploy and rollback actions run on stacks of their own (K.3-D13): Toolkit.Deploy deploys an app like the destroy check's, two stacks at once, writing an outputs file that must parse to what the CLI's --outputs-file writes for the same stacks, and a redeploy reports both unchanged, with no approval asked; a stack, walle-compare-loop-<random>, gets a change that replaces a resource, deployed with rollback disabled, which asks to roll back and deploys with rollback enabled (K.3-D5); and, when the region is bootstrapped at version 23 or later, which rolling back needs, the stack is left UPDATE_FAILED by a deployment with rollback disabled, then deployed with rollback, which asks, rolls back and deploys, left UPDATE_FAILED again and rolled back by Toolkit.Rollback, which a second time finds nothing to roll back; then the stack's template loses its resources, and the deployment deletes it (CDK_TOOLKIT_W5022).
// The deployment with rollback of the paused stack asks CDK_TOOLKIT_I5060 twice: before the rollback, and again before the change set it then creates is executed.
// Then, when the region is bootstrapped, the CLI prepares the change set of a stack from the fixture corpus's two-empty-stacks, whose template is an asset, with --method=prepare-change-set, which publishes it, and Toolkit.Deploy executes it with ExecuteChangeSetDeployment.
// Then Toolkit.Deploy publishes as it deploys (K.3-D13, K.7): Lambda code assets, a re-deploy that publishes nothing, the fixture corpus's default-synthesizer stacks, nested stacks, a template too large to pass directly and, with docker on the PATH and its daemon answering, an image asset, as deployAssets says.
//
// Then Toolkit.Deploy migrates resources into a stack, as upstream's migrate integration test does, on a stack of its own, walle-compare-migrate-<random>; see migrate.
// Then Toolkit.Import imports a resource into a stack with a mapping, on stacks of its own, walle-compare-import-<random> and walle-compare-import-src-<random>, which hold standard SSM parameters; see importCheck.
//
// Last, the drift action runs on a stack of its own (K.5-D11): the CLI deploys walle-compare-drift-<random>, 150 SSM parameters, more than a page of DescribeStackResourceDrifts holds by default; one is changed outside CloudFormation and one deleted; Toolkit.Drift checks the stack, and reports the counts and how many drift records it read, which shows the page size; and the CLI's cdk drift checks it too, its output printed beside the toolkit's for the record.
// The toolkit reads every page of records, as upstream has since toolkit-lib 1.44.0 (K.5-D1), so the step fails unless the counts are two drifted and none unchecked.
//
// After each step, the stack must be in the status the deployment leaves it in, with the resources its template declares.
// The stacks are named walle-compare-deploy-<random>, walle-compare-direct-<random>, walle-compare-rollback-<random>, walle-compare-producer-<random> and walle-compare-consumer-<random>; the first two hold only wait conditions and their handles, the last two only wait condition handles, and the third a Lambda function, its role, which has no permissions, and the custom resource, all of which cost nothing at rest; and they are deleted at the end, whatever happened.
// The actions' stacks, walle-compare-app-producer-<random>, walle-compare-app-consumer-<random>, walle-compare-loop-<random> and walle-compare-asset-<random>, hold wait conditions, their handles, a standard SSM parameter and the CDK's metadata resource, walle-compare-drift-<random> standard SSM parameters, and walle-compare-migrate-<random> a standard SSM parameter and the CDK's metadata resource, which cost nothing at rest either, and are deleted at the end too.
// The hotswap step's stack holds a Lambda function and its role, which has no permissions, and is deleted at the end of that step.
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
	directStack := "walle-compare-direct-" + hex.EncodeToString(suffix)
	rollbackStack := "walle-compare-rollback-" + hex.EncodeToString(suffix)
	producer := "walle-compare-producer-" + hex.EncodeToString(suffix)
	consumer := "walle-compare-consumer-" + hex.EncodeToString(suffix)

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
	cli := func(dir, stack string, args ...string) error {
		fmt.Fprintf(os.Stderr, "==> cdk %s deploy %s %v\n", upstream.CLIVersion, stack, args)
		return runEnv(work, env, cdk, append([]string{"deploy", stack, "--app", dir, "--require-approval", "never", "--no-notices"}, args...)...)
	}
	cliFails := func(dir, stack string, args ...string) error {
		if err := cli(dir, stack, args...); err == nil {
			return fmt.Errorf("cdk deploy %s %v succeeded, want it to fail", stack, args)
		}
		fmt.Fprintln(os.Stderr, "==> cdk failed, as it should")
		return nil
	}
	// want checks that stack is in status, with the resources its template declares, or, given none, checks only its status.
	want := func(dir, stack, status string, resources ...string) error {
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
		if got.Status != status || (resources != nil && !slices.Equal(got.Resources, resources)) {
			return fmt.Errorf("stack %s is %s with resources %q, want %s with %q", stack, got.Status, got.Resources, status, resources)
		}
		return nil
	}

	// appCmd runs a deploycheck command that prints what came of it as JSON, whether it succeeded or not, and returns what it printed.
	appCmd := func(args ...string) (appResult, error) {
		flags := []string{"run", "./internal/tools/deploycheck", "-region", region}
		if c.Profile != "" {
			flags = append(flags, "-profile", c.Profile)
		}
		cmd := exec.Command("go", append(flags, args...)...)
		cmd.Dir = r.root
		cmd.Env = append(os.Environ(), env...)
		cmd.Stderr = os.Stderr
		// The exit status says only whether the action failed, which the JSON says too, with why.
		out, _ := cmd.Output()
		var res appResult
		if err := json.Unmarshal(out, &res); err != nil {
			return res, fmt.Errorf("deploycheck %v printed %q: %w", args, out, err)
		}
		return res, nil
	}

	if err := c.hotswap(work, hex.EncodeToString(suffix), deploycheck, appCmd, cli, want); err != nil {
		return err
	}

	first, err := writeDeployAssembly(work, "first", stack, "First")
	if err != nil {
		return err
	}
	second, err := writeDeployAssembly(work, "second", stack, "First", "Second")
	if err != nil {
		return err
	}
	directFirst, err := writeDeployAssembly(work, "direct-first", directStack, "First")
	if err != nil {
		return err
	}
	rollbackFirst, err := writeDeployTemplate(work, "rollback-first", rollbackStack, customResourceTemplate(false))
	if err != nil {
		return err
	}
	app, err := writeDestroyAssembly(work, "destroy-app", producer, consumer)
	if err != nil {
		return err
	}
	// Each stack is deleted through an assembly that holds it, since deploycheck finds a stack by name in its assembly.
	for s, dir := range map[string]string{stack: first, directStack: directFirst, rollbackStack: rollbackFirst} {
		defer func() {
			fmt.Fprintf(os.Stderr, "==> deleting stack %s\n", s)
			if _, derr := deploycheck("destroy", dir, s); derr != nil {
				err = fmt.Errorf("%w; and deleting stack %s failed, so delete it yourself: %v", err, s, derr)
			}
		}()
	}

	// The consumer is deleted before the producer whose export it imports, since deferred calls run last first.
	for _, s := range []string{producer, consumer} {
		defer func() {
			fmt.Fprintf(os.Stderr, "==> deleting stack %s\n", s)
			if _, derr := deploycheck("destroy", app, s); derr != nil {
				err = fmt.Errorf("%w; and deleting stack %s failed, so delete it yourself: %v", err, s, derr)
			}
		}()
	}

	fmt.Fprintf(os.Stderr, "==> toolkit prepares, in %s\n", region)
	if _, err := deploycheck("prepare", first, stack, "walle-toolkit-prepared"); err != nil {
		return err
	}
	if err := cli(first, stack, "--method=execute-change-set", "--change-set-name", "walle-toolkit-prepared"); err != nil {
		return err
	}
	if err := want(first, stack, "CREATE_COMPLETE", "First"); err != nil {
		return err
	}

	if err := cli(second, stack, "--method=prepare-change-set", "--change-set-name", "walle-cli-prepared"); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "==> toolkit executes")
	if _, err := deploycheck("execute", second, stack, "walle-cli-prepared"); err != nil {
		return err
	}
	if err := want(second, stack, "UPDATE_COMPLETE", "First", "Second"); err != nil {
		return err
	}
	out, err := deploycheck("skip", second, stack)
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
		return fmt.Errorf("the toolkit would deploy %s again, unchanged, where it should skip it", stack)
	}
	fmt.Fprintln(os.Stderr, "walle: change sets prepared by either tool deploy with the other, and the toolkit skips the unchanged stack")

	if err := c.direct(work, directStack, directFirst, deploycheck, cli, cliFails, want); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "walle: direct deployments behave as G.2 says")

	if err := c.rollback(work, directStack, rollbackStack, rollbackFirst, deploycheck, want); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "walle: rollbacks behave as G.7 says")

	if err := cli(app, "--all"); err != nil {
		return err
	}
	for _, s := range []string{producer, consumer} {
		if err := want(app, s, "CREATE_COMPLETE", "Handle"); err != nil {
			return err
		}
	}
	fmt.Fprintln(os.Stderr, "==> toolkit destroys the app, two stacks at once")
	if _, err := deploycheck("destroy-app", app); err != nil {
		return err
	}
	for _, s := range []string{producer, consumer} {
		if err := want(app, s, "NOT_FOUND"); err != nil {
			return err
		}
	}
	fmt.Fprintln(os.Stderr, "walle: the toolkit destroys a stack before the stack it depends on")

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
	if err := c.actions(r, work, hex.EncodeToString(suffix), deploycheck, assetcheck, appCmd, cli, want); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "walle: the deploy and rollback actions behave as K.3 says")

	if err := c.migrate(work, hex.EncodeToString(suffix), deploycheck, appCmd, want); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "walle: the deploy action migrates the resources a migrate file names into a new stack")

	if err := c.importCheck(work, hex.EncodeToString(suffix), deploycheck, appCmd, want); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "walle: the import action imports a resource a mapping names into a stack")

	if err := c.drift(work, hex.EncodeToString(suffix), cdk, env, deploycheck, cli); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "walle: the drift action checks a stack of more resources than a page holds")
	return nil
}

// driftParameters is how many SSM parameters the drift step's stack holds: more than a page of DescribeStackResourceDrifts holds by default (K.5-D11).
const driftParameters = 150

// drift runs the drift action's step (K.5-D11) on a stack of its own, named with suffix, which it deletes at the end, whatever happened.
func (c *compareDeployCmd) drift(work, suffix, cdk string, env []string, deploycheck func(...string) (string, error), cli func(string, string, ...string) error) (err error) {
	stack := "walle-compare-drift-" + suffix
	parameter := func(i int) string {
		return fmt.Sprintf("/walle-compare/%s/drift/%03d", suffix, i)
	}
	resources := map[string]any{}
	for i := range driftParameters {
		resources[fmt.Sprintf("Param%03d", i)] = map[string]any{"Type": "AWS::SSM::Parameter", "Properties": map[string]any{"Type": "String", "Value": "walle", "Name": parameter(i)}}
	}
	dir, err := writeDeployTemplate(work, "drift", stack, resources)
	if err != nil {
		return err
	}
	defer func() {
		fmt.Fprintf(os.Stderr, "==> deleting stack %s\n", stack)
		if _, derr := deploycheck("destroy", dir, stack); derr != nil {
			err = fmt.Errorf("%w; and deleting stack %s failed, so delete it yourself: %v", err, stack, derr)
		}
	}()

	if err := cli(dir, stack); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "==> a parameter changed outside CloudFormation, and another deleted")
	if _, err := deploycheck("drift-tamper", parameter(0), parameter(driftParameters-1)); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "==> toolkit checks the stack for drift")
	out, err := deploycheck("drift-app", dir)
	if err != nil {
		return err
	}
	var res struct {
		Stacks []struct {
			Name      string `json:"name"`
			Drifted   int    `json:"drifted"`
			Unchecked int    `json:"unchecked"`
			Records   int    `json:"records"`
		} `json:"stacks"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		return fmt.Errorf("deploycheck drift-app: %w", err)
	}
	if len(res.Stacks) != 1 || res.Stacks[0].Name != stack {
		return fmt.Errorf("checking %s for drift gave %+v, want its drift", stack, res)
	}
	s := res.Stacks[0]
	// The records read show that more than one page was read, as upstream reads every page since toolkit-lib 1.44.0, where before it its single call stopped at the first (K.5-D1).
	fmt.Fprintf(os.Stderr, "walle: report for K.5-D1: Toolkit.Drift read %d drift records for %d resources, and found %d drifted and %d unchecked\n", s.Records, driftParameters, s.Drifted, s.Unchecked)
	if s.Unchecked != 0 || s.Drifted != 2 {
		return fmt.Errorf("checking %s for drift found %d drifted and %d unchecked, want 2, one modified and one deleted, and none unchecked", stack, s.Drifted, s.Unchecked)
	}
	fmt.Fprintf(os.Stderr, "==> cdk %s drift %s, for the record\n", upstream.CLIVersion, stack)
	return runEnv(work, env, cdk, "drift", stack, "--app", dir, "--no-notices")
}

// appResult is what deploycheck's deploy-app and rollback-app commands print.
type appResult struct {
	Stacks []struct {
		Name    string            `json:"name"`
		NoOp    bool              `json:"noOp"`
		Result  string            `json:"result"`
		Outputs map[string]string `json:"outputs"`
	} `json:"stacks"`
	Requests []string `json:"requests"`
	Codes    []string `json:"codes"`
	Error    string   `json:"error"`
}

// asked reports whether the host was asked the request code.
func (a appResult) asked(code string) bool {
	return slices.Contains(a.Requests, code)
}

// actions runs the steps of the toolkit's deploy and rollback actions (K.3-D13), on stacks of their own, named with suffix, which it deletes at the end, whatever happened.
func (c *compareDeployCmd) actions(r *repo, work, suffix string, deploycheck, assetcheck func(...string) (string, error), app func(...string) (appResult, error), cli func(string, string, ...string) error, want func(string, string, string, ...string) error) (err error) {
	producer, consumer := "walle-compare-app-producer-"+suffix, "walle-compare-app-consumer-"+suffix
	loop, asset := "walle-compare-loop-"+suffix, "walle-compare-asset-"+suffix
	appDir, err := writeDestroyAssembly(work, "actions-app", producer, consumer)
	if err != nil {
		return err
	}
	loopFirst, err := writeDeployAssembly(work, "loop-first", loop, "First")
	if err != nil {
		return err
	}
	// Each stack is deleted through an assembly that holds it; the consumer before the producer whose export it imports, since deferred calls run last first.
	cleanup := func(dir, stack string) {
		fmt.Fprintf(os.Stderr, "==> deleting stack %s\n", stack)
		if _, derr := deploycheck("destroy", dir, stack); derr != nil {
			err = fmt.Errorf("%w; and deleting stack %s failed, so delete it yourself: %v", err, stack, derr)
		}
	}
	defer cleanup(appDir, producer)
	defer cleanup(appDir, consumer)
	defer cleanup(loopFirst, loop)

	// ok runs a deploycheck app command that must succeed.
	ok := func(args ...string) (appResult, error) {
		res, err := app(args...)
		if err == nil && res.Error != "" {
			err = fmt.Errorf("deploycheck %v failed: %s", args, res.Error)
		}
		return res, err
	}

	fmt.Fprintln(os.Stderr, "==> toolkit deploys an app, two stacks at once, writing an outputs file")
	toolkitOutputs, cliOutputs := filepath.Join(work, "toolkit-outputs.json"), filepath.Join(work, "cli-outputs.json")
	if _, err := ok("-concurrency", "2", "-outputs-file", toolkitOutputs, "deploy-app", appDir); err != nil {
		return err
	}
	for _, s := range []string{producer, consumer} {
		if err := want(appDir, s, "CREATE_COMPLETE", "Handle"); err != nil {
			return err
		}
	}
	if err := cli(appDir, "--all", "--outputs-file", cliOutputs); err != nil {
		return err
	}
	if err := sameOutputs(toolkitOutputs, cliOutputs); err != nil {
		return err
	}
	res, err := ok("deploy-app", appDir)
	if err != nil {
		return err
	}
	if len(res.Stacks) != 2 || !res.Stacks[0].NoOp || !res.Stacks[1].NoOp || res.asked("CDK_TOOLKIT_I5060") {
		return fmt.Errorf("redeploying the app gave %+v, want both stacks unchanged, with no approval asked", res)
	}
	fmt.Fprintln(os.Stderr, "walle: the toolkit's outputs file matches the CLI's, and a redeploy changes nothing")

	fmt.Fprintln(os.Stderr, "==> a replacement deployed with rollback disabled (K.3-D5)")
	parameter := func(name string) map[string]any {
		return map[string]any{
			"First": map[string]any{"Type": "AWS::CloudFormation::WaitConditionHandle"},
			// A parameter's name can't change without replacing it.
			"Param": map[string]any{"Type": "AWS::SSM::Parameter", "Properties": map[string]any{"Type": "String", "Value": "walle", "Name": "/walle-compare/" + suffix + "/" + name}},
		}
	}
	replFirst, err := writeDeployTemplate(work, "loop-replace-first", loop, parameter("first"))
	if err != nil {
		return err
	}
	replSecond, err := writeDeployTemplate(work, "loop-replace-second", loop, parameter("second"))
	if err != nil {
		return err
	}
	if _, err := ok("deploy-app", loopFirst); err != nil {
		return err
	}
	if _, err := ok("deploy-app", replFirst); err != nil {
		return err
	}
	if res, err = ok("-no-rollback", "deploy-app", replSecond); err != nil {
		return err
	}
	if !res.asked("CDK_TOOLKIT_I5050") {
		return fmt.Errorf("the replacement with rollback disabled gave %+v, want the question whether to roll back", res)
	}
	if err := want(replSecond, loop, "UPDATE_COMPLETE", "First", "Param"); err != nil {
		return err
	}

	out, err := deploycheck("toolkit-stack", "CDKToolkit")
	if err != nil {
		return err
	}
	var toolkit struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal([]byte(out), &toolkit); err != nil {
		return fmt.Errorf("deploycheck toolkit-stack: %w", err)
	}
	version, _ := strconv.Atoi(toolkit.Version)
	// Any status of a deployed stack, rolled back updates included, but not a failed creation, ROLLBACK_COMPLETE.
	bootstrapped := strings.HasSuffix(toolkit.Status, "_COMPLETE") && toolkit.Status != "ROLLBACK_COMPLETE" && !strings.HasPrefix(toolkit.Status, "DELETE")
	if !bootstrapped || version < 23 {
		fmt.Fprintf(os.Stderr, "walle: the region's bootstrap stack is %s, version %q, so the steps that roll back, which need version 23, and the default synthesizer's are skipped\n", toolkit.Status, toolkit.Version)
	} else {
		if err := c.rollbackActions(work, loop, app, ok, want); err != nil {
			return err
		}
	}

	fmt.Fprintln(os.Stderr, "==> a stack whose template loses its resources is deleted")
	empty, err := writeDeployTemplate(work, "loop-empty", loop, map[string]any{})
	if err != nil {
		return err
	}
	if res, err = ok("deploy-app", empty); err != nil {
		return err
	}
	if !slices.Contains(res.Codes, "CDK_TOOLKIT_W5022") || len(res.Stacks) != 0 {
		return fmt.Errorf("deploying %s with no resources gave %+v, want it deleted", loop, res)
	}
	if err := want(empty, loop, "NOT_FOUND"); err != nil {
		return err
	}

	if !bootstrapped || version < 23 {
		return nil
	}
	fmt.Fprintln(os.Stderr, "==> the CLI prepares a default synthesizer's stack, and the toolkit executes its change set")
	assetDir, err := writeAssetAssembly(r, work, "asset-app", asset)
	if err != nil {
		return err
	}
	defer cleanup(assetDir, asset)
	if err := cli(assetDir, "Stack1", "--method=prepare-change-set", "--change-set-name", "walle-cli-prepared"); err != nil {
		return err
	}
	if _, err := ok("-method", "execute-change-set", "-change-set", "walle-cli-prepared", "deploy-app", assetDir); err != nil {
		return err
	}
	if err := want(assetDir, asset, "CREATE_COMPLETE"); err != nil {
		return err
	}
	if err := c.deployAssets(r, work, suffix, deploycheck, assetcheck, ok, want); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "walle: the deploy action publishes assets as K.7 says")
	return nil
}

// rollbackActions runs the steps that roll the stack named loop back, which the region's bootstrap stack must allow: a deployment that rolls back first, and Toolkit.Rollback.
func (c *compareDeployCmd) rollbackActions(work, loop string, app, ok func(...string) (appResult, error), want func(string, string, string, ...string) error) error {
	fmt.Fprintln(os.Stderr, "==> a stack paused in UPDATE_FAILED, deployed with rollback")
	failing, err := writeDeployTemplate(work, "loop-failing", loop, map[string]any{
		"First":  map[string]any{"Type": "AWS::CloudFormation::WaitConditionHandle"},
		"Second": map[string]any{"Type": "AWS::CloudFormation::WaitConditionHandle"},
		// Never signalled, so it fails once its timeout of a second is up.
		"Wait": map[string]any{"Type": "AWS::CloudFormation::WaitCondition", "Properties": map[string]any{"Handle": map[string]string{"Ref": "Second"}, "Timeout": "1"}},
	})
	if err != nil {
		return err
	}
	second, err := writeDeployAssembly(work, "loop-second", loop, "First", "Second")
	if err != nil {
		return err
	}
	// CloudFormation creates no change set for second on the paused stack, since Wait was never created and First and Second were, so the deployment that rolls back first needs a change beyond the failing template's.
	third, err := writeDeployAssembly(work, "loop-third", loop, "First", "Second", "Third")
	if err != nil {
		return err
	}
	fail := func() error {
		res, err := app("-no-rollback", "deploy-app", failing)
		if err != nil {
			return err
		}
		if res.Error == "" {
			return fmt.Errorf("deploying %s's failing template succeeded, want it to fail", loop)
		}
		return want(failing, loop, "UPDATE_FAILED")
	}
	if err := fail(); err != nil {
		return err
	}
	res, err := ok("deploy-app", third)
	if err != nil {
		return err
	}
	approvals := 0
	for _, code := range res.Requests {
		if code == "CDK_TOOLKIT_I5060" {
			approvals++
		}
	}
	if !res.asked("CDK_TOOLKIT_I5050") || approvals != 2 || len(res.Stacks) != 1 || res.Stacks[0].NoOp {
		return fmt.Errorf("deploying %s paused gave %+v, want the question whether to roll back, the approval asked again after the rollback, and the stack deployed", loop, res)
	}
	if err := want(third, loop, "UPDATE_COMPLETE", "First", "Second", "Third"); err != nil {
		return err
	}

	fmt.Fprintln(os.Stderr, "==> Toolkit.Rollback on a stack paused in UPDATE_FAILED")
	if err := fail(); err != nil {
		return err
	}
	if res, err = ok("rollback-app", second); err != nil {
		return err
	}
	if len(res.Stacks) != 1 || res.Stacks[0].Result != "rolled-back" {
		return fmt.Errorf("rolling %s back gave %+v, want it rolled back", loop, res)
	}
	if err := want(second, loop, "UPDATE_ROLLBACK_COMPLETE", "First", "Second", "Third"); err != nil {
		return err
	}
	if res, err = app("rollback-app", second); err != nil {
		return err
	}
	if res.Error != "NoRollbackableStacks" {
		return fmt.Errorf("rolling %s back again gave %+v, want NoRollbackableStacks", loop, res)
	}
	fmt.Fprintln(os.Stderr, "walle: the deploy action rolls back first, and the rollback action rolls back")
	return nil
}

// sameOutputs fails unless two outputs files parse to the same stacks and outputs.
func sameOutputs(a, b string) error {
	parse := func(path string) (map[string]map[string]string, error) {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var out map[string]map[string]string
		if err := json.Unmarshal(data, &out); err != nil {
			return nil, fmt.Errorf("parsing %s: %w", path, err)
		}
		return out, nil
	}
	got, err := parse(a)
	if err != nil {
		return err
	}
	want, err := parse(b)
	if err != nil {
		return err
	}
	if !maps.EqualFunc(got, want, maps.Equal) {
		return fmt.Errorf("the toolkit's outputs file holds %v, the CLI's %v", got, want)
	}
	return nil
}

// writeAssetAssembly writes, in the directory name under work, the fixture corpus's two-empty-stacks assembly with only its first stack, Stack1, deployed as stack, whose template is an asset, as aws-cdk-lib's default synthesizer writes it, and returns the directory.
func writeAssetAssembly(r *repo, work, name, stack string) (string, error) {
	dir := filepath.Join(work, name)
	if err := os.CopyFS(dir, os.DirFS(filepath.Join(r.root, "internal", "fixtures", "testdata", "two-empty-stacks", "cdk.out"))); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "manifest.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var manifest map[string]any
	if err := json.Unmarshal(data, &manifest); err != nil {
		return "", err
	}
	artifacts, _ := manifest["artifacts"].(map[string]any)
	delete(artifacts, "Stack2")
	delete(artifacts, "Stack2.assets")
	s1, _ := artifacts["Stack1"].(map[string]any)
	props, _ := s1["properties"].(map[string]any)
	if props == nil {
		return "", fmt.Errorf("%s has no stack Stack1", path)
	}
	props["stackName"] = stack
	if data, err = json.Marshal(manifest); err != nil {
		return "", err
	}
	return dir, os.WriteFile(path, data, 0o644)
}

// rollback runs the rollback steps (G.7-D8): on stack, left UPDATE_COMPLETE with the resources First and Second by the direct steps, and on custom, a new stack whose assembly is customFirst.
func (c *compareDeployCmd) rollback(work, stack, custom, customFirst string, deploycheck func(...string) (string, error), want func(string, string, string, ...string) error) error {
	// result runs a deploycheck command that prints {"result": ...} on dir and stack, with flags, and returns the result.
	result := func(command, dir, stack string, flags ...string) (string, error) {
		out, err := deploycheck(append(flags, command, dir, stack)...)
		if err != nil {
			return "", err
		}
		var got struct {
			Result string `json:"result"`
		}
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			return "", fmt.Errorf("deploycheck %s: %w", command, err)
		}
		return got.Result, nil
	}
	wantResult := func(want, command, dir, stack string, flags ...string) error {
		got, err := result(command, dir, stack, flags...)
		if err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("deploycheck %v %s of %s was %s, want %s", flags, command, stack, got, want)
		}
		return nil
	}

	fmt.Fprintln(os.Stderr, "==> rolling back a stack paused in UPDATE_FAILED")
	second, err := writeDeployAssembly(work, "rollback-second", stack, "First", "Second")
	if err != nil {
		return err
	}
	failing, err := writeDeployTemplate(work, "rollback-failing", stack, map[string]any{
		"First":  map[string]any{"Type": "AWS::CloudFormation::WaitConditionHandle"},
		"Second": map[string]any{"Type": "AWS::CloudFormation::WaitConditionHandle"},
		"Wait":   map[string]any{"Type": "AWS::CloudFormation::WaitCondition", "Properties": map[string]any{"Handle": map[string]string{"Ref": "Second"}, "Timeout": "1"}},
	})
	if err != nil {
		return err
	}
	if _, err := deploycheck("-no-rollback", "direct", failing, stack); err == nil {
		return fmt.Errorf("direct deployment of %s's failing template succeeded, want it to fail", stack)
	}
	// A deployment's approval after the rollback rests on GetTemplate returning the failed update's template while the stack is paused, and the one from before it once it is rolled back.
	if err := want(failing, stack, "UPDATE_FAILED", "First", "Second", "Wait"); err != nil {
		return err
	}
	if err := wantResult("rolled-back", "rollback", second, stack); err != nil {
		return err
	}
	if err := want(second, stack, "UPDATE_ROLLBACK_COMPLETE", "First", "Second"); err != nil {
		return err
	}
	if err := wantResult("not-rollbackable", "rollback", second, stack); err != nil {
		return err
	}

	fmt.Fprintln(os.Stderr, "==> recovering a stack from UPDATE_ROLLBACK_FAILED")
	customSecond, err := writeDeployTemplate(work, "rollback-custom-second", custom, customResourceTemplate(true))
	if err != nil {
		return err
	}
	if err := wantResult("deployed", "direct", customFirst, custom); err != nil {
		return err
	}
	// The update fails at the wait condition, and its rollback fails at the custom resource.
	if _, err := deploycheck("direct", customSecond, custom); err == nil {
		return fmt.Errorf("direct deployment of %s's second template succeeded, want it to fail", custom)
	}
	// Only the status: which template CloudFormation holds while a rollback is stuck isn't settled.
	if err := want(customSecond, custom, "UPDATE_ROLLBACK_FAILED"); err != nil {
		return err
	}
	// Reported, not judged: whether CloudFormation creates a change set for a stack in UPDATE_ROLLBACK_FAILED (#47).
	// The probe's template differs from both versions, so that a change set created can't be empty, and any error is a refusal.
	probeResources := customResourceTemplate(false)
	probeResources["Probe"] = map[string]any{"Type": "AWS::CloudFormation::WaitConditionHandle"}
	probe, err := writeDeployTemplate(work, "rollback-custom-probe", custom, probeResources)
	if err != nil {
		return err
	}
	if _, err := deploycheck("prepare", probe, custom, "walle-probe"); err != nil {
		fmt.Fprintf(os.Stderr, "walle: report for #47: CloudFormation refused a change set on a stack in UPDATE_ROLLBACK_FAILED: %v\n", err)
	} else {
		fmt.Fprintln(os.Stderr, "walle: report for #47: CloudFormation created a change set on a stack in UPDATE_ROLLBACK_FAILED")
		if _, err := deploycheck("delete-change-set", probe, custom, "walle-probe"); err != nil {
			return err
		}
	}
	if _, err := result("rollback", customFirst, custom); err == nil {
		return fmt.Errorf("rollback of %s succeeded without skipping the custom resource, want it to fail", custom)
	}
	if err := want(customFirst, custom, "UPDATE_ROLLBACK_FAILED"); err != nil {
		return err
	}
	if err := wantResult("rolled-back", "rollback", customFirst, custom, "-force"); err != nil {
		return err
	}
	return want(customFirst, custom, "UPDATE_ROLLBACK_COMPLETE", "Custom", "Handler", "HandlerRole")
}

// customHandler is the inline Lambda handler of customResourceTemplate's custom resource: it fails an update whose new properties say FailOnUpdate "true", and answers everything else with success, always with one physical ID, so that no update replaces the resource.
const customHandler = `import cfnresponse

def handler(event, context):
    props = event.get('ResourceProperties', {})
    ok = not (event['RequestType'] == 'Update' and props.get('FailOnUpdate') == 'true')
    cfnresponse.send(event, context, cfnresponse.SUCCESS if ok else cfnresponse.FAILED, {}, 'walle-custom')
`

// customResourceTemplate returns the resources of the stack that ends in UPDATE_ROLLBACK_FAILED: a custom resource whose handler fails an update to FailOnUpdate "true", which the first version has; the second has "false", so that its update succeeds, and a wait condition that fails after the custom resource is updated, so that the rollback updates it back to "true", which fails.
func customResourceTemplate(second bool) map[string]any {
	failOnUpdate := "true"
	if second {
		failOnUpdate = "false"
	}
	resources := map[string]any{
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
			"Code":    map[string]any{"ZipFile": customHandler},
		}},
		"Custom": map[string]any{"Type": "Custom::WalleRollback", "Properties": map[string]any{"ServiceToken": map[string]any{"Fn::GetAtt": []string{"Handler", "Arn"}}, "FailOnUpdate": failOnUpdate}},
	}
	if second {
		resources["Handle"] = map[string]any{"Type": "AWS::CloudFormation::WaitConditionHandle"}
		resources["Wait"] = map[string]any{"Type": "AWS::CloudFormation::WaitCondition", "DependsOn": "Custom", "Properties": map[string]any{"Handle": map[string]string{"Ref": "Handle"}, "Timeout": "1"}}
	}
	return resources
}

// direct runs the direct-deployment steps on stack (G.2-D6).
// first is the assembly of the stack with one resource, which Run deletes the stack through.
func (c *compareDeployCmd) direct(work, stack, first string, deploycheck func(...string) (string, error), cli, cliFails func(string, string, ...string) error, want func(string, string, string, ...string) error) error {
	second, err := writeDeployAssembly(work, "direct-second", stack, "First", "Second")
	if err != nil {
		return err
	}
	failing, err := writeDeployTemplate(work, "direct-failing", stack, map[string]any{
		"First":  map[string]any{"Type": "AWS::CloudFormation::WaitConditionHandle"},
		"Second": map[string]any{"Type": "AWS::CloudFormation::WaitConditionHandle"},
		// Never signalled, so it fails once its timeout of a second is up.
		"Wait": map[string]any{"Type": "AWS::CloudFormation::WaitCondition", "Properties": map[string]any{"Handle": map[string]string{"Ref": "Second"}, "Timeout": "1"}},
	})
	if err != nil {
		return err
	}
	direct := func(dir, result string, flags ...string) error {
		out, err := deploycheck(append(flags, "direct", dir, stack)...)
		if err != nil {
			return err
		}
		var got struct {
			Result string `json:"result"`
		}
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			return fmt.Errorf("deploycheck direct: %w", err)
		}
		if got.Result != result {
			return fmt.Errorf("direct deployment of %s was %s, want %s", stack, got.Result, result)
		}
		return nil
	}

	fmt.Fprintln(os.Stderr, "==> an empty REVIEW_IN_PROGRESS stack (G.2-D3)")
	shell := func() error {
		if _, err := deploycheck("prepare", first, stack, "walle-shell"); err != nil {
			return err
		}
		// The toolkit reads no template for a REVIEW_IN_PROGRESS stack, and the AWS fake's GetTemplate returns one with no resources, though the change set holds some.
		if err := want(first, stack, "REVIEW_IN_PROGRESS", []string{}...); err != nil {
			return err
		}
		_, err := deploycheck("delete-change-set", first, stack, "walle-shell")
		return err
	}
	if err := shell(); err != nil {
		return err
	}
	// Whether CloudFormation accepts the CLI's CreateStack on such a stack is the service's behaviour, not upstream's, so the CLI's result is reported, not judged.
	if err := cli(first, stack, "--method=direct"); err != nil {
		fmt.Fprintf(os.Stderr, "walle: report for G.2-D3: the CLI's direct deployment onto an empty REVIEW_IN_PROGRESS stack failed: %v\n", err)
	} else {
		fmt.Fprintln(os.Stderr, "walle: report for G.2-D3: the CLI's direct deployment onto an empty REVIEW_IN_PROGRESS stack succeeded")
		// The toolkit's own step needs the empty stack again.
		if _, err := deploycheck("destroy", first, stack); err != nil {
			return err
		}
		if err := shell(); err != nil {
			return err
		}
	}
	if err := direct(first, "deployed"); err != nil {
		return err
	}
	if err := want(first, stack, "CREATE_COMPLETE", "First"); err != nil {
		return err
	}

	fmt.Fprintln(os.Stderr, "==> a no-op and an update")
	if err := direct(first, "no-op"); err != nil {
		return err
	}
	if err := direct(second, "deployed"); err != nil {
		return err
	}
	if err := want(second, stack, "UPDATE_COMPLETE", "First", "Second"); err != nil {
		return err
	}

	fmt.Fprintln(os.Stderr, "==> a stack paused in UPDATE_FAILED (G.2-D2)")
	if _, err := deploycheck("-no-rollback", "direct", failing, stack); err == nil {
		return fmt.Errorf("direct deployment of %s's failing template succeeded, want it to fail", stack)
	}
	if err := want(failing, stack, "UPDATE_FAILED", "First", "Second", "Wait"); err != nil {
		return err
	}
	if err := cliFails(second, stack, "--method=direct"); err != nil {
		return err
	}
	if err := direct(second, "needs-rollback-first"); err != nil {
		return err
	}
	if err := direct(second, "deployed", "-no-rollback"); err != nil {
		return err
	}
	return want(second, stack, "UPDATE_COMPLETE", "First", "Second")
}

// writeDeployAssembly writes, in the directory name under work, an assembly with one environment-agnostic stack, named stack, that holds a wait condition handle for each of resources, and returns the directory.
func writeDeployAssembly(work, name, stack string, resources ...string) (string, error) {
	res := map[string]any{}
	for _, r := range resources {
		res[r] = map[string]string{"Type": "AWS::CloudFormation::WaitConditionHandle"}
	}
	return writeDeployTemplate(work, name, stack, res)
}

// writeDeployTemplate writes, in the directory name under work, an assembly with one environment-agnostic stack, named stack, whose template holds resources, and returns the directory.
func writeDeployTemplate(work, name, stack string, resources map[string]any) (string, error) {
	dir := filepath.Join(work, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	// Sorted, so that the template lists its resources in the order want compares them in.
	template, err := json.Marshal(map[string]any{"Resources": resources}, json.Deterministic(true))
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

// writeDestroyAssembly writes, in the directory name under work, an assembly with two environment-agnostic stacks, each holding a wait condition handle: producer, which exports the handle's name, and consumer, which imports it in an output and depends on producer; and returns the directory.
func writeDestroyAssembly(work, name, producer, consumer string) (string, error) {
	dir := filepath.Join(work, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	handle := map[string]any{"Handle": map[string]string{"Type": "AWS::CloudFormation::WaitConditionHandle"}}
	templates := map[string]map[string]any{
		producer: {"Resources": handle, "Outputs": map[string]any{"Handle": map[string]any{"Value": map[string]string{"Ref": "Handle"}, "Export": map[string]string{"Name": producer + "-handle"}}}},
		consumer: {"Resources": handle, "Outputs": map[string]any{"Imported": map[string]any{"Value": map[string]string{"Fn::ImportValue": producer + "-handle"}}}},
	}
	artifacts := map[string]any{}
	for stack, template := range templates {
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
			"properties":  map[string]string{"templateFile": stack + ".template.json"},
		}
	}
	artifacts[consumer].(map[string]any)["dependencies"] = []string{producer}
	manifest, err := json.Marshal(map[string]any{"version": "54.0.0", "artifacts": artifacts})
	if err != nil {
		return "", err
	}
	return dir, os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0o644)
}
