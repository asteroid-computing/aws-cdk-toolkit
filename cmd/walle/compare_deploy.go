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

// compareDeployCmd checks the toolkit's deployments against a real account, beside the CLI's: G.1's interoperability check, which replaces its sandbox suite (G.1-D11), G.2's checks of direct deployment (G.2-D6), and G.7's of rollback (G.7-D8).
//
// First the toolkit prepares a change set that creates a stack and the CLI executes it, with --method=execute-change-set; then the CLI prepares one that updates it, with --method=prepare-change-set, and the toolkit executes it.
// The toolkit must then find the stack unchanged, and skip deploying it again, reading the template CloudFormation holds (G.6-D6).
//
// Then a second stack is deployed directly: an empty REVIEW_IN_PROGRESS stack, which the CLI's direct deployment fails on, is replaced (G.2-D3); the stack is created, redeployed as a no-op, and updated; an update that fails with rollback disabled leaves it UPDATE_FAILED, which the CLI's direct deployment, with rollback, fails on, and the toolkit's says needs a rollback first (G.2-D2); and an update with rollback disabled then deploys.
//
// Then the toolkit rolls back: the second stack, paused in UPDATE_FAILED again, is rolled back, and a second rollback finds nothing to do; and a third stack is put in UPDATE_ROLLBACK_FAILED on purpose, by a custom resource whose handler fails the rollback's update, which a plain rollback can't recover and a forced one does, skipping it.
// On that stack it also reports, without judging, whether CloudFormation creates a change set for a stack in UPDATE_ROLLBACK_FAILED, the question open on #47.
//
// Then the toolkit destroys an app of two stacks, deployed by the CLI, in which walle-compare-consumer-<random> imports an output that walle-compare-producer-<random> exports, and so depends on it: Toolkit.Destroy, two stacks at once, must delete the consumer first, since CloudFormation refuses to delete an export in use (G.8-D7).
//
// After each step, the stack must be in the status the deployment leaves it in, with the resources its template declares.
// The stacks are named walle-compare-deploy-<random>, walle-compare-direct-<random>, walle-compare-rollback-<random>, walle-compare-producer-<random> and walle-compare-consumer-<random>; the first two hold only wait conditions and their handles, the last two only wait condition handles, and the third a Lambda function, its role, which has no permissions, and the custom resource, all of which cost nothing at rest; and they are deleted at the end, whatever happened.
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
	return nil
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
	if _, err := deploycheck("prepare", first, stack, "walle-shell"); err != nil {
		return err
	}
	if _, err := deploycheck("delete-change-set", first, stack, "walle-shell"); err != nil {
		return err
	}
	if err := cliFails(first, stack, "--method=direct"); err != nil {
		return err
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
