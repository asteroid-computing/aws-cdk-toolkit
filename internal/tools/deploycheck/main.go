// Command deploycheck runs the toolkit's deployment steps against a real AWS account, one step per invocation, so that `./walle compare deploy` can interleave them with the CDK CLI's (G.1-D11, G.2-D6, G.6-D6, G.7-D8).
//
// Run it from the repository root, with credentials for the account to deploy to:
//
//	go run ./internal/tools/deploycheck [-profile name] [-region name] [-no-rollback] [-force] [-orphan ids] [-v] <command> <assembly dir> [stack] [change set]
//
// The commands are:
//
//   - prepare: create the named change set for the stack, and leave it for someone else to execute;
//   - execute: execute the named change set, which someone else created, and wait for the deployment;
//   - direct: deploy the stack directly, without a change set, and print what came of it as JSON: {"result": "deployed"}, "no-op" or "needs-rollback-first";
//   - rollback: roll the stack back, with -force skipping the resources that fail a continued rollback, or -orphan the comma-separated logical IDs given, and print what came of it as JSON: {"result": "rolled-back"} or "not-rollbackable";
//   - skip: print whether a deployment of the stack would be skipped, as JSON: {"skip": true} or false;
//   - delete-change-set: delete the named change set, leaving the stack, as a REVIEW_IN_PROGRESS stack whose last change set goes is left;
//   - status: print the stack's status and the logical IDs of its template's resources, as JSON;
//   - destroy: delete the stack, if it exists, and wait for it to go, with deploy.Destroy (G.8);
//   - destroy-app: destroy every stack of the assembly with Toolkit.Destroy, two at once, which takes no stack (G.8-D7).
//
// The stack's template must be small enough to send inline, since nothing is published.
package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/deploy"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/diagnose"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost/console"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkit"
)

const usage = "usage: deploycheck [-profile name] [-region name] [-no-rollback] [-v] <prepare|execute|direct|rollback|skip|delete-change-set|status|destroy|destroy-app> <assembly dir> [stack] [change set]"

func main() {
	profile := flag.String("profile", "", "AWS profile to use")
	region := flag.String("region", "", "AWS region to use instead of the profile's")
	noRollback := flag.Bool("no-rollback", false, "deploy with rollback disabled")
	force := flag.Bool("force", false, "rollback: skip the resources that fail a continued rollback")
	orphan := flag.String("orphan", "", "rollback: the comma-separated logical IDs of resources a continued rollback skips")
	verbose := flag.Bool("v", false, "show debug messages")
	flag.Parse()
	args := flag.Args()
	if len(args) == 2 && args[0] == "destroy-app" {
		if err := destroyApp(context.Background(), args[1], *profile, *region, *verbose); err != nil {
			fmt.Fprintln(os.Stderr, "deploycheck:", err)
			os.Exit(1)
		}
		return
	}
	if len(args) < 3 || (args[0] == "prepare" || args[0] == "execute" || args[0] == "delete-change-set") != (len(args) == 4) {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	var orphans []string
	if *orphan != "" {
		orphans = strings.Split(*orphan, ",")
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
		cs, err := deploy.DescribeExisting(ctx, target, args[3])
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
		return skip(ctx, io, target, stack)
	case "delete-change-set":
		id, err := deployed.StackID()
		if err != nil {
			return err
		}
		if _, err := cfn.DeleteChangeSet(ctx, &cloudformation.DeleteChangeSetInput{StackName: aws.String(id), ChangeSetName: aws.String(args[3])}); err != nil {
			return err
		}
		return diagnose.NewDescriber(cfn, io, id, args[3]).WaitForGone(ctx)
	case "status":
		return status(ctx, deployed)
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

func skip(ctx context.Context, io *iohelper.Helper, t deploy.Target, stack *cloudassembly.Stack) error {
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
	d, err := deploy.CanSkip(ctx, deploy.PrepareOptions{Target: t, StackInputs: deploy.StackInputs{Parameters: params.API, Tags: deploy.StackTags(nil, stack.Tags), NotificationARNs: arns}}, template, params)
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

func status(ctx context.Context, s *cfnstack.Stack) error {
	template, err := s.Template(ctx)
	if err != nil {
		return err
	}
	out := struct {
		Status    string   `json:"status"`
		Resources []string `json:"resources"`
	}{Status: s.Status().Name, Resources: []string{}}
	if r, ok := template.Get("Resources"); ok {
		if r, ok := r.(*cfntemplate.Object); ok {
			out.Resources = r.Keys()
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return err
	}
	fmt.Println(string(b))
	return nil
}
