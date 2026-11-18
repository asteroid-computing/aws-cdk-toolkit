// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package bootstrap

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"uuid"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/deploy"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/diagnose"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/stackevents"
)

// IAM is the part of the IAM API the package uses, to create the example permissions boundary.
type IAM interface {
	GetPolicy(ctx context.Context, in *iam.GetPolicyInput, opts ...func(*iam.Options)) (*iam.GetPolicyOutput, error)
	CreatePolicy(ctx context.Context, in *iam.CreatePolicyInput, opts ...func(*iam.Options)) (*iam.CreatePolicyOutput, error)
}

// Parameters are what a bootstrap deployment sets in the bootstrap template: upstream's BootstrappingParameters.
// A nil list means the deployed stack's value; an empty one means none.
type Parameters struct {
	BucketName string
	KMSKeyID   string

	// CreateCustomerMasterKey, when set, creates a customer managed key for the bucket, or uses the AWS managed key; nil means the deployed stack's choice, or the AWS managed key for a new stack.
	CreateCustomerMasterKey *bool

	TrustedAccounts                 []string
	TrustedAccountsForLookup        []string
	UntrustedAccounts               []string
	CloudFormationExecutionPolicies []string
	Qualifier                       string

	// NoPublicAccessBlockConfiguration turns off the bucket's public access block, which is on unless this is set.
	NoPublicAccessBlockConfiguration bool

	ExamplePermissionsBoundary bool
	CustomPermissionsBoundary  string

	// ApplyPermissionsBoundaryToAllRoles, when set, applies the permissions boundary to every bootstrap role, not only the CloudFormation execution role, or to that one alone; nil means the deployed stack's choice, or the template's default, off.
	// Setting it, either way, needs a template that declares the parameter.
	ApplyPermissionsBoundaryToAllRoles *bool
}

// parameterAllRoles is the bootstrap template's parameter for [Parameters.ApplyPermissionsBoundaryToAllRoles], which templates before version 33 don't declare.
const parameterAllRoles = "ApplyPermissionsBoundaryToAllRoles"

// DeployOptions are the options for [Deploy].
type DeployOptions struct {
	// CFN and IAM are the clients of the environment, with the credentials to deploy in it.
	CFN deploy.CloudFormation
	IAM IAM

	IO *iohelper.Helper

	// Environment is the environment to bootstrap, resolved, and Partition the partition of its credentials.
	Environment cloudassembly.Environment
	Partition   string

	// ToolkitStackName is the bootstrap stack's name; empty means [DefaultToolkitStackName].
	ToolkitStackName string

	// Template is the bootstrap template.
	Template *cfntemplate.Object

	Parameters Parameters

	// ReplaceExisting drops the deployed values of the template's parameters that Parameters doesn't set, so that they take the template's defaults: upstream's BootstrapStackParameters.exactly.
	ReplaceExisting bool

	// NoExecute leaves the change set for someone else to execute.
	NoExecute bool

	Tags []types.Tag

	// TerminationProtection, when set, turns the stack's termination protection on or off; nil keeps the deployed stack's, or off for a new stack.
	TerminationProtection *bool

	// Force deploys over a stack of another variant or a higher version.
	Force bool

	Express bool
}

// Result is the outcome of [Deploy].
type Result struct {
	// NoOp says nothing changed.
	NoOp bool

	// StabilizingResources are the resources that express mode reported complete while they were still settling.
	StabilizingResources []stackevents.StabilizingResource
}

// The magic values of the bootstrap template's parameters.
const (
	// useAWSManagedKey makes the template use the AWS managed key for the bucket, rather than create one.
	useAWSManagedKey = "AWS_MANAGED_KEY"

	// createNewKey makes the template create a customer managed key for the bucket.
	createNewKey = ""

	// examplePermissionsBoundary names the example permissions boundary among custom ones.
	examplePermissionsBoundary = "CDK_BOOTSTRAP_PERMISSIONS_BOUNDARY"

	// defaultQualifier is the bootstrap template's default qualifier.
	defaultQualifier = "hnb659fds"
)

// Deploy bootstraps an environment: it merges the parameters with the deployed bootstrap stack's, validates them, and deploys the template through a change set, as upstream's modernBootstrap and BootstrapStack.update do (E.2-D2).
//
// The validation fails with a [cdkerr.KindToolkit] error whose Code is upstream's: "ConflictingKmsKeyOptions", "AccountBothTrustedAndUntrusted", "MissingExecutionPoliciesForTrust", "PermissionsBoundaryAllRolesNotSupported", "InvalidPermissionBoundaryName", "PermissionBoundaryRetrievalFailed" or "PermissionBoundaryCreateFailed".
// Unless forced, a deployed stack of another variant, or of a higher version, is left alone with a warning, and the result is a no-op, as upstream's is.
//
// The example permissions boundary, cdk-<qualifier>-permissions-boundary, is created when missing as the bootstrap template defines it: its DenyAccessIfRequiredPermBoundaryIsNotBeingApplied statement denies creating roles and users without the boundary, where upstream's code creates one that allows it, and so denies nothing (E.2-D3).
// A boundary that exists is used as it is.
//
// [Parameters.ApplyPermissionsBoundaryToAllRoles], when set, needs a template that declares the parameter; one that doesn't is refused before any IAM call, where upstream refuses it after creating the example boundary (#39).
// Turned on with no boundary in effect, neither given nor deployed, it is warned of as having no effect; upstream warns whenever no boundary is given, though a deployed one is kept unless the parameters are replaced (#39, as E.2-D2 is amended).
func Deploy(ctx context.Context, o DeployOptions) (Result, error) {
	name := o.ToolkitStackName
	if name == "" {
		name = DefaultToolkitStackName
	}
	p := o.Parameters
	io := o.IO

	info, err := NewRegistry(name, io).environment(o.Environment, o.CFN, nil).Toolkit(ctx)
	if err != nil {
		return Result{}, err
	}
	current := map[string]string{}
	var currentTP *bool
	if stack, err := info.Stack(); err == nil {
		current = stack.Parameters()
		currentTP = stack.TerminationProtection()
	}

	if p.CreateCustomerMasterKey != nil && p.KMSKeyID != "" {
		return Result{}, toolkitError("ConflictingKmsKeyOptions", "You cannot pass '--bootstrap-kms-key-id' and '--bootstrap-customer-key' together. Specify one or the other")
	}

	// Parameters left unset keep the deployed values, so validation looks at the two combined.
	var allTrusted []string
	for _, a := range slices.Concat(p.TrustedAccounts, p.TrustedAccountsForLookup) {
		if !slices.Contains(allTrusted, a) {
			allTrusted = append(allTrusted, a)
		}
	}
	var invalid []string
	for _, a := range allTrusted {
		if slices.Contains(p.UntrustedAccounts, a) {
			invalid = append(invalid, a)
		}
	}
	if len(invalid) > 0 {
		return Result{}, toolkitError("AccountBothTrustedAndUntrusted", "Accounts cannot be both trusted and untrusted. Found: "+strings.Join(invalid, ","))
	}
	removeUntrusted := func(accounts []string) []string {
		return slices.DeleteFunc(slices.Clone(accounts), func(a string) bool { return slices.Contains(p.UntrustedAccounts, a) })
	}

	trusted := removeUntrusted(orCurrent(p.TrustedAccounts, current["TrustedAccounts"]))
	if err := io.Infof(ctx, "Trusted accounts for deployment: %s", listOrNone(trusted)); err != nil {
		return Result{}, err
	}
	trustedForLookup := removeUntrusted(orCurrent(p.TrustedAccountsForLookup, current["TrustedAccountsForLookup"]))
	if err := io.Infof(ctx, "Trusted accounts for lookup: %s", listOrNone(trustedForLookup)); err != nil {
		return Result{}, err
	}

	policies := orCurrent(p.CloudFormationExecutionPolicies, current["CloudFormationExecutionPolicies"])
	switch {
	case len(trusted) == 0 && len(policies) == 0:
		// Trusting only itself, an account may default to AdministratorAccess, which the template infers rather than takes as a parameter: a later bootstrap that adds trust must then name its policies.
		if err := io.Warnf(ctx, "Using default execution policy of 'arn:%s:iam::aws:policy/AdministratorAccess'. Pass '--cloudformation-execution-policies' to customize.", o.Partition); err != nil {
			return Result{}, err
		}
	case len(policies) == 0:
		return Result{}, toolkitError("MissingExecutionPoliciesForTrust", fmt.Sprintf("Please pass '--cloudformation-execution-policies' when using '--trust' to specify deployment permissions. Try a managed policy of the form 'arn:%s:iam::aws:policy/<PolicyName>'.", o.Partition))
	default:
		if err := io.Infof(ctx, "Execution policies: %s", strings.Join(policies, ", ")); err != nil {
			return Result{}, err
		}
	}

	params := map[string]string{
		"TrustedAccounts":                 strings.Join(trusted, ","),
		"TrustedAccountsForLookup":        strings.Join(trustedForLookup, ","),
		"CloudFormationExecutionPolicies": strings.Join(policies, ","),
		"PublicAccessBlockConfiguration":  fmt.Sprint(!p.NoPublicAccessBlockConfiguration),
	}
	if p.BucketName != "" {
		params["FileAssetsBucketName"] = p.BucketName
	}
	if p.Qualifier != "" {
		params["Qualifier"] = p.Qualifier
	}
	_, hasKey := current["FileAssetsBucketKmsKeyId"]
	switch {
	case p.KMSKeyID != "":
		params["FileAssetsBucketKmsKeyId"] = p.KMSKeyID
	case p.CreateCustomerMasterKey != nil && *p.CreateCustomerMasterKey:
		params["FileAssetsBucketKmsKeyId"] = createNewKey
	case p.CreateCustomerMasterKey != nil || !hasKey:
		params["FileAssetsBucketKmsKeyId"] = useAWSManagedKey
	}

	// A template that can't take the parameter is refused before the example boundary is created, so that nothing changes; upstream creates the boundary first.
	if p.ApplyPermissionsBoundaryToAllRoles != nil {
		if !deploy.NewTemplateParameters(o.Template).Declares(parameterAllRoles) {
			return Result{}, toolkitError("PermissionsBoundaryAllRolesNotSupported", "The selected bootstrap template does not accept the ApplyPermissionsBoundaryToAllRoles parameter")
		}
		params[parameterAllRoles] = strconv.FormatBool(*p.ApplyPermissionsBoundaryToAllRoles)
	}

	currentBoundary := current["InputPermissionsBoundary"]
	input := p.CustomPermissionsBoundary
	if p.ExamplePermissionsBoundary {
		input = examplePermissionsBoundary
	}
	var boundary string
	if input != "" {
		if boundary, err = policyName(ctx, o, input); err != nil {
			return Result{}, err
		}
		params["InputPermissionsBoundary"] = boundary
	}
	// Without a boundary given, the deployed one is removed only when the other parameters take the template's defaults; otherwise it keeps its previous value, where upstream warns that it is removed either way.
	if currentBoundary != boundary && (boundary != "" || o.ReplaceExisting) {
		var err error
		switch {
		case currentBoundary == "":
			err = io.Warnf(ctx, "Adding new permissions boundary %s", boundary)
		case boundary == "":
			err = io.Warnf(ctx, "Removing existing permissions boundary %s", currentBoundary)
		default:
			err = io.Warnf(ctx, "Changing permissions boundary from %s to %s", currentBoundary, boundary)
		}
		if err != nil {
			return Result{}, err
		}
	}
	// The option has no effect only when no boundary is in effect: none given, and none deployed, or the deployed one dropped with the other parameters; upstream warns whenever none is given.
	if all := p.ApplyPermissionsBoundaryToAllRoles; all != nil && *all && boundary == "" && (currentBoundary == "" || o.ReplaceExisting) {
		if err := io.Warnf(ctx, "--apply-permissions-boundary-to-all-roles has no effect without --custom-permissions-boundary or --example-permissions-boundary"); err != nil {
			return Result{}, err
		}
	}

	tp := false
	switch {
	case o.TerminationProtection != nil:
		tp = *o.TerminationProtection
	case currentTP != nil:
		tp = *currentTP
	}
	return update(ctx, o, name, info, params, tp)
}

// update deploys the template with params, unless the deployed stack is of another variant or a higher version: upstream's BootstrapStack.update.
func update(ctx context.Context, o DeployOptions, name string, info *ToolkitInfo, params map[string]string, terminationProtection bool) (Result, error) {
	io := o.IO
	if info.Found() && !o.Force {
		currentVariant, err := info.Variant()
		if err != nil {
			return Result{}, err
		}
		if newVariant := TemplateVariant(o.Template); currentVariant != newVariant {
			return Result{NoOp: true}, io.Warnf(ctx, "Bootstrap stack already exists, containing '%s'. Not overwriting it with a template containing '%s' (use --force if you intend to overwrite)", currentVariant, newVariant)
		}
		newVersion := TemplateVersion(o.Template)
		// A version that isn't a number is NaN upstream, which no version is below.
		if currentVersion, ok, err := info.version(); err != nil {
			return Result{}, err
		} else if ok && newVersion < currentVersion {
			if err := io.Warnf(ctx, "Bootstrap stack already at version %d. Not downgrading it to version %d (use --force if you intend to downgrade)", currentVersion, newVersion); err != nil {
				return Result{}, err
			}
			if newVersion == 0 {
				// The account has a modern bootstrap stack, and the template is a legacy one: probably the feature flag was forgotten.
				if err := io.Warnf(ctx, "(Did you set the '@aws-cdk/core:newStyleStackSynthesis' feature flag in cdk.json?)"); err != nil {
					return Result{}, err
				}
			}
			return Result{NoOp: true}, nil
		}
	}

	stack, cleanup, err := writeAssembly(o, name, terminationProtection)
	if err != nil {
		return Result{}, err
	}
	defer cleanup()

	deployed, err := deploy.Lookup(ctx, o.CFN, io, name, 0)
	if err != nil {
		return Result{}, err
	}
	values, err := deploy.StackParameters{ReplaceExisting: o.ReplaceExisting}.Resolve(deploy.NewTemplateParameters(o.Template), name, params, deployed.Parameters())
	if err != nil {
		return Result{}, err
	}

	target := deploy.Target{
		CFN:                   o.CFN,
		IO:                    io,
		Deployed:              deployed,
		Artifact:              stack,
		TerminationProtection: terminationProtection,
		Diagnoser:             diagnose.New(diagnose.Options{CFN: o.CFN, IO: io, TopLevelStackHierarchicalID: name}),
		Express:               o.Express,
	}
	changeSet := deploy.ChangeSetOptions{ImportExistingResources: true}
	if !o.NoExecute {
		// A name of its own, so that bootstrapping several environments at once doesn't collide; a change set left for review keeps the default name, so that bootstrapping again replaces it.
		changeSet.Name = "cdk-bootstrap-change-set-" + uuid.NewV4().String()
	}
	opts := deploy.PrepareOptions{Target: target, StackInputs: deploy.StackInputs{Parameters: values.API, Tags: o.Tags}, ChangeSet: changeSet, NoExecute: o.NoExecute, Force: o.Force}
	// An unchanged bootstrap stack is left alone unless forced, as upstream's is (G.6).
	if d, err := deploy.CanSkip(ctx, opts, o.Template, values, deploy.SkipOptions{Environment: o.Environment}); err != nil {
		return Result{}, err
	} else if d != nil {
		return Result{NoOp: true}, nil
	}
	// Deploying the bootstrap stack can't rely on a bootstrap stack, so a template too large to send inline fails.
	noToolkit := func(context.Context) (cfnstack.ToolkitInfo, error) {
		return nil, toolkitError("BootstrapStackRequired", "Trying to perform an operation that requires a bootstrap stack; you should not see this error, this is a bug in the CDK CLI.")
	}
	if opts.Template, err = cfnstack.BodyParameter(ctx, io, stack, o.Environment, nil, noToolkit, nil); err != nil {
		return Result{}, err
	}
	cs, err := deploy.Prepare(ctx, opts)
	if err != nil {
		return Result{}, err
	}
	if o.NoExecute {
		return Result{NoOp: cs.HasNoChanges()}, nil
	}
	res, err := cs.Execute(ctx)
	if err != nil {
		// A change set left unexecuted, as when the deployment is cancelled before it is executed, is removed, so that nothing is left behind (EG-5); after execution this does nothing.
		if cerr := cs.Cleanup(ctx); cerr != nil {
			return Result{}, errors.Join(err, cerr)
		}
		return Result{}, err
	}
	d, ok := res.(*deploy.Deployed)
	if !ok {
		if err := cs.Cleanup(ctx); err != nil {
			return Result{}, err
		}
		return Result{}, toolkitError("UnexpectedDeployResult", fmt.Sprintf("Unexpected deployStack result. This should not happen: %s. If you are seeing this error, please report it at https://github.com/aws/aws-cdk/issues/new/choose.", describeResult(res)))
	}
	return Result{NoOp: d.NoOp, StabilizingResources: d.StabilizingResources}, nil
}

// describeResult writes a result that isn't a deployment as upstream's JSON.stringify writes it.
func describeResult(r deploy.Result) string {
	switch r := r.(type) {
	case *deploy.NeedsRollbackFirst:
		return fmt.Sprintf(`{"type":"failpaused-need-rollback-first","reason":%q,"status":%q}`, r.Reason, r.Status)
	case *deploy.ReplacementRequiresRollback:
		return `{"type":"replacement-requires-rollback"}`
	}
	return fmt.Sprintf("%#v", r)
}

// writeAssembly writes the template into a temporary cloud assembly, as a stack named name in o's environment, and returns the stack and a function that removes the assembly.
func writeAssembly(o DeployOptions, name string, terminationProtection bool) (*cloudassembly.Stack, func(), error) {
	dir, err := os.MkdirTemp("", "cdk-bootstrap")
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { os.RemoveAll(dir) }
	templateFile := name + ".template.json"
	template, err := cfntemplate.FormatJSON(o.Template, "  ")
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	manifest, err := json.Marshal(map[string]any{
		"version": cloudassembly.SchemaVersion,
		"artifacts": map[string]any{name: map[string]any{
			"type":        "aws:cloudformation:stack",
			"environment": "aws://" + o.Environment.Account + "/" + o.Environment.Region,
			"properties":  map[string]any{"templateFile": templateFile, "terminationProtection": terminationProtection},
		}},
	})
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, templateFile), template, 0o644)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0o644)
	}
	var a *cloudassembly.Assembly
	if err == nil {
		a, err = cloudassembly.Load(dir, cloudassembly.LoadOptions{})
	}
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return a.Stacks()[0], cleanup, nil
}

var policyNamePattern = regexp.MustCompile(`^[\w+/=,.@-]+$`)

// policyName returns the name of the permissions boundary to use, given input, the name of a custom one or [examplePermissionsBoundary]: upstream's getPolicyName.
// A custom name must follow IAM's conventions, which allow a path; the example boundary is created when it doesn't exist.
func policyName(ctx context.Context, o DeployOptions, input string) (string, error) {
	if input != examplePermissionsBoundary {
		if !policyNamePattern.MatchString(input) {
			return "", toolkitError("InvalidPermissionBoundaryName", fmt.Sprintf("The permissions boundary name %s does not match the IAM conventions.", input))
		}
		return input, nil
	}
	// Without a qualifier, the template's default; upstream doesn't take the deployed stack's.
	qualifier := o.Parameters.Qualifier
	if qualifier == "" {
		qualifier = defaultQualifier
	}
	arn, err := exampleBoundary(ctx, o, qualifier)
	if err != nil {
		return "", err
	}
	name := arn[strings.LastIndex(arn, "/")+1:]
	if name == "" {
		return "", toolkitError("PermissionBoundaryRetrievalFailed", "Could not retrieve the example permission boundary!")
	}
	return name, nil
}

// boundaryStatement is a statement of the example permissions boundary, whose members JSON writes in upstream's order.
type boundaryStatement struct {
	Condition map[string]map[string]string `json:",omitzero"`
	Action    []string
	Resource  string
	Effect    string
	Sid       string
}

// exampleBoundary returns the ARN of the example permissions boundary for qualifier, creating it when it doesn't exist: upstream's getExamplePermissionsBoundary, with the template's deny (E.2-D3).
func exampleBoundary(ctx context.Context, o DeployOptions, qualifier string) (string, error) {
	name := "cdk-" + qualifier + "-permissions-boundary"
	arn := "arn:" + o.Partition + ":iam::" + o.Environment.Account + ":policy/" + name
	out, err := o.IAM.GetPolicy(ctx, &iam.GetPolicyInput{PolicyArn: aws.String(arn)})
	if err == nil && out.Policy != nil {
		return arn, nil
	}
	if _, ok := errors.AsType[*iamtypes.NoSuchEntityException](err); err != nil && !ok {
		return "", err
	}

	doc, err := json.Marshal(struct {
		Version   string
		Statement []boundaryStatement
	}{
		Version: "2012-10-17",
		Statement: []boundaryStatement{
			{Action: []string{"*"}, Resource: "*", Effect: "Allow", Sid: "ExplicitAllowAll"},
			{
				// Upstream's code has Allow and StringEquals here, which denies nothing; the template's own copy of the policy has these (E.2-D3).
				Condition: map[string]map[string]string{"StringNotEquals": {"iam:PermissionsBoundary": arn}},
				Action:    []string{"iam:CreateUser", "iam:CreateRole", "iam:PutRolePermissionsBoundary", "iam:PutUserPermissionsBoundary"},
				Resource:  "*",
				Effect:    "Deny",
				Sid:       "DenyAccessIfRequiredPermBoundaryIsNotBeingApplied",
			},
			{Action: []string{"iam:CreatePolicyVersion", "iam:DeletePolicy", "iam:DeletePolicyVersion", "iam:SetDefaultPolicyVersion"}, Resource: arn, Effect: "Deny", Sid: "DenyPermBoundaryIAMPolicyAlteration"},
			{Action: []string{"iam:DeleteUserPermissionsBoundary", "iam:DeleteRolePermissionsBoundary"}, Resource: "*", Effect: "Deny", Sid: "DenyRemovalOfPermBoundaryFromAnyUserOrRole"},
		},
	})
	if err != nil {
		return "", err
	}
	created, err := o.IAM.CreatePolicy(ctx, &iam.CreatePolicyInput{PolicyName: aws.String(name), PolicyDocument: aws.String(string(doc))})
	if err != nil {
		return "", err
	}
	if created.Policy == nil || aws.ToString(created.Policy.Arn) == "" {
		return "", toolkitError("PermissionBoundaryCreateFailed", fmt.Sprintf("Could not retrieve the example permission boundary %s!", arn))
	}
	return aws.ToString(created.Policy.Arn), nil
}

// orCurrent returns given, unless it is nil, then the deployed comma-separated value split: upstream's `given ?? splitCfnArray(current)`.
func orCurrent(given []string, current string) []string {
	if given != nil {
		return given
	}
	if current == "" {
		return []string{}
	}
	return strings.Split(current, ",")
}

func listOrNone(xs []string) string {
	if len(xs) == 0 {
		return "(none)"
	}
	return strings.Join(xs, ", ")
}

func toolkitError(code, msg string) error {
	return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: code, Msg: msg}
}
