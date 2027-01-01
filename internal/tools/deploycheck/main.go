// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

// Command deploycheck runs the toolkit's deployment steps against a real AWS account, one step per invocation, so that `./walle compare deploy` and `./walle compare validate` can interleave them with the CDK CLI's, and `./walle compare orphan` can check orphaning (G.1-D11, G.2-D6, G.6-D6, G.7-D8, K.3-D13, K.5-D11, M.10-D9, M.5-D10).
//
// Run it from the repository root, with credentials for the account to deploy to:
//
//	go run ./internal/tools/deploycheck [-profile name] [-region name] [-no-rollback] [-force] [-orphan ids] [-concurrency n] [-outputs-file path] [-method name] [-change-set name] [-migrate-file path] [-mapping json] [-since ms] [-for duration] [-v] <command> <assembly dir> [stack] [change set]
//
// The commands are:
//
//   - prepare: create the named change set for the stack, and leave it for someone else to execute;
//   - execute: execute the named change set, which someone else created, and wait for the deployment;
//   - direct: deploy the stack directly, without a change set, and print what came of it as JSON: {"result": "deployed"}, "no-op" or "needs-rollback-first";
//   - rollback: roll the stack back, with -force skipping the resources that fail a continued rollback, or -orphan the comma-separated logical IDs given, and print what came of it as JSON: {"result": "rolled-back"} or "not-rollbackable";
//   - skip: print whether a deployment of the stack would be skipped, as JSON: {"skip": true} or false;
//   - delete-change-set: delete the named change set, leaving the stack, as a REVIEW_IN_PROGRESS stack whose last change set goes is left;
//   - status: print the stack's status and the logical IDs of the resources of the template GetTemplate returns for it, as JSON;
//   - destroy: delete the stack, if it exists, and wait for it to go, with deploy.Destroy (G.8);
//   - destroy-app: destroy every stack of the assembly with Toolkit.Destroy, two at once, which takes no stack (G.8-D7);
//   - deploy-app: deploy every stack of the assembly with Toolkit.Deploy, which takes no stack: -concurrency stacks at once, with rollback disabled by -no-rollback, forced by -force, by the method -method names, change-set (the default), direct, execute-change-set or hotswap, a hotswap deployment that skips the changes it can't hotswap, executing the change set -change-set names, writing -outputs-file, and migrating the resources -migrate-file names into the first stack;
//     it prints what came of it as JSON, {"stacks": [{"name": ..., "noOp": ..., "outputs": {...}}], "requests": [codes], "codes": [codes], "error": ...}, the requests and messages the host was sent, by code, and the error's Code, or its text, and exits with status 1 when the deployment failed;
//   - rollback-app: roll back every stack of the assembly with Toolkit.Rollback, which takes no stack, with -force and -orphan as for rollback, and prints {"stacks": [{"name": ..., "result": ...}], "error": ...}, exiting with status 1 when the rollback failed (K.3-D13);
//   - toolkit-stack: print the status of the bootstrap stack named in place of the assembly directory, and its bootstrap version, as JSON, {"status": ..., "version": ...}, reading it without changing it, which status, whose lookup deletes a stack whose creation failed, can't promise;
//   - drift-app: check every stack of the assembly for drift with Toolkit.Drift, which takes no stack, and print what came of it as JSON, {"stacks": [{"name": ..., "drifted": ..., "unchecked": ..., "records": ...}], "codes": [codes], "error": ...}, the number of drift records CloudFormation returned beside the counts, exiting with status 1 when the action failed (K.5-D11);
//   - delete-parameter: delete the SSM parameter named in place of the assembly directory, if it exists;
//   - drift-tamper: change an SSM parameter outside CloudFormation, overwriting the value of the parameter named in place of the assembly directory, and delete the parameter named in place of the stack, so that a drift check finds one modified and one deleted (K.5-D11);
//   - validate-app: validate every stack of the assembly online with Toolkit.Validate, which takes no stack, and print what came of it as JSON, {"conclusion": ..., "reports": [{"plugin": ..., "violations": [{"rule": ..., "description": ..., "logicalId": ...}]}], "codes": [codes], "error": ...}, exiting with status 1 when the action failed, but not when the report concludes in failure (M.10-D9);
//   - import-app: import, with Toolkit.Import, the resources the JSON mapping -mapping names into the assembly's only stack, and print what came of it as JSON, {"stack": ..., "mapping": {...}, "skipped": [names], "codes": [codes], "error": ...}, exiting with status 1 when the action failed;
//   - orphan-app: orphan the resources under the construct path given in place of the stack with Toolkit.Orphan, and print what came of it as JSON, {"stack": ..., "resources": [logical IDs], "mapping": {logical ID: {identifier: value}}, "codes": [codes], "error": ...}, exiting with status 1 when the action failed (M.5-D10);
//   - refactor-app: move the resources that moved between the deployed stacks and those of the assembly with Toolkit.Refactor, and print what came of it as JSON, {"environments": [{"mappings": [{"type": ..., "source": ..., "destination": ...}], "refactored": ...}], "requests": [codes], "codes": [codes], "error": ...}, exiting with status 1 when the action failed;
//   - bucket: print whether the S3 bucket named in place of the assembly directory exists, from HeadBucket, as JSON, {"exists": true} or false (M.5-D10);
//   - delete-bucket: delete the empty S3 bucket named in place of the assembly directory;
//   - invoke: invoke the Lambda function whose logical ID is given in place of the stack, in the deployed stack named in place of the assembly directory, and print what it returned as JSON, {"payload": ...};
//   - logs: find the log groups of the deployed stack with the log monitor's AddStack, tail them from -since, in milliseconds since the epoch, for -for, and print what came of it as JSON, {"groups": [names], "lines": [I5033 texts], "codes": [codes]}, the log groups the monitor started with and the log lines it sent;
//   - watch-app: watch the directory given in place of the assembly directory with Toolkit.WatchDeploy, deploying the assembly in its subdirectory assembly by a hotswap; once the first deployment has finished, copy each template of the assembly directory given in place of the stack over the one of the same name, as the app's synthesis would, and write the file app.txt, as an edit to the app would; once the deployment that change starts has finished, stop, and print what came of it as JSON, {"deployments": n, "stacks": [{"name": ..., "noOp": ...}], "errors": [texts], "codes": [codes], "error": ...}, the deployments finished, each stack deployed with whether it was a no-op, in order, and the error messages the watch sent; each deployment may take -for.
//
// For the commands that take a stack, its template must be small enough to send inline, since they publish nothing; deploy-app publishes the assets, as Toolkit.Deploy does (K.7).
package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/bootstrap"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/deploy"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/diagnose"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/logsmonitor"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost/console"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkit"
)

const usage = "usage: deploycheck [-profile name] [-region name] [-no-rollback] [-force] [-orphan ids] [-concurrency n] [-outputs-file path] [-method name] [-change-set name] [-migrate-file path] [-mapping json] [-since ms] [-for duration] [-v] <prepare|execute|direct|rollback|skip|delete-change-set|status|destroy|destroy-app|deploy-app|rollback-app|toolkit-stack|drift-app|drift-tamper|delete-parameter|validate-app|import-app|orphan-app|refactor-app|bucket|delete-bucket|invoke|logs|watch-app> <assembly dir> [stack] [change set]"

func main() {
	profile := flag.String("profile", "", "AWS profile to use")
	region := flag.String("region", "", "AWS region to use instead of the profile's")
	noRollback := flag.Bool("no-rollback", false, "deploy with rollback disabled")
	force := flag.Bool("force", false, "rollback: skip the resources that fail a continued rollback")
	orphan := flag.String("orphan", "", "rollback: the comma-separated logical IDs of resources a continued rollback skips")
	concurrency := flag.Int("concurrency", 0, "deploy-app: how many stacks to deploy at once")
	outputsFile := flag.String("outputs-file", "", "deploy-app: the file to write the stacks' outputs to")
	method := flag.String("method", "change-set", "deploy-app: change-set, direct, execute-change-set or hotswap")
	changeSet := flag.String("change-set", "", "deploy-app: the name of the change set to create or execute")
	migrateFile := flag.String("migrate-file", "", "deploy-app: the migrate file whose resources to import into the first stack")
	mapping := flag.String("mapping", "", "import-app: the resources to import, as JSON, by logical ID")
	since := flag.Int64("since", 0, "logs: when to read the log groups from, in milliseconds since the epoch; 0 means now")
	tail := flag.Duration("for", 30*time.Second, "logs: how long to tail the log groups; watch-app: how long each deployment may take")
	verbose := flag.Bool("v", false, "show debug messages")
	flag.Parse()
	args := flag.Args()
	if len(args) == 3 && args[0] == "logs" {
		if err := logs(context.Background(), args[1], args[2], *profile, *region, *since, *tail, *verbose); err != nil {
			fmt.Fprintln(os.Stderr, "deploycheck:", err)
			os.Exit(1)
		}
		return
	}
	var orphans []string
	if *orphan != "" {
		orphans = strings.Split(*orphan, ",")
	}
	if len(args) == 3 && args[0] == "orphan-app" {
		if err := orphanApp(context.Background(), args[1], args[2], *profile, *region, *verbose); err != nil {
			fmt.Fprintln(os.Stderr, "deploycheck:", err)
			os.Exit(1)
		}
		return
	}
	if len(args) == 2 && args[0] == "import-app" {
		if err := importApp(context.Background(), args[1], *mapping, *profile, *region, *verbose); err != nil {
			fmt.Fprintln(os.Stderr, "deploycheck:", err)
			os.Exit(1)
		}
		return
	}
	if len(args) == 2 && args[0] == "refactor-app" {
		if err := refactorApp(context.Background(), args[1], *profile, *region, *verbose); err != nil {
			fmt.Fprintln(os.Stderr, "deploycheck:", err)
			os.Exit(1)
		}
		return
	}
	if len(args) == 2 && args[0] == "delete-parameter" {
		if err := deleteParameter(context.Background(), args[1], *profile, *region); err != nil {
			fmt.Fprintln(os.Stderr, "deploycheck:", err)
			os.Exit(1)
		}
		return
	}
	if len(args) == 2 && (args[0] == "bucket" || args[0] == "delete-bucket") {
		if err := bucket(context.Background(), args[0] == "delete-bucket", args[1], *profile, *region); err != nil {
			fmt.Fprintln(os.Stderr, "deploycheck:", err)
			os.Exit(1)
		}
		return
	}
	if len(args) == 3 && args[0] == "watch-app" {
		if err := watchApp(context.Background(), args[1], args[2], *profile, *region, *tail, *verbose); err != nil {
			fmt.Fprintln(os.Stderr, "deploycheck:", err)
			os.Exit(1)
		}
		return
	}
	if len(args) == 3 && args[0] == "invoke" {
		if err := invoke(context.Background(), args[1], args[2], *profile, *region); err != nil {
			fmt.Fprintln(os.Stderr, "deploycheck:", err)
			os.Exit(1)
		}
		return
	}
	if len(args) == 3 && args[0] == "drift-tamper" {
		if err := driftTamper(context.Background(), args[1], args[2], *profile, *region); err != nil {
			fmt.Fprintln(os.Stderr, "deploycheck:", err)
			os.Exit(1)
		}
		return
	}
	if len(args) == 2 && (args[0] == "destroy-app" || args[0] == "deploy-app" || args[0] == "rollback-app" || args[0] == "toolkit-stack" || args[0] == "drift-app" || args[0] == "validate-app") {
		var err error
		switch args[0] {
		case "validate-app":
			err = validateApp(context.Background(), args[1], *profile, *region, *verbose)
		case "drift-app":
			err = driftApp(context.Background(), args[1], *profile, *region, *verbose)
		case "toolkit-stack":
			err = toolkitStack(context.Background(), args[1], *profile, *region)
		case "destroy-app":
			err = destroyApp(context.Background(), args[1], *profile, *region, *verbose)
		case "deploy-app":
			opts := toolkit.DeployOptions{Concurrency: *concurrency, OutputsFile: *outputsFile, Force: *force, MigrateFile: *migrateFile}
			if *noRollback {
				opts.Rollback = toolkit.RollbackDisabled
			}
			switch *method {
			case "change-set":
				opts.Method = &toolkit.ChangeSetDeployment{Name: *changeSet}
			case "direct":
				opts.Method = &toolkit.DirectDeployment{}
			case "execute-change-set":
				opts.Method = &toolkit.ExecuteChangeSetDeployment{Name: *changeSet}
			case "hotswap":
				opts.Method = &toolkit.HotswapDeployment{}
			default:
				err = fmt.Errorf("unknown method %q", *method)
			}
			if err == nil {
				err = deployApp(context.Background(), args[1], *profile, *region, *verbose, opts)
			}
		case "rollback-app":
			err = rollbackApp(context.Background(), args[1], *profile, *region, *verbose, toolkit.RollbackOptions{OrphanFailedResources: *force, OrphanLogicalIDs: orphans})
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "deploycheck:", err)
			os.Exit(1)
		}
		return
	}
	if len(args) < 3 || (args[0] == "prepare" || args[0] == "execute" || args[0] == "delete-change-set") != (len(args) == 4) {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err := run(context.Background(), args, *profile, *region, *noRollback, *verbose, deploy.RollbackStackOptions{OrphanFailedResources: *force, OrphanLogicalIDs: orphans}); err != nil {
		fmt.Fprintln(os.Stderr, "deploycheck:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, profile, region string, noRollback, verbose bool, rollback deploy.RollbackStackOptions) error {
	command, dir, name := args[0], args[1], args[2]
	host := console.Default()
	if verbose {
		host.Level = iohost.LevelDebug
	}
	io := iohelper.New(host, iohost.ActionDeploy)

	a, err := cloudassembly.Load(dir, cloudassembly.LoadOptions{})
	if err != nil {
		return err
	}
	var stack *cloudassembly.Stack
	for _, s := range a.Stacks() {
		if s.StackName == name {
			stack = s
		}
	}
	if stack == nil {
		return fmt.Errorf("no stack %s in %s", name, dir)
	}

	p, err := awsauth.NewProvider(ctx, io, awsauth.Options{Profile: profile, Region: region})
	if err != nil {
		return err
	}
	env, err := p.ResolveEnvironment(ctx, stack.Environment)
	if err != nil {
		return err
	}
	cfg, _, err := p.ForEnvironment(ctx, env, awsauth.ForWriting, nil)
	if err != nil {
		return err
	}
	cfn := cloudformation.NewFromConfig(cfg)

	// Destroy looks the stack up itself, and must find it as it is, not after Lookup has deleted a failed creation.
	if command == "destroy" {
		_, err := deploy.Destroy(ctx, deploy.DestroyOptions{CFN: cfn, IO: io, Artifact: stack, Name: name})
		return err
	}

	deployed, err := deploy.Lookup(ctx, cfn, io, name, 0)
	if err != nil {
		return err
	}
	target := deploy.Target{
		CFN:                   cfn,
		IO:                    io,
		Deployed:              deployed,
		Artifact:              stack,
		TerminationProtection: stack.TerminationProtection,
		Diagnoser:             diagnose.New(diagnose.Options{CFN: cfn, IO: io, Tracer: diagnose.NewStackTracer(stack), TopLevelStackHierarchicalID: stack.HierarchicalID()}),
	}
	if noRollback {
		target.Rollback = deploy.RollbackDisabled
	}

	switch command {
	case "prepare":
		return prepare(ctx, io, target, stack, env, args[3])
	case "execute":
		deployedTemplate, err := deploy.DeployedTemplate(ctx, deployed)
		if err != nil {
			return err
		}
		template, err := cfntemplate.ReadTemplateFile(stack.TemplatePath())
		if err != nil {
			return err
		}
		cs, err := deploy.DescribeExisting(ctx, target, args[3], diagnose.Templates{Deployed: deployedTemplate, Generated: template})
		if err != nil {
			return err
		}
		res, err := cs.Execute(ctx)
		if err != nil {
			return err
		}
		if _, ok := res.(*deploy.Deployed); !ok {
			return fmt.Errorf("change set not executed: %#v", res)
		}
		return nil
	case "direct":
		return direct(ctx, io, target, stack, env)
	case "rollback":
		rollback.CFN, rollback.IO, rollback.StackName, rollback.Artifact = cfn, io, name, stack
		r, err := deploy.RollbackStack(ctx, rollback)
		if err != nil {
			return err
		}
		result := "rolled-back"
		if r.NotRollbackable {
			result = "not-rollbackable"
		}
		b, err := json.Marshal(map[string]string{"result": result})
		if err != nil {
			return err
		}
		fmt.Println(string(b))
		return nil
	case "skip":
		return skip(ctx, io, target, stack, env)
	case "delete-change-set":
		id, err := deployed.StackID()
		if err != nil {
			return err
		}
		if _, err := cfn.DeleteChangeSet(ctx, &cloudformation.DeleteChangeSetInput{StackName: aws.String(id), ChangeSetName: aws.String(args[3])}); err != nil {
			return err
		}
		return diagnose.NewDescriber(cfn, io, id, args[3], diagnose.Templates{}).WaitForGone(ctx)
	case "status":
		return status(ctx, cfn, deployed)
	}
	return errors.New(usage)
}

// stackInputs returns what a deployment of stack sends, as K.3 will build it.
func stackInputs(ctx context.Context, io *iohelper.Helper, t deploy.Target, stack *cloudassembly.Stack, env cloudassembly.Environment) (deploy.StackInputs, error) {
	noToolkit := func(context.Context) (cfnstack.ToolkitInfo, error) {
		return nil, errors.New("the template is too large to send inline, and deploycheck publishes nothing")
	}
	body, err := cfnstack.BodyParameter(ctx, io, stack, env, nil, noToolkit, nil)
	if err != nil {
		return deploy.StackInputs{}, err
	}
	template, err := cfntemplate.ReadTemplateFile(stack.TemplatePath())
	if err != nil {
		return deploy.StackInputs{}, err
	}
	params, err := deploy.StackParameters{}.Resolve(deploy.NewTemplateParameters(template), stack.StackName, nil, t.Deployed.Parameters())
	if err != nil {
		return deploy.StackInputs{}, err
	}
	arns, err := deploy.NotificationARNs(nil, false, stack.NotificationARNs)
	if err != nil {
		return deploy.StackInputs{}, err
	}
	return deploy.StackInputs{Template: body, Parameters: params.API, Tags: deploy.StackTags(nil, stack.Tags), NotificationARNs: arns}, nil
}

func prepare(ctx context.Context, io *iohelper.Helper, t deploy.Target, stack *cloudassembly.Stack, env cloudassembly.Environment, changeSet string) error {
	in, err := stackInputs(ctx, io, t, stack, env)
	if err != nil {
		return err
	}
	cs, err := deploy.Prepare(ctx, deploy.PrepareOptions{Target: t, StackInputs: in, ChangeSet: deploy.ChangeSetOptions{Name: changeSet}, NoExecute: true})
	if err != nil {
		return err
	}
	if cs.HasNoChanges() {
		return fmt.Errorf("change set %s has no changes", cs.ARN())
	}
	return nil
}

func direct(ctx context.Context, io *iohelper.Helper, t deploy.Target, stack *cloudassembly.Stack, env cloudassembly.Environment) error {
	in, err := stackInputs(ctx, io, t, stack, env)
	if err != nil {
		return err
	}
	res, err := deploy.Direct(ctx, deploy.DirectOptions{Target: t, StackInputs: in})
	if err != nil {
		return err
	}
	result := "deployed"
	switch r := res.(type) {
	case *deploy.Deployed:
		if r.NoOp {
			result = "no-op"
		}
	case *deploy.NeedsRollbackFirst:
		result = "needs-rollback-first"
	default:
		return fmt.Errorf("unexpected result %#v", res)
	}
	b, err := json.Marshal(map[string]string{"result": result})
	if err != nil {
		return err
	}
	fmt.Println(string(b))
	return nil
}

func skip(ctx context.Context, io *iohelper.Helper, t deploy.Target, stack *cloudassembly.Stack, env cloudassembly.Environment) error {
	template, err := cfntemplate.ReadTemplateFile(stack.TemplatePath())
	if err != nil {
		return err
	}
	params, err := deploy.StackParameters{}.Resolve(deploy.NewTemplateParameters(template), stack.StackName, nil, t.Deployed.Parameters())
	if err != nil {
		return err
	}
	arns, err := deploy.NotificationARNs(nil, false, stack.NotificationARNs)
	if err != nil {
		return err
	}
	d, err := deploy.CanSkip(ctx, deploy.PrepareOptions{Target: t, StackInputs: deploy.StackInputs{Parameters: params.API, Tags: deploy.StackTags(nil, stack.Tags), NotificationARNs: arns}}, template, params, deploy.SkipOptions{Environment: env})
	if err != nil {
		return err
	}
	b, err := json.Marshal(map[string]bool{"skip": d != nil})
	if err != nil {
		return err
	}
	fmt.Println(string(b))
	return nil
}

// destroyApp destroys every stack of the assembly in dir with Toolkit.Destroy, two at once, so that it fails unless the work graph orders a stack's deletion before that of a stack it depends on.
func destroyApp(ctx context.Context, dir, profile, region string, verbose bool) error {
	host := console.Default()
	if verbose {
		host.Level = iohost.LevelDebug
	}
	tk, err := toolkit.New(toolkit.Options{Host: host, AWS: toolkit.AWSOptions{Profile: profile, Region: region}})
	if err != nil {
		return err
	}
	res, err := tk.Destroy(ctx, toolkit.FromAssemblyDirectory(dir, toolkit.AssemblyDirectoryOptions{}), toolkit.DestroyOptions{Concurrency: 2})
	if err != nil {
		return err
	}
	for _, s := range res.Stacks {
		fmt.Fprintf(os.Stderr, "deploycheck: destroyed %s, existed %t\n", s.StackName, s.StackExisted)
	}
	return nil
}

// recordingHost sends messages and requests to the console, and records the codes of the requests, of the messages that have one, and each stack's CDK_TOOLKIT_I5900 result, by its ARN.
type recordingHost struct {
	iohost.Host

	mu       sync.Mutex
	requests []string
	codes    []string
	noOp     map[string]bool
}

func (h *recordingHost) Notify(ctx context.Context, msg iohost.Message) error {
	h.mu.Lock()
	if msg.Code != "" {
		h.codes = append(h.codes, msg.Code)
	}
	if r, ok := iohost.ToolkitI5900.Data(msg); ok {
		h.noOp[r.StackARN] = r.NoOp
	}
	h.mu.Unlock()
	return h.Host.Notify(ctx, msg)
}

func (h *recordingHost) Request(ctx context.Context, req iohost.Request) (any, error) {
	h.mu.Lock()
	h.requests = append(h.requests, req.Code)
	h.codes = append(h.codes, req.Code)
	h.mu.Unlock()
	return h.Host.Request(ctx, req)
}

// appToolkit returns a toolkit whose host records what it is sent, and writes every message to standard error.
func appToolkit(profile, region string, verbose bool) (*toolkit.Toolkit, *recordingHost, error) {
	return appToolkitOn(profile, region, verbose, func(r *recordingHost) iohost.Host { return r })
}

// appToolkitOn returns appToolkit's toolkit, its host the one wrap makes of the recording host.
func appToolkitOn(profile, region string, verbose bool, wrap func(*recordingHost) iohost.Host) (*toolkit.Toolkit, *recordingHost, error) {
	c := console.Default()
	// The actions' results, such as CDK_TOOLKIT_I5900, would otherwise go to standard output ahead of the JSON the caller parses.
	c.Stdout = os.Stderr
	if verbose {
		c.Level = iohost.LevelDebug
	}
	host := &recordingHost{Host: c, noOp: map[string]bool{}}
	tk, err := toolkit.New(toolkit.Options{Host: wrap(host), AWS: toolkit.AWSOptions{Profile: profile, Region: region}})
	return tk, host, err
}

// errorText returns err's Code, or its text when it has none, or "" for none.
func errorText(err error) string {
	if err == nil {
		return ""
	}
	if ce, ok := errors.AsType[*cdkerr.Error](err); ok && ce.Code != "" {
		return ce.Code
	}
	return err.Error()
}

// printJSON prints v as JSON, then returns err, so that a command prints what came of it however it ends.
func printJSON(v any, err error) error {
	b, merr := json.Marshal(v)
	if merr != nil {
		return errors.Join(err, merr)
	}
	fmt.Println(string(b))
	return err
}

// deployApp deploys every stack of the assembly in dir with Toolkit.Deploy, and prints what came of it (K.3-D13).
func deployApp(ctx context.Context, dir, profile, region string, verbose bool, opts toolkit.DeployOptions) error {
	tk, host, err := appToolkit(profile, region, verbose)
	if err != nil {
		return err
	}
	res, err := tk.Deploy(ctx, toolkit.FromAssemblyDirectory(dir, toolkit.AssemblyDirectoryOptions{}), opts)
	type stack struct {
		Name    string            `json:"name"`
		NoOp    bool              `json:"noOp"`
		Outputs map[string]string `json:"outputs"`
	}
	out := struct {
		Stacks   []stack  `json:"stacks"`
		Requests []string `json:"requests"`
		Codes    []string `json:"codes"`
		Error    string   `json:"error"`
	}{Stacks: []stack{}, Requests: host.requests, Codes: host.codes, Error: errorText(err)}
	if res != nil {
		for _, s := range res.Stacks {
			out.Stacks = append(out.Stacks, stack{Name: s.StackName, NoOp: host.noOp[s.StackARN], Outputs: s.Outputs})
		}
	}
	return printJSON(out, err)
}

// rollbackApp rolls back every stack of the assembly in dir with Toolkit.Rollback, and prints what came of it (K.3-D13).
func rollbackApp(ctx context.Context, dir, profile, region string, verbose bool, opts toolkit.RollbackOptions) error {
	tk, _, err := appToolkit(profile, region, verbose)
	if err != nil {
		return err
	}
	res, err := tk.Rollback(ctx, toolkit.FromAssemblyDirectory(dir, toolkit.AssemblyDirectoryOptions{}), opts)
	type stack struct {
		Name   string `json:"name"`
		Result string `json:"result"`
	}
	out := struct {
		Stacks []stack `json:"stacks"`
		Error  string  `json:"error"`
	}{Stacks: []stack{}, Error: errorText(err)}
	if res != nil {
		for _, s := range res.Stacks {
			out.Stacks = append(out.Stacks, stack{Name: s.StackName, Result: string(s.Result)})
		}
	}
	return printJSON(out, err)
}

// driftApp checks every stack of the assembly in dir for drift with Toolkit.Drift, and prints what came of it, with the number of drift records CloudFormation returned for each stack, every page of them (K.5-D1, K.5-D11).
func driftApp(ctx context.Context, dir, profile, region string, verbose bool) error {
	tk, host, err := appToolkit(profile, region, verbose)
	if err != nil {
		return err
	}
	res, err := tk.Drift(ctx, toolkit.FromAssemblyDirectory(dir, toolkit.AssemblyDirectoryOptions{}), toolkit.DriftOptions{})
	type stack struct {
		Name      string `json:"name"`
		Drifted   int    `json:"drifted"`
		Unchecked int    `json:"unchecked"`
		Records   int    `json:"records"`
	}
	out := struct {
		Stacks []stack  `json:"stacks"`
		Codes  []string `json:"codes"`
		Error  string   `json:"error"`
	}{Stacks: []stack{}, Codes: host.codes, Error: errorText(err)}
	if res != nil {
		for _, s := range res.Stacks {
			out.Stacks = append(out.Stacks, stack{Name: s.StackName, Drifted: s.NumResourcesWithDrift, Unchecked: s.NumResourcesUnchecked, Records: len(s.ResourceDrifts)})
		}
	}
	return printJSON(out, err)
}

// validateApp validates every stack of the assembly in dir online with Toolkit.Validate, and prints what came of it (M.10-D9).
func validateApp(ctx context.Context, dir, profile, region string, verbose bool) error {
	tk, host, err := appToolkit(profile, region, verbose)
	if err != nil {
		return err
	}
	res, err := tk.Validate(ctx, toolkit.FromAssemblyDirectory(dir, toolkit.AssemblyDirectoryOptions{}), toolkit.ValidateOptions{})
	type violation struct {
		Rule        string `json:"rule"`
		Description string `json:"description"`
		LogicalID   string `json:"logicalId"`
	}
	type report struct {
		Plugin     string      `json:"plugin"`
		Violations []violation `json:"violations"`
	}
	out := struct {
		Conclusion string   `json:"conclusion"`
		Reports    []report `json:"reports"`
		Codes      []string `json:"codes"`
		Error      string   `json:"error"`
	}{Reports: []report{}, Codes: host.codes, Error: errorText(err)}
	if res != nil {
		out.Conclusion = res.Conclusion
		for _, r := range res.PluginReports {
			rep := report{Plugin: r.PluginName, Violations: []violation{}}
			for _, v := range r.Violations {
				for _, c := range v.ViolatingConstructs {
					var id string
					if c.CloudFormationResource != nil {
						id = c.CloudFormationResource.LogicalID
					}
					rep.Violations = append(rep.Violations, violation{Rule: v.RuleName, Description: v.Description, LogicalID: id})
				}
			}
			out.Reports = append(out.Reports, rep)
		}
	}
	return printJSON(out, err)
}

// orphanApp orphans the resources under path from their stack in the assembly in dir with Toolkit.Orphan, and prints what came of it (M.5-D10).
func orphanApp(ctx context.Context, dir, path, profile, region string, verbose bool) error {
	tk, host, err := appToolkit(profile, region, verbose)
	if err != nil {
		return err
	}
	res, err := tk.Orphan(ctx, toolkit.FromAssemblyDirectory(dir, toolkit.AssemblyDirectoryOptions{}), toolkit.OrphanOptions{ConstructPaths: []string{path}})
	out := struct {
		Stack     string                       `json:"stack"`
		Resources []string                     `json:"resources"`
		Mapping   map[string]map[string]string `json:"mapping"`
		Codes     []string                     `json:"codes"`
		Error     string                       `json:"error"`
	}{Resources: []string{}, Mapping: map[string]map[string]string{}, Codes: host.codes, Error: errorText(err)}
	if res != nil {
		out.Stack, out.Mapping = res.StackName, res.ResourceMapping
		for _, r := range res.Resources {
			out.Resources = append(out.Resources, r.LogicalID)
		}
	}
	return printJSON(out, err)
}

// refactorApp moves the resources that moved between the deployed stacks and those of the assembly in dir with Toolkit.Refactor, and prints what came of it.
func refactorApp(ctx context.Context, dir, profile, region string, verbose bool) error {
	tk, host, err := appToolkit(profile, region, verbose)
	if err != nil {
		return err
	}
	res, err := tk.Refactor(ctx, toolkit.FromAssemblyDirectory(dir, toolkit.AssemblyDirectoryOptions{}), toolkit.RefactorOptions{})
	type mapping struct {
		Type        string `json:"type"`
		Source      string `json:"source"`
		Destination string `json:"destination"`
	}
	type environment struct {
		Mappings   []mapping `json:"mappings"`
		Refactored bool      `json:"refactored"`
	}
	out := struct {
		Environments []environment `json:"environments"`
		Requests     []string      `json:"requests"`
		Codes        []string      `json:"codes"`
		Error        string        `json:"error"`
	}{Environments: []environment{}, Requests: host.requests, Codes: host.codes, Error: errorText(err)}
	if res != nil {
		for _, e := range res.Environments {
			env := environment{Mappings: []mapping{}, Refactored: e.Refactored}
			for _, m := range e.Mappings {
				env.Mappings = append(env.Mappings, mapping{m.Type, m.SourcePath, m.DestinationPath})
			}
			out.Environments = append(out.Environments, env)
		}
	}
	return printJSON(out, err)
}

// importApp imports the resources mapping names, as JSON, into the only stack of the assembly in dir with Toolkit.Import, and prints what came of it.
func importApp(ctx context.Context, dir, mapping, profile, region string, verbose bool) error {
	var m map[string]map[string]string
	if err := json.Unmarshal([]byte(mapping), &m); err != nil {
		return fmt.Errorf("-mapping: %w", err)
	}
	tk, host, err := appToolkit(profile, region, verbose)
	if err != nil {
		return err
	}
	res, err := tk.Import(ctx, toolkit.FromAssemblyDirectory(dir, toolkit.AssemblyDirectoryOptions{}), toolkit.ImportOptions{Mapping: m})
	out := struct {
		Stack   string                       `json:"stack"`
		Mapping map[string]map[string]string `json:"mapping"`
		Skipped []string                     `json:"skipped"`
		Codes   []string                     `json:"codes"`
		Error   string                       `json:"error"`
	}{Mapping: map[string]map[string]string{}, Skipped: []string{}, Codes: host.codes, Error: errorText(err)}
	if res != nil {
		out.Stack, out.Mapping = res.StackName, res.Mapping
		out.Skipped = append(out.Skipped, res.Skipped...)
	}
	return printJSON(out, err)
}

// logs finds the log groups of the deployed stack name, of the assembly in dir, adds them to a log monitor that reads from since, tails them for tail, and prints the log groups and the log lines.
func logs(ctx context.Context, dir, name, profile, region string, since int64, tail time.Duration, verbose bool) error {
	c := console.Default()
	c.Stdout = os.Stderr
	if verbose {
		c.Level = iohost.LevelDebug
	}
	host := &logsHost{Host: c}
	io := iohelper.New(host, iohost.ActionDeploy)
	a, err := cloudassembly.Load(dir, cloudassembly.LoadOptions{})
	if err != nil {
		return err
	}
	var stack *cloudassembly.Stack
	for _, s := range a.Stacks() {
		if s.StackName == name {
			stack = s
		}
	}
	if stack == nil {
		return fmt.Errorf("no stack %s in %s", name, dir)
	}
	p, err := awsauth.NewProvider(ctx, io, awsauth.Options{Profile: profile, Region: region})
	if err != nil {
		return err
	}
	start := time.Now()
	if since != 0 {
		start = time.UnixMilli(since)
	}
	m := logsmonitor.New(io, start)
	if err := m.AddStack(ctx, awsauth.NewAccess(p, io, bootstrap.NewRegistry("CDKToolkit", io)), stack); err != nil {
		return err
	}
	if err := m.Start(ctx); err != nil {
		return err
	}
	time.Sleep(tail)
	err = m.Stop(ctx)
	host.mu.Lock()
	defer host.mu.Unlock()
	return printJSON(struct {
		Groups []string `json:"groups"`
		Lines  []string `json:"lines"`
		Codes  []string `json:"codes"`
	}{host.groups, host.lines, host.codes}, err)
}

// logsHost records the codes of the messages it passes on, the log groups of CDK_TOOLKIT_I5032, and the texts of CDK_TOOLKIT_I5033.
type logsHost struct {
	iohost.Host

	mu     sync.Mutex
	groups []string
	lines  []string
	codes  []string
}

func (h *logsHost) Notify(ctx context.Context, msg iohost.Message) error {
	h.mu.Lock()
	if msg.Code != "" {
		h.codes = append(h.codes, msg.Code)
	}
	if e, ok := iohost.ToolkitI5032.Data(msg); ok {
		h.groups = e.LogGroupNames
	}
	if _, ok := iohost.ToolkitI5033.Data(msg); ok {
		h.lines = append(h.lines, msg.Text)
	}
	h.mu.Unlock()
	return h.Host.Notify(ctx, msg)
}

// bucket prints whether the S3 bucket name exists in the default environment, or, when remove is set, deletes it, empty (M.5-D10).
func bucket(ctx context.Context, remove bool, name, profile, region string) error {
	io := iohelper.New(console.Default(), iohost.ActionOrphan)
	p, err := awsauth.NewProvider(ctx, io, awsauth.Options{Profile: profile, Region: region})
	if err != nil {
		return err
	}
	env, err := p.ResolveEnvironment(ctx, cloudassembly.Environment{Name: "aws://unknown-account/unknown-region", Account: "unknown-account", Region: "unknown-region"})
	if err != nil {
		return err
	}
	cfg, _, err := p.ForEnvironment(ctx, env, awsauth.ForWriting, nil)
	if err != nil {
		return err
	}
	client := s3.NewFromConfig(cfg)
	if remove {
		_, err := client.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: aws.String(name)})
		return err
	}
	_, err = client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(name)})
	if apiErr, ok := errors.AsType[smithy.APIError](err); ok && apiErr.ErrorCode() == "NotFound" {
		return printJSON(map[string]bool{"exists": false}, nil)
	}
	return printJSON(map[string]bool{"exists": err == nil}, err)
}

// driftTamper changes SSM parameters outside CloudFormation, in the default environment: it overwrites the value of the parameter named modify, and deletes the parameter named remove (K.5-D11).
func driftTamper(ctx context.Context, modify, remove, profile, region string) error {
	io := iohelper.New(console.Default(), iohost.ActionDrift)
	p, err := awsauth.NewProvider(ctx, io, awsauth.Options{Profile: profile, Region: region})
	if err != nil {
		return err
	}
	env, err := p.ResolveEnvironment(ctx, cloudassembly.Environment{Name: "aws://unknown-account/unknown-region", Account: "unknown-account", Region: "unknown-region"})
	if err != nil {
		return err
	}
	cfg, _, err := p.ForEnvironment(ctx, env, awsauth.ForWriting, nil)
	if err != nil {
		return err
	}
	client := ssm.NewFromConfig(cfg)
	if _, err := client.PutParameter(ctx, &ssm.PutParameterInput{Name: aws.String(modify), Value: aws.String("changed outside CloudFormation"), Overwrite: aws.Bool(true)}); err != nil {
		return err
	}
	_, err = client.DeleteParameter(ctx, &ssm.DeleteParameterInput{Name: aws.String(remove)})
	return err
}

// deleteParameter deletes the SSM parameter name in the default environment, if it exists.
func deleteParameter(ctx context.Context, name, profile, region string) error {
	io := iohelper.New(console.Default(), iohost.ActionDeploy)
	p, err := awsauth.NewProvider(ctx, io, awsauth.Options{Profile: profile, Region: region})
	if err != nil {
		return err
	}
	env, err := p.ResolveEnvironment(ctx, cloudassembly.Environment{Name: "aws://unknown-account/unknown-region", Account: "unknown-account", Region: "unknown-region"})
	if err != nil {
		return err
	}
	cfg, _, err := p.ForEnvironment(ctx, env, awsauth.ForWriting, nil)
	if err != nil {
		return err
	}
	_, err = ssm.NewFromConfig(cfg).DeleteParameter(ctx, &ssm.DeleteParameterInput{Name: aws.String(name)})
	if apiErr, ok := errors.AsType[smithy.APIError](err); ok && apiErr.ErrorCode() == "ParameterNotFound" {
		return nil
	}
	return err
}

// invoke invokes the Lambda function whose logical ID is logicalID in the deployed stack named stack, in the default environment, and prints what it returned.
func invoke(ctx context.Context, stack, logicalID, profile, region string) error {
	io := iohelper.New(console.Default(), iohost.ActionDeploy)
	p, err := awsauth.NewProvider(ctx, io, awsauth.Options{Profile: profile, Region: region})
	if err != nil {
		return err
	}
	env, err := p.ResolveEnvironment(ctx, cloudassembly.Environment{Name: "aws://unknown-account/unknown-region", Account: "unknown-account", Region: "unknown-region"})
	if err != nil {
		return err
	}
	cfg, _, err := p.ForEnvironment(ctx, env, awsauth.ForWriting, nil)
	if err != nil {
		return err
	}
	r, err := cloudformation.NewFromConfig(cfg).DescribeStackResource(ctx, &cloudformation.DescribeStackResourceInput{StackName: aws.String(stack), LogicalResourceId: aws.String(logicalID)})
	if err != nil {
		return err
	}
	if r.StackResourceDetail == nil {
		return fmt.Errorf("stack %s has no resource %s", stack, logicalID)
	}
	out, err := lambda.NewFromConfig(cfg).Invoke(ctx, &lambda.InvokeInput{FunctionName: r.StackResourceDetail.PhysicalResourceId})
	if err != nil {
		return err
	}
	if out.FunctionError != nil {
		return fmt.Errorf("function %s failed: %s: %s", logicalID, aws.ToString(out.FunctionError), out.Payload)
	}
	var payload any
	if err := json.Unmarshal(out.Payload, &payload); err != nil {
		return fmt.Errorf("function %s returned %q: %w", logicalID, out.Payload, err)
	}
	return printJSON(struct {
		Payload any `json:"payload"`
	}{payload}, nil)
}

// toolkitStack prints the status of the bootstrap stack named name in the default environment, and its BootstrapVersion output, without changing it.
func toolkitStack(ctx context.Context, name, profile, region string) error {
	io := iohelper.New(console.Default(), iohost.ActionDeploy)
	p, err := awsauth.NewProvider(ctx, io, awsauth.Options{Profile: profile, Region: region})
	if err != nil {
		return err
	}
	env, err := p.ResolveEnvironment(ctx, cloudassembly.Environment{Name: "aws://unknown-account/unknown-region", Account: "unknown-account", Region: "unknown-region"})
	if err != nil {
		return err
	}
	cfg, _, err := p.ForEnvironment(ctx, env, awsauth.ForReading, nil)
	if err != nil {
		return err
	}
	s, err := cfnstack.Lookup(ctx, cloudformation.NewFromConfig(cfg), name, false)
	if err != nil {
		return err
	}
	return printJSON(map[string]string{"status": s.Status().Name, "version": s.Outputs()["BootstrapVersion"]}, nil)
}

// status prints s's status and the logical IDs of the resources of the template GetTemplate returns for it, which it asks for a REVIEW_IN_PROGRESS stack too, unlike [cfnstack.Stack.Template].
func status(ctx context.Context, cfn *cloudformation.Client, s *cfnstack.Stack) error {
	out := struct {
		Status    string   `json:"status"`
		Resources []string `json:"resources"`
	}{Status: s.Status().Name, Resources: []string{}}
	if !s.Exists() {
		return printJSON(out, nil)
	}
	got, err := cfn.GetTemplate(ctx, &cloudformation.GetTemplateInput{StackName: aws.String(s.Name()), TemplateStage: types.TemplateStageOriginal})
	if err != nil {
		return err
	}
	template := &cfntemplate.Object{}
	if body := aws.ToString(got.TemplateBody); body != "" {
		v, err := cfntemplate.ParseYAML([]byte(body))
		if err != nil {
			return fmt.Errorf("reading the template of stack %s: %w", s.Name(), err)
		}
		if v, ok := v.(*cfntemplate.Object); ok {
			template = v
		}
	}
	if r, ok := template.Get("Resources"); ok {
		if r, ok := r.(*cfntemplate.Object); ok {
			out.Resources = r.Keys()
		}
	}
	return printJSON(out, nil)
}

// watchHost records what recordingHost does, the error messages, and each stack's CDK_TOOLKIT_I5900 result in order, and signals each deployment finished: each stack's CDK_TOOLKIT_I5001, and each error message, which a deployment that fails before its stack's span sends alone.
// A stack that fails sends both, so it counts twice, and watch-app stops early; the errors it prints say why.
type watchHost struct {
	*recordingHost

	mu       sync.Mutex
	stacks   []watchStack
	errors   []string
	finished chan struct{}
}

type watchStack struct {
	Name string `json:"name"`
	NoOp bool   `json:"noOp"`
}

func (h *watchHost) Notify(ctx context.Context, msg iohost.Message) error {
	h.mu.Lock()
	if r, ok := iohost.ToolkitI5900.Data(msg); ok {
		// The ARN is arn:<partition>:cloudformation:<region>:<account>:stack/<name>/<id>.
		parts := strings.Split(r.StackARN, "/")
		name := r.StackARN
		if len(parts) == 3 {
			name = parts[1]
		}
		h.stacks = append(h.stacks, watchStack{Name: name, NoOp: r.NoOp})
	}
	finished := msg.Code == iohost.ToolkitI5001.ID || (msg.Level == iohost.LevelError && msg.Code == "")
	if msg.Level == iohost.LevelError {
		h.errors = append(h.errors, msg.Text)
	}
	h.mu.Unlock()
	err := h.recordingHost.Notify(ctx, msg)
	if finished {
		// Only the first two matter; one nobody waits for is dropped, so that it can't hold the watch.
		select {
		case h.finished <- struct{}{}:
		default:
		}
	}
	return err
}

// watchApp watches dir with Toolkit.WatchDeploy, makes one change to the app once the first deployment has finished, and stops once the deployment it starts has finished.
func watchApp(ctx context.Context, dir, next, profile, region string, each time.Duration, verbose bool) error {
	var host *watchHost
	tk, rec, err := appToolkitOn(profile, region, verbose, func(r *recordingHost) iohost.Host {
		host = &watchHost{recordingHost: r, finished: make(chan struct{}, 16)}
		return host
	})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- tk.WatchDeploy(ctx, toolkit.FromAssemblyDirectory(filepath.Join(dir, "assembly"), toolkit.AssemblyDirectoryOptions{}), toolkit.WatchDeployOptions{WatchFileOptions: toolkit.WatchFileOptions{WatchDir: dir}})
	}()
	deployments := 0
	wait := func() error {
		select {
		case <-host.finished:
			deployments++
			return nil
		case err := <-done:
			return fmt.Errorf("the watch ended: %w", err)
		case <-time.After(each):
			return fmt.Errorf("no deployment finished within %s", each)
		}
	}
	err = wait()
	if err == nil {
		err = changeApp(dir, next)
	}
	if err == nil {
		err = wait()
	}
	cancel()
	if werr := <-done; err == nil && !errors.Is(werr, context.Canceled) {
		err = fmt.Errorf("the watch returned %v, want the cancellation", werr)
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	out := struct {
		Deployments int          `json:"deployments"`
		Stacks      []watchStack `json:"stacks"`
		Errors      []string     `json:"errors"`
		Codes       []string     `json:"codes"`
		Error       string       `json:"error"`
	}{Deployments: deployments, Stacks: append([]watchStack{}, host.stacks...), Errors: append([]string{}, host.errors...), Codes: rec.codes, Error: errorText(err)}
	return printJSON(out, err)
}

// changeApp copies each template in next over the one of the same name in dir's assembly, as a synthesis of the changed app would write it, then writes dir's app.txt, as the edit that changed the app.
func changeApp(dir, next string) error {
	templates, err := filepath.Glob(filepath.Join(next, "*.template.json"))
	if err != nil {
		return err
	}
	for _, t := range templates {
		b, err := os.ReadFile(t)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "assembly", filepath.Base(t)), b, 0o644); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(dir, "app.txt"), []byte(time.Now().String()), 0o644)
}
