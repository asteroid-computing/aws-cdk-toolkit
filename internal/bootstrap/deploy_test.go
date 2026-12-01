// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package bootstrap

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The tests from upstream's bootstrap2.test.ts, and those of bootstrap.test.ts that aren't of the legacy template, against L.1's CloudFormation model through real SDK clients, where upstream mocks deployStack; then tests of the fixes.
// Each runs in a testing/synctest bubble, so the model's delays and the waits' polling take no time.

// deployEnv is a model of CloudFormation, an IAM whose GetPolicy finds the policy, and what bootstrapping reports.
type deployEnv struct {
	f   *awsfake.Server
	m   *awsfake.CloudFormation
	rec *toolkittest.Recorder
	o   DeployOptions
}

func runDeploy(t *testing.T, name string, test func(t *testing.T, e *deployEnv)) {
	t.Run(name, func(t *testing.T) {
		f := awsfake.New(t)
		rec := &toolkittest.Recorder{}
		cfg := f.ConfigFor(env.Region)
		template, err := DefaultTemplate()
		if err != nil {
			t.Fatal(err)
		}
		e := &deployEnv{f: f, m: awsfake.NewCloudFormation(f, awsfake.CloudFormationOptions{}), rec: rec, o: DeployOptions{
			CFN:         cloudformation.NewFromConfig(cfg),
			IAM:         iam.NewFromConfig(cfg),
			IO:          iohelper.New(rec, iohost.ActionBootstrap),
			Environment: env,
			Partition:   "aws",
			Template:    template,
		}}
		f.On("ListHookResults", awsfake.QueryResponse("ListHookResults", &cloudformation.ListHookResultsOutput{}))
		policy := &iamtypes.Policy{PolicyName: aws.String("my-policy"), Arn: aws.String("arn:aws:iam::0123456789012:policy/my-policy")}
		f.On("GetPolicy", awsfake.QueryResponse("GetPolicy", &iam.GetPolicyOutput{Policy: policy}))
		f.On("CreatePolicy", awsfake.QueryResponse("CreatePolicy", &iam.CreatePolicyOutput{Policy: policy}))
		synctest.Test(t, func(t *testing.T) { test(t, e) })
	})
}

// givenToolkitStack sets up a bootstrap stack named CDKToolkit, edited by edit; upstream's mockTheToolkitInfo.
func (e *deployEnv) givenToolkitStack(edit func(*awsfake.StackSetup)) {
	s := awsfake.StackSetup{Name: DefaultToolkitStackName, Outputs: []types.Output{{OutputKey: aws.String("BootstrapVersion"), OutputValue: aws.String("1")}}}
	if edit != nil {
		edit(&s)
	}
	e.m.CreateStackSync(s)
}

func cfnParam(k, v string) types.Parameter {
	return types.Parameter{ParameterKey: aws.String(k), ParameterValue: aws.String(v)}
}

func (e *deployEnv) deploy(t *testing.T, edit func(*DeployOptions)) (Result, error) {
	t.Helper()
	o := e.o
	if edit != nil {
		edit(&o)
	}
	return Deploy(t.Context(), o)
}

func (e *deployEnv) mustDeploy(t *testing.T, edit func(*DeployOptions)) Result {
	t.Helper()
	r, err := e.deploy(t, edit)
	if err != nil {
		t.Fatalf("Deploy() = %v", err)
	}
	return r
}

func withParameters(p Parameters) func(*DeployOptions) {
	return func(o *DeployOptions) { o.Parameters = p }
}

// policies is the execution policy most tests pass, so that no warning about AdministratorAccess is given.
var policies = []string{"arn:policy"}

// sent returns the parameters of the change set created, a value sent as UsePreviousValue as "<previous>".
func (e *deployEnv) sent(t *testing.T) map[string]string {
	t.Helper()
	calls := e.f.CallsTo("CreateChangeSet")
	if len(calls) == 0 {
		t.Fatal("no change set was created")
	}
	params := calls[len(calls)-1].Params
	out := map[string]string{}
	for i := 1; ; i++ {
		prefix := "Parameters.member." + strconv.Itoa(i) + "."
		k := params.Get(prefix + "ParameterKey")
		if k == "" {
			return out
		}
		if params.Get(prefix+"UsePreviousValue") == "true" {
			out[k] = "<previous>"
		} else {
			out[k] = params.Get(prefix + "ParameterValue")
		}
	}
}

func (e *deployEnv) wantSent(t *testing.T, want map[string]string) {
	t.Helper()
	got := e.sent(t)
	for k, v := range want {
		if got[k] != v {
			t.Errorf("parameter %s = %q, want %q (sent %v)", k, got[k], v, got)
		}
	}
}

func (e *deployEnv) hasMessage(level iohost.Level, text string) bool {
	for _, m := range e.rec.Messages() {
		if m.Level == level && strings.Contains(m.Text, text) {
			return true
		}
	}
	return false
}

func wantCode(t *testing.T, err error, code, msg string) {
	t.Helper()
	e, ok := errors.AsType[*cdkerr.Error](err)
	if !ok || e.Code != code || (msg != "" && !strings.Contains(e.Msg, msg)) {
		t.Errorf("error = %#v, want code %s containing %q", err, code, msg)
	}
}

func TestDeployParameters(t *testing.T) {
	runDeploy(t, "passes the bucket name as a CFN parameter", func(t *testing.T, e *deployEnv) {
		e.mustDeploy(t, withParameters(Parameters{BucketName: "my-bucket-name", CloudFormationExecutionPolicies: policies}))
		e.wantSent(t, map[string]string{"FileAssetsBucketName": "my-bucket-name", "PublicAccessBlockConfiguration": "true"})
	})
	runDeploy(t, "passes express mode through to deployStack", func(t *testing.T, e *deployEnv) {
		e.mustDeploy(t, func(o *DeployOptions) { o.Express = true; o.Parameters.CloudFormationExecutionPolicies = policies })
		if got := e.f.CallsTo("CreateChangeSet")[0].Params.Get("DeploymentConfig.Mode"); got != "EXPRESS" {
			t.Errorf("DeploymentConfig.Mode = %q, want EXPRESS", got)
		}
	})
	runDeploy(t, "does not pass express mode by default", func(t *testing.T, e *deployEnv) {
		e.mustDeploy(t, withParameters(Parameters{CloudFormationExecutionPolicies: policies}))
		if got := e.f.CallsTo("CreateChangeSet")[0].Params.Get("DeploymentConfig.Mode"); got != "STANDARD" {
			t.Errorf("DeploymentConfig.Mode = %q, want STANDARD", got)
		}
	})
	runDeploy(t, "passes the KMS key ID as a CFN parameter", func(t *testing.T, e *deployEnv) {
		e.mustDeploy(t, withParameters(Parameters{KMSKeyID: "my-kms-key-id", CloudFormationExecutionPolicies: policies}))
		e.wantSent(t, map[string]string{"FileAssetsBucketKmsKeyId": "my-kms-key-id", "PublicAccessBlockConfiguration": "true"})
	})
	runDeploy(t, "passes false to PublicAccessBlockConfiguration", func(t *testing.T, e *deployEnv) {
		e.mustDeploy(t, withParameters(Parameters{NoPublicAccessBlockConfiguration: true, CloudFormationExecutionPolicies: policies}))
		e.wantSent(t, map[string]string{"PublicAccessBlockConfiguration": "false"})
	})
	runDeploy(t, "passing trusted accounts for lookup generates the correct stack parameter", func(t *testing.T, e *deployEnv) {
		e.mustDeploy(t, withParameters(Parameters{TrustedAccountsForLookup: []string{"123456789012"}, CloudFormationExecutionPolicies: []string{"aws://foo"}}))
		e.wantSent(t, map[string]string{"TrustedAccountsForLookup": "123456789012"})
	})
	runDeploy(t, "do bootstrap with custom tags for toolkit stack", func(t *testing.T, e *deployEnv) {
		e.mustDeploy(t, func(o *DeployOptions) {
			o.Tags = []types.Tag{{Key: aws.String("Foo"), Value: aws.String("Bar")}}
			o.Parameters.CloudFormationExecutionPolicies = policies
		})
		p := e.f.CallsTo("CreateChangeSet")[0].Params
		if p.Get("Tags.member.1.Key") != "Foo" || p.Get("Tags.member.1.Value") != "Bar" {
			t.Errorf("CreateChangeSet tags = %v, want Foo=Bar", p)
		}
	})
	runDeploy(t, "exact parameters drop the deployed values", func(t *testing.T, e *deployEnv) {
		e.givenToolkitStack(func(s *awsfake.StackSetup) { s.Parameters = []types.Parameter{cfnParam("Qualifier", "custom")} })
		e.mustDeploy(t, func(o *DeployOptions) {
			o.ReplaceExisting = true
			o.Parameters.CloudFormationExecutionPolicies = policies
		})
		if got, ok := e.sent(t)["Qualifier"]; ok {
			t.Errorf("Qualifier sent as %q, want the template's default", got)
		}
	})
	runDeploy(t, "parameters not set keep the deployed values", func(t *testing.T, e *deployEnv) {
		e.givenToolkitStack(func(s *awsfake.StackSetup) { s.Parameters = []types.Parameter{cfnParam("Qualifier", "custom")} })
		e.mustDeploy(t, withParameters(Parameters{CloudFormationExecutionPolicies: policies}))
		e.wantSent(t, map[string]string{"Qualifier": "<previous>"})
	})
}

func TestDeployTrust(t *testing.T) {
	runDeploy(t, "passing trusted accounts without CFN managed policies results in an error", func(t *testing.T, e *deployEnv) {
		_, err := e.deploy(t, withParameters(Parameters{TrustedAccounts: []string{"123456789012"}}))
		wantCode(t, err, "MissingExecutionPoliciesForTrust", "--cloudformation-execution-policies")
	})
	runDeploy(t, "passing trusted accounts without CFN managed policies on the existing stack results in an error", func(t *testing.T, e *deployEnv) {
		e.givenToolkitStack(func(s *awsfake.StackSetup) {
			s.Parameters = []types.Parameter{cfnParam("CloudFormationExecutionPolicies", "")}
		})
		_, err := e.deploy(t, withParameters(Parameters{TrustedAccounts: []string{"123456789012"}}))
		wantCode(t, err, "MissingExecutionPoliciesForTrust", "--cloudformation-execution-policies")
	})
	runDeploy(t, "passing no CFN managed policies without trusted accounts is okay", func(t *testing.T, e *deployEnv) {
		e.mustDeploy(t, nil)
		e.wantSent(t, map[string]string{"CloudFormationExecutionPolicies": ""})
		if !e.hasMessage(iohost.LevelWarn, "Using default execution policy of 'arn:aws:iam::aws:policy/AdministratorAccess'.") {
			t.Errorf("messages = %+v, want the AdministratorAccess warning", e.rec.Messages())
		}
	})
	runDeploy(t, "allow adding trusted account if there was already a policy on the stack", func(t *testing.T, e *deployEnv) {
		e.givenToolkitStack(func(s *awsfake.StackSetup) {
			s.Parameters = []types.Parameter{cfnParam("CloudFormationExecutionPolicies", "arn:aws:something")}
		})
		e.mustDeploy(t, withParameters(Parameters{TrustedAccounts: []string{"123456789012"}}))
	})
	runDeploy(t, "removes trusted account when it is listed as untrusted", func(t *testing.T, e *deployEnv) {
		e.givenToolkitStack(func(s *awsfake.StackSetup) {
			s.Parameters = []types.Parameter{cfnParam("CloudFormationExecutionPolicies", "arn:aws:something"), cfnParam("TrustedAccounts", "111111111111,222222222222")}
		})
		e.mustDeploy(t, withParameters(Parameters{UntrustedAccounts: []string{"111111111111"}}))
		e.wantSent(t, map[string]string{"TrustedAccounts": "222222222222"})
	})
	runDeploy(t, "removes trusted account for lookup when it is listed as untrusted", func(t *testing.T, e *deployEnv) {
		e.givenToolkitStack(func(s *awsfake.StackSetup) {
			s.Parameters = []types.Parameter{cfnParam("CloudFormationExecutionPolicies", "arn:aws:something"), cfnParam("TrustedAccountsForLookup", "111111111111,222222222222")}
		})
		e.mustDeploy(t, withParameters(Parameters{UntrustedAccounts: []string{"111111111111"}}))
		e.wantSent(t, map[string]string{"TrustedAccountsForLookup": "222222222222"})
	})
	runDeploy(t, "do not allow accounts to be listed as both trusted and untrusted", func(t *testing.T, e *deployEnv) {
		_, err := e.deploy(t, withParameters(Parameters{TrustedAccountsForLookup: []string{"123456789012"}, UntrustedAccounts: []string{"123456789012"}}))
		wantCode(t, err, "AccountBothTrustedAndUntrusted", "Accounts cannot be both trusted and untrusted. Found: 123456789012")
	})
	runDeploy(t, "a KMS key ID and a customer master key can't both be given", func(t *testing.T, e *deployEnv) {
		_, err := e.deploy(t, withParameters(Parameters{KMSKeyID: "key", CreateCustomerMasterKey: aws.Bool(true)}))
		wantCode(t, err, "ConflictingKmsKeyOptions", "You cannot pass '--bootstrap-kms-key-id' and '--bootstrap-customer-key' together.")
	})
}

func TestDeployKMSKey(t *testing.T) {
	for _, tc := range []struct {
		create *bool
		want   string
	}{
		{nil, "AWS_MANAGED_KEY"},
		{aws.Bool(true), ""},
		{aws.Bool(false), "AWS_MANAGED_KEY"},
	} {
		runDeploy(t, "(new stack) createCustomerMasterKey => parameter becomes "+tc.want, func(t *testing.T, e *deployEnv) {
			e.mustDeploy(t, withParameters(Parameters{CreateCustomerMasterKey: tc.create, CloudFormationExecutionPolicies: []string{"arn:booh"}}))
			if got, ok := e.sent(t)["FileAssetsBucketKmsKeyId"]; !ok || got != tc.want {
				t.Errorf("FileAssetsBucketKmsKeyId = %q (sent %t), want %q", got, ok, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name    string
		current *string
		create  *bool
		want    string // "<previous>" when the deployed value is kept
	}{
		{"old bootstrap stack being upgraded to new one", nil, nil, "AWS_MANAGED_KEY"},
		{"there is a value, user doesn't request a change", aws.String("arn:aws:key"), nil, "<previous>"},
		{"switch off existing key", aws.String("arn:aws:key"), aws.Bool(false), "AWS_MANAGED_KEY"},
		{"switch on existing key", aws.String("AWS_MANAGED_KEY"), aws.Bool(true), ""},
	} {
		runDeploy(t, "(upgrading) "+tc.name, func(t *testing.T, e *deployEnv) {
			e.givenToolkitStack(func(s *awsfake.StackSetup) {
				if tc.current != nil {
					s.Parameters = []types.Parameter{cfnParam("FileAssetsBucketKmsKeyId", *tc.current)}
				}
			})
			e.mustDeploy(t, withParameters(Parameters{CreateCustomerMasterKey: tc.create, CloudFormationExecutionPolicies: []string{"arn:booh"}}))
			if got := e.sent(t)["FileAssetsBucketKmsKeyId"]; got != tc.want {
				t.Errorf("FileAssetsBucketKmsKeyId = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDeployPermissionsBoundary(t *testing.T) {
	existing := func(value string) func(*awsfake.StackSetup) {
		return func(s *awsfake.StackSetup) {
			s.Parameters = []types.Parameter{cfnParam("InputPermissionsBoundary", value)}
		}
	}
	runDeploy(t, "passes true to PermissionsBoundary", func(t *testing.T, e *deployEnv) {
		e.mustDeploy(t, withParameters(Parameters{ExamplePermissionsBoundary: true}))
		e.wantSent(t, map[string]string{"InputPermissionsBoundary": "cdk-hnb659fds-permissions-boundary"})
		if n := len(e.f.CallsTo("CreatePolicy")); n != 0 {
			t.Errorf("CreatePolicy called %d times, want none for a boundary that exists", n)
		}
	})
	runDeploy(t, "passes value to PermissionsBoundary", func(t *testing.T, e *deployEnv) {
		e.givenToolkitStack(existing("existing-pb"))
		e.mustDeploy(t, withParameters(Parameters{CustomPermissionsBoundary: "permissions-boundary-name"}))
		e.wantSent(t, map[string]string{"InputPermissionsBoundary": "permissions-boundary-name"})
		if !e.hasMessage(iohost.LevelWarn, "Changing permissions boundary from existing-pb to permissions-boundary-name") {
			t.Errorf("messages = %+v, want the change warned of", e.rec.Messages())
		}
	})
	runDeploy(t, "permission boundary switch message does not appear", func(t *testing.T, e *deployEnv) {
		e.givenToolkitStack(existing(""))
		e.mustDeploy(t, nil)
		if e.hasMessage(iohost.LevelWarn, "permissions boundary") {
			t.Errorf("messages = %+v, want no boundary warning", e.rec.Messages())
		}
	})
	runDeploy(t, "adding new permissions boundary", func(t *testing.T, e *deployEnv) {
		e.givenToolkitStack(existing(""))
		e.mustDeploy(t, withParameters(Parameters{CustomPermissionsBoundary: "permissions-boundary-name"}))
		if !e.hasMessage(iohost.LevelWarn, "Adding new permissions boundary permissions-boundary-name") {
			t.Errorf("messages = %+v, want the addition warned of", e.rec.Messages())
		}
	})
	runDeploy(t, "removing existing permissions boundary", func(t *testing.T, e *deployEnv) {
		e.givenToolkitStack(existing("permissions-boundary-name"))
		e.mustDeploy(t, func(o *DeployOptions) { o.ReplaceExisting = true })
		if !e.hasMessage(iohost.LevelWarn, "Removing existing permissions boundary permissions-boundary-name") {
			t.Errorf("messages = %+v, want the removal warned of", e.rec.Messages())
		}
		if got, ok := e.sent(t)["InputPermissionsBoundary"]; ok {
			t.Errorf("InputPermissionsBoundary sent as %q, want the template's default", got)
		}
	})
	runDeploy(t, "a boundary not given is kept, and no removal is warned of", func(t *testing.T, e *deployEnv) {
		// Upstream warns that the boundary is removed, though the parameter keeps its previous value (E.2-D2, as amended).
		e.givenToolkitStack(existing("permissions-boundary-name"))
		e.mustDeploy(t, nil)
		if e.hasMessage(iohost.LevelWarn, "permissions boundary") {
			t.Errorf("messages = %+v, want no boundary warning", e.rec.Messages())
		}
		e.wantSent(t, map[string]string{"InputPermissionsBoundary": "<previous>"})
	})
	runDeploy(t, "adding permission boundary with path in policy name", func(t *testing.T, e *deployEnv) {
		e.givenToolkitStack(existing(""))
		e.mustDeploy(t, withParameters(Parameters{CustomPermissionsBoundary: "permissions-boundary-name/with/path"}))
		if !e.hasMessage(iohost.LevelWarn, "Adding new permissions boundary permissions-boundary-name/with/path") {
			t.Errorf("messages = %+v, want the addition warned of", e.rec.Messages())
		}
	})
	runDeploy(t, "a boundary name that doesn't follow IAM's conventions", func(t *testing.T, e *deployEnv) {
		_, err := e.deploy(t, withParameters(Parameters{CustomPermissionsBoundary: "not valid!"}))
		wantCode(t, err, "InvalidPermissionBoundaryName", "The permissions boundary name not valid! does not match the IAM conventions.")
	})
	runDeploy(t, "example permissions boundary denies creating principals without the boundary", func(t *testing.T, e *deployEnv) {
		// Upstream's test checks the deny statement; this one checks the whole document, which is upstream's byte for byte (E.2-D3).
		// The statements are also those of the template's CdkBoostrapPermissionsBoundaryPolicy resource, whose policy is named with the account and region as well; the name here is upstream's code's, which the CDK CLI reuses.
		e.f.OnError("GetPolicy", http.StatusNotFound, `<ErrorResponse><Error><Type>Sender</Type><Code>NoSuchEntity</Code><Message>no such policy</Message></Error><RequestId>1</RequestId></ErrorResponse>`)
		e.mustDeploy(t, withParameters(Parameters{ExamplePermissionsBoundary: true, Qualifier: "q"}))
		calls := e.f.CallsTo("CreatePolicy")
		if len(calls) != 1 {
			t.Fatalf("CreatePolicy called %d times, want once", len(calls))
		}
		const arn = "arn:aws:iam::123456789012:policy/cdk-q-permissions-boundary"
		const want = `{"Version":"2012-10-17","Statement":[` +
			`{"Action":["*"],"Resource":"*","Effect":"Allow","Sid":"ExplicitAllowAll"},` +
			`{"Condition":{"StringNotEquals":{"iam:PermissionsBoundary":"` + arn + `"}},"Action":["iam:CreateUser","iam:CreateRole","iam:PutRolePermissionsBoundary","iam:PutUserPermissionsBoundary"],"Resource":"*","Effect":"Deny","Sid":"DenyAccessIfRequiredPermBoundaryIsNotBeingApplied"},` +
			`{"Action":["iam:CreatePolicyVersion","iam:DeletePolicy","iam:DeletePolicyVersion","iam:SetDefaultPolicyVersion"],"Resource":"` + arn + `","Effect":"Deny","Sid":"DenyPermBoundaryIAMPolicyAlteration"},` +
			`{"Action":["iam:DeleteUserPermissionsBoundary","iam:DeleteRolePermissionsBoundary"],"Resource":"*","Effect":"Deny","Sid":"DenyRemovalOfPermBoundaryFromAnyUserOrRole"}]}`
		p := calls[0].Params
		if p.Get("PolicyName") != "cdk-q-permissions-boundary" || p.Get("PolicyDocument") != want {
			t.Errorf("CreatePolicy(%s) document\n%s\nwant\n%s", p.Get("PolicyName"), p.Get("PolicyDocument"), want)
		}
		e.wantSent(t, map[string]string{"InputPermissionsBoundary": "my-policy"})
	})
	runDeploy(t, "a failure to read the boundary other than its absence fails", func(t *testing.T, e *deployEnv) {
		e.f.OnError("GetPolicy", http.StatusForbidden, `<ErrorResponse><Error><Type>Sender</Type><Code>AccessDenied</Code><Message>denied</Message></Error><RequestId>1</RequestId></ErrorResponse>`)
		if _, err := e.deploy(t, withParameters(Parameters{ExamplePermissionsBoundary: true})); err == nil || !strings.Contains(err.Error(), "AccessDenied") {
			t.Errorf("Deploy() error = %v, want the AccessDenied", err)
		}
		if n := len(e.f.CallsTo("CreatePolicy")); n != 0 {
			t.Errorf("CreatePolicy called %d times, want none", n)
		}
	})
}

// evaluateCondition evaluates the condition intrinsics the bootstrap template uses, as CloudFormation would for params, falling back to the parameters' defaults: upstream's test helper of that name.
func evaluateCondition(t *testing.T, expr any, template *cfntemplate.Object, params map[string]string) any {
	t.Helper()
	o, ok := expr.(*cfntemplate.Object)
	if !ok {
		return expr
	}
	evaluate := func(inner any) any { return evaluateCondition(t, inner, template, params) }
	intrinsic := o.Keys()[0]
	args, _ := o.Get(intrinsic)
	list, _ := args.([]any)
	switch intrinsic {
	case "Ref":
		if v, ok := params[args.(string)]; ok {
			return v
		}
		return path(template, "Parameters", args.(string), "Default")
	case "Condition":
		return evaluate(path(template, "Conditions", args.(string)))
	case "Fn::Equals":
		return evaluate(list[0]) == evaluate(list[1])
	case "Fn::Not":
		return !evaluate(list[0]).(bool)
	case "Fn::And":
		for _, x := range list {
			if !evaluate(x).(bool) {
				return false
			}
		}
		return true
	case "Fn::Or":
		for _, x := range list {
			if evaluate(x).(bool) {
				return true
			}
		}
		return false
	}
	t.Fatalf("unsupported intrinsic in condition: %s", intrinsic)
	return nil
}

// withoutAllRolesParameter is the default template without the ApplyPermissionsBoundaryToAllRoles parameter, as a custom template made before version 33 has it.
func withoutAllRolesParameter(t *testing.T) *cfntemplate.Object {
	t.Helper()
	template, err := DefaultTemplate()
	if err != nil {
		t.Fatal(err)
	}
	template = cfntemplate.Clone(template).(*cfntemplate.Object)
	path(template, "Parameters").(*cfntemplate.Object).Delete("ApplyPermissionsBoundaryToAllRoles")
	return template
}

func TestDeployApplyPermissionsBoundaryToAllRoles(t *testing.T) {
	runDeploy(t, "passes ApplyPermissionsBoundaryToAllRoles parameter as true when flag is set", func(t *testing.T, e *deployEnv) {
		e.mustDeploy(t, withParameters(Parameters{CustomPermissionsBoundary: "my-boundary", ApplyPermissionsBoundaryToAllRoles: aws.Bool(true)}))
		e.wantSent(t, map[string]string{"ApplyPermissionsBoundaryToAllRoles": "true"})
	})
	runDeploy(t, "passes ApplyPermissionsBoundaryToAllRoles parameter as false when flag is explicitly false", func(t *testing.T, e *deployEnv) {
		e.mustDeploy(t, withParameters(Parameters{CustomPermissionsBoundary: "my-boundary", ApplyPermissionsBoundaryToAllRoles: aws.Bool(false)}))
		e.wantSent(t, map[string]string{"ApplyPermissionsBoundaryToAllRoles": "false"})
	})
	runDeploy(t, "ApplyPermissionsBoundaryToAllRoles parameter is not present by default", func(t *testing.T, e *deployEnv) {
		e.mustDeploy(t, nil)
		if got, ok := e.sent(t)["ApplyPermissionsBoundaryToAllRoles"]; ok {
			t.Errorf("ApplyPermissionsBoundaryToAllRoles sent as %q, want it not sent", got)
		}
	})
	runDeploy(t, "a deployed ApplyPermissionsBoundaryToAllRoles is kept when the flag is not set", func(t *testing.T, e *deployEnv) {
		e.givenToolkitStack(func(s *awsfake.StackSetup) {
			s.Parameters = []types.Parameter{cfnParam("ApplyPermissionsBoundaryToAllRoles", "true"), cfnParam("InputPermissionsBoundary", "my-boundary")}
		})
		e.mustDeploy(t, nil)
		e.wantSent(t, map[string]string{"ApplyPermissionsBoundaryToAllRoles": "<previous>"})
	})

	// With a custom template that does not declare ApplyPermissionsBoundaryToAllRoles.
	runDeploy(t, "fails when applyPermissionsBoundaryToAllRoles is requested", func(t *testing.T, e *deployEnv) {
		e.o.Template = withoutAllRolesParameter(t)
		_, err := e.deploy(t, withParameters(Parameters{ApplyPermissionsBoundaryToAllRoles: aws.Bool(true)}))
		wantCode(t, err, "PermissionsBoundaryAllRolesNotSupported", "The selected bootstrap template does not accept the ApplyPermissionsBoundaryToAllRoles parameter")
		if n := len(e.f.CallsTo("CreateChangeSet")); n != 0 {
			t.Errorf("%d change sets created, want none", n)
		}
	})
	runDeploy(t, "fails when applyPermissionsBoundaryToAllRoles is false", func(t *testing.T, e *deployEnv) {
		e.o.Template = withoutAllRolesParameter(t)
		_, err := e.deploy(t, withParameters(Parameters{ApplyPermissionsBoundaryToAllRoles: aws.Bool(false)}))
		wantCode(t, err, "PermissionsBoundaryAllRolesNotSupported", "does not accept the ApplyPermissionsBoundaryToAllRoles parameter")
	})
	runDeploy(t, "does not pass the parameter when the flag is not set", func(t *testing.T, e *deployEnv) {
		e.o.Template = withoutAllRolesParameter(t)
		e.mustDeploy(t, nil)
		if got, ok := e.sent(t)["ApplyPermissionsBoundaryToAllRoles"]; ok {
			t.Errorf("ApplyPermissionsBoundaryToAllRoles sent as %q, want it not sent", got)
		}
	})
	runDeploy(t, "an unsupported template is refused before the example boundary is created", func(t *testing.T, e *deployEnv) {
		// Upstream creates the example boundary, then refuses the template (#39).
		e.f.OnError("GetPolicy", http.StatusNotFound, `<ErrorResponse><Error><Type>Sender</Type><Code>NoSuchEntity</Code><Message>no such policy</Message></Error><RequestId>1</RequestId></ErrorResponse>`)
		e.o.Template = withoutAllRolesParameter(t)
		_, err := e.deploy(t, withParameters(Parameters{ExamplePermissionsBoundary: true, ApplyPermissionsBoundaryToAllRoles: aws.Bool(true)}))
		wantCode(t, err, "PermissionsBoundaryAllRolesNotSupported", "")
		if n := len(e.f.CallsTo("GetPolicy")) + len(e.f.CallsTo("CreatePolicy")); n != 0 {
			t.Errorf("%d IAM calls, want none", n)
		}
	})

	for _, tc := range []struct {
		name string
		p    Parameters
		want bool
	}{
		{"boundary and flag on", Parameters{CustomPermissionsBoundary: "my-boundary", ApplyPermissionsBoundaryToAllRoles: aws.Bool(true)}, true},
		{"boundary and flag off", Parameters{CustomPermissionsBoundary: "my-boundary", ApplyPermissionsBoundaryToAllRoles: aws.Bool(false)}, false},
		{"boundary without flag", Parameters{CustomPermissionsBoundary: "my-boundary"}, false},
		{"flag without boundary", Parameters{ApplyPermissionsBoundaryToAllRoles: aws.Bool(true)}, false},
	} {
		runDeploy(t, tc.name+" resolves the boundary on additional roles: "+strconv.FormatBool(tc.want), func(t *testing.T, e *deployEnv) {
			e.mustDeploy(t, withParameters(tc.p))
			sent := e.sent(t)
			want := `{"Ref":"AWS::NoValue"}`
			if tc.want {
				want = `{"Fn::Sub":"arn:${AWS::Partition}:iam::${AWS::AccountId}:policy/${InputPermissionsBoundary}"}`
			}
			for _, role := range []string{"FilePublishingRole", "ImagePublishingRole", "LookupRole", "DeploymentActionRole"} {
				branches := path(e.o.Template, "Resources", role, "Properties", "PermissionsBoundary", "Fn::If").([]any)
				resolved := branches[2]
				if evaluateCondition(t, path(e.o.Template, "Conditions", branches[0].(string)), e.o.Template, sent).(bool) {
					resolved = branches[1]
				}
				if got, _ := cfntemplate.FormatJSON(resolved, ""); string(got) != want {
					t.Errorf("%s's PermissionsBoundary = %s, want %s", role, got, want)
				}
			}
		})
	}

	const noEffect = "--apply-permissions-boundary-to-all-roles has no effect without --custom-permissions-boundary or --example-permissions-boundary"
	for _, tc := range []struct {
		name     string
		deployed string // the deployed boundary, or "" for none
		replace  bool
		p        Parameters
		want     bool
	}{
		{"shows warning when applyPermissionsBoundaryToAllRoles is used without permissions boundary", "", false, Parameters{ApplyPermissionsBoundaryToAllRoles: aws.Bool(true)}, true},
		{"no warning when applyPermissionsBoundaryToAllRoles is used with customPermissionsBoundary", "", false, Parameters{CustomPermissionsBoundary: "my-boundary", ApplyPermissionsBoundaryToAllRoles: aws.Bool(true)}, false},
		{"no warning when applyPermissionsBoundaryToAllRoles is used with examplePermissionsBoundary", "", false, Parameters{ExamplePermissionsBoundary: true, ApplyPermissionsBoundaryToAllRoles: aws.Bool(true)}, false},
		{"no warning when applyPermissionsBoundaryToAllRoles is false without permissions boundary", "", false, Parameters{ApplyPermissionsBoundaryToAllRoles: aws.Bool(false)}, false},
		// Upstream warns in the next case too, though the deployed boundary is kept and the option takes effect (#39).
		{"no warning when a deployed boundary is kept", "my-boundary", false, Parameters{ApplyPermissionsBoundaryToAllRoles: aws.Bool(true)}, false},
		{"shows warning when the deployed boundary is dropped with the other parameters", "my-boundary", true, Parameters{ApplyPermissionsBoundaryToAllRoles: aws.Bool(true)}, true},
	} {
		runDeploy(t, tc.name, func(t *testing.T, e *deployEnv) {
			if tc.deployed != "" {
				e.givenToolkitStack(func(s *awsfake.StackSetup) {
					s.Parameters = []types.Parameter{cfnParam("InputPermissionsBoundary", tc.deployed)}
				})
			}
			e.mustDeploy(t, func(o *DeployOptions) { o.Parameters = tc.p; o.ReplaceExisting = tc.replace })
			if got := e.hasMessage(iohost.LevelWarn, noEffect); got != tc.want {
				t.Errorf("warned of no effect = %t, want %t (messages %+v)", got, tc.want, e.rec.Messages())
			}
		})
	}
}

func TestDeployRefusals(t *testing.T) {
	runDeploy(t, "Do not allow downgrading bootstrap stack version", func(t *testing.T, e *deployEnv) {
		e.givenToolkitStack(func(s *awsfake.StackSetup) {
			s.Outputs = []types.Output{{OutputKey: aws.String("BootstrapVersion"), OutputValue: aws.String("999")}}
		})
		if r := e.mustDeploy(t, withParameters(Parameters{CloudFormationExecutionPolicies: policies})); !r.NoOp {
			t.Error("NoOp = false, want true")
		}
		if n := len(e.f.CallsTo("CreateChangeSet")); n != 0 {
			t.Errorf("%d change sets created, want none", n)
		}
		if !e.hasMessage(iohost.LevelWarn, "Bootstrap stack already at version 999. Not downgrading it to version 34 (use --force if you intend to downgrade)") {
			t.Errorf("messages = %+v, want the downgrade warning", e.rec.Messages())
		}
	})
	runDeploy(t, "Do not allow overwriting bootstrap stack from a different vendor", func(t *testing.T, e *deployEnv) {
		e.givenToolkitStack(func(s *awsfake.StackSetup) {
			s.Parameters = []types.Parameter{cfnParam("BootstrapVariant", "JoeSchmoe")}
		})
		if r := e.mustDeploy(t, nil); !r.NoOp {
			t.Error("NoOp = false, want true")
		}
		if !e.hasMessage(iohost.LevelWarn, "Bootstrap stack already exists, containing 'JoeSchmoe'. Not overwriting it with a template containing 'AWS CDK: Default Resources' (use --force if you intend to overwrite)") {
			t.Errorf("messages = %+v, want the variant warning", e.rec.Messages())
		}
	})
	runDeploy(t, "Force deploys over a higher version", func(t *testing.T, e *deployEnv) {
		e.givenToolkitStack(func(s *awsfake.StackSetup) {
			s.Outputs = []types.Output{{OutputKey: aws.String("BootstrapVersion"), OutputValue: aws.String("999")}}
		})
		if r := e.mustDeploy(t, func(o *DeployOptions) { o.Force = true; o.Parameters.CloudFormationExecutionPolicies = policies }); r.NoOp {
			t.Error("NoOp = true, want the stack deployed")
		}
	})
	runDeploy(t, "a version that isn't a number doesn't refuse", func(t *testing.T, e *deployEnv) {
		// Upstream reads it as NaN, which no version is below.
		e.givenToolkitStack(func(s *awsfake.StackSetup) {
			s.Outputs = []types.Output{{OutputKey: aws.String("BootstrapVersion"), OutputValue: aws.String("abc")}}
		})
		if r := e.mustDeploy(t, withParameters(Parameters{CloudFormationExecutionPolicies: policies})); r.NoOp {
			t.Error("NoOp = true, want the stack deployed")
		}
	})
}

func TestDeployStack(t *testing.T) {
	runDeploy(t, "do bootstrap", func(t *testing.T, e *deployEnv) {
		if r := e.mustDeploy(t, withParameters(Parameters{CloudFormationExecutionPolicies: policies})); r.NoOp {
			t.Error("NoOp = true, want the stack deployed")
		}
		s, ok := e.m.Stack(DefaultToolkitStackName)
		if !ok || s.Status != "CREATE_COMPLETE" {
			t.Errorf("stack = %+v, want it created", s)
		}
		p := e.f.CallsTo("CreateChangeSet")[0].Params
		if p.Get("ImportExistingResources") != "true" || p.Get("ChangeSetType") != "CREATE" {
			t.Errorf("CreateChangeSet = %v, want a CREATE that imports existing resources", p)
		}
	})
	runDeploy(t, "bootstrap creates a uniquely named change set on every run", func(t *testing.T, e *deployEnv) {
		e.mustDeploy(t, withParameters(Parameters{CloudFormationExecutionPolicies: policies}))
		e.mustDeploy(t, withParameters(Parameters{CloudFormationExecutionPolicies: policies, Qualifier: "other"}))
		calls := e.f.CallsTo("CreateChangeSet")
		a, b := calls[0].Params.Get("ChangeSetName"), calls[1].Params.Get("ChangeSetName")
		if !strings.HasPrefix(a, "cdk-bootstrap-change-set-") || !strings.HasPrefix(b, "cdk-bootstrap-change-set-") || a == b {
			t.Errorf("change sets named %q and %q, want two unique cdk-bootstrap-change-set- names", a, b)
		}
	})
	runDeploy(t, "bootstrap with execute=false keeps the stable change set name", func(t *testing.T, e *deployEnv) {
		e.mustDeploy(t, func(o *DeployOptions) { o.NoExecute = true; o.Parameters.CloudFormationExecutionPolicies = policies })
		if got := e.f.CallsTo("CreateChangeSet")[0].Params.Get("ChangeSetName"); got != "cdk-deploy-change-set" {
			t.Errorf("change set named %q, want cdk-deploy-change-set", got)
		}
		if n := len(e.f.CallsTo("ExecuteChangeSet")); n != 0 {
			t.Errorf("%d change sets executed, want none", n)
		}
	})
	runDeploy(t, "bootstrapping again changes nothing", func(t *testing.T, e *deployEnv) {
		e.mustDeploy(t, withParameters(Parameters{CloudFormationExecutionPolicies: policies}))
		if r := e.mustDeploy(t, withParameters(Parameters{CloudFormationExecutionPolicies: policies})); !r.NoOp {
			t.Error("NoOp = false, want true")
		}
		// The unchanged stack is skipped, with no change set (G.6).
		if n := len(e.f.CallsTo("CreateChangeSet")); n != 1 {
			t.Errorf("%d change sets created, want only the first deployment's", n)

		}
	})
	runDeploy(t, "bootstrapping again with force creates a change set", func(t *testing.T, e *deployEnv) {
		e.mustDeploy(t, withParameters(Parameters{CloudFormationExecutionPolicies: policies}))
		if r := e.mustDeploy(t, func(o *DeployOptions) { o.Force = true; o.Parameters.CloudFormationExecutionPolicies = policies }); !r.NoOp {
			t.Error("NoOp = false, want true, since the change set has no changes")
		}
		if n := len(e.f.CallsTo("CreateChangeSet")); n != 2 {
			t.Errorf("%d change sets created, want 2", n)
		}
	})
	runDeploy(t, "even if the bootstrap stack is in a rollback state, can still retry bootstrapping it", func(t *testing.T, e *deployEnv) {
		e.givenToolkitStack(func(s *awsfake.StackSetup) { s.Status = "UPDATE_ROLLBACK_COMPLETE" })
		if r := e.mustDeploy(t, withParameters(Parameters{CloudFormationExecutionPolicies: policies})); r.NoOp {
			t.Error("NoOp = true, want the stack deployed")
		}
		if got := e.f.CallsTo("CreateChangeSet")[0].Params.Get("ChangeSetType"); got != "UPDATE" {
			t.Errorf("ChangeSetType = %q, want UPDATE", got)
		}
	})
	runDeploy(t, "even if the bootstrap stack failed to create, can still retry bootstrapping it", func(t *testing.T, e *deployEnv) {
		e.givenToolkitStack(func(s *awsfake.StackSetup) { s.Status = "ROLLBACK_COMPLETE" })
		if r := e.mustDeploy(t, withParameters(Parameters{CloudFormationExecutionPolicies: policies})); r.NoOp {
			t.Error("NoOp = true, want the stack deployed")
		}
		if n := len(e.f.CallsTo("DeleteStack")); n != 1 {
			t.Errorf("DeleteStack called %d times, want once", n)
		}
		if got := e.f.CallsTo("CreateChangeSet")[0].Params.Get("ChangeSetType"); got != "CREATE" {
			t.Errorf("ChangeSetType = %q, want CREATE", got)
		}
	})
	runDeploy(t, "a stack that must be rolled back first is an error", func(t *testing.T, e *deployEnv) {
		e.givenToolkitStack(func(s *awsfake.StackSetup) { s.Status = "UPDATE_FAILED" })
		_, err := e.deploy(t, withParameters(Parameters{CloudFormationExecutionPolicies: policies}))
		wantCode(t, err, "UnexpectedDeployResult", `{"type":"failpaused-need-rollback-first","reason":"not-norollback","status":"UPDATE_FAILED"}`)
		// Upstream leaves the change set behind.
		// The first DeleteChangeSet, by name, clears any change set of that name before creating it; the change set created is deleted by its ARN.
		calls := e.f.CallsTo("DeleteChangeSet")
		if len(calls) != 2 || !strings.HasPrefix(calls[1].Params.Get("ChangeSetName"), "arn:") {
			t.Errorf("DeleteChangeSet calls = %+v, want the change set created deleted", calls)
		}
	})
}

func TestDeployTerminationProtection(t *testing.T) {
	for _, tc := range []struct {
		name     string
		deployed *bool
		option   *bool
		want     bool
	}{
		{"stack is not termination protected by default", nil, nil, false},
		{"stack is termination protected when option is set", nil, aws.Bool(true), true},
		{"termination protection is left alone when option is not given", aws.Bool(true), nil, true},
		{"termination protection can be switched off", aws.Bool(true), aws.Bool(false), false},
	} {
		runDeploy(t, tc.name, func(t *testing.T, e *deployEnv) {
			if tc.deployed != nil {
				e.givenToolkitStack(func(s *awsfake.StackSetup) { s.TerminationProtection = *tc.deployed })
			}
			e.mustDeploy(t, func(o *DeployOptions) {
				o.TerminationProtection = tc.option
				o.Parameters.CloudFormationExecutionPolicies = policies
			})
			if s, _ := e.m.Stack(DefaultToolkitStackName); s.TerminationProtection != tc.want {
				t.Errorf("termination protection = %t, want %t", s.TerminationProtection, tc.want)
			}
		})
	}
}

func TestDefaultTemplate(t *testing.T) {
	template, err := DefaultTemplate()
	if err != nil {
		t.Fatal(err)
	}
	// The embedded template is the pinned commit's; a pin bump that changes these is noticed (E.2-D1).
	if v, variant := TemplateVersion(template), TemplateVariant(template); v != 34 || variant != DefaultVariant {
		t.Errorf("default template is version %d, variant %q; want 34, %q", v, variant, DefaultVariant)
	}
	t.Run("bootstrap template has the right exports", func(t *testing.T) {
		outputs := path(template, "Outputs").(*cfntemplate.Object)
		var exports []string
		for _, k := range outputs.Keys() {
			v, _ := outputs.Get(k)
			if name := path(v.(*cfntemplate.Object), "Export", "Name"); name != nil {
				b, _ := cfntemplate.FormatJSON(name, "")
				exports = append(exports, string(b))
			}
		}
		if want := `{"Fn::Sub":"CdkBootstrap-${Qualifier}-FileAssetKeyArn"}`; len(exports) != 1 || exports[0] != want {
			t.Errorf("exports = %q, want only %s", exports, want)
		}
	})
	t.Run("has the same values for BootstrapVersion Parameter and Output", func(t *testing.T) {
		if got := path(template, "Resources", resourceVersion, "Properties", "Value"); got != "34" {
			t.Errorf("CdkBootstrapVersion value = %v, want \"34\"", got)
		}
	})
}

func TestTemplateVersion(t *testing.T) {
	for _, tc := range []struct {
		template string
		want     int
	}{
		{`{}`, 0},
		{`{"Outputs": {"BootstrapVersion": {"Value": 5}}}`, 5},
		{`{"Outputs": {"BootstrapVersion": {"Value": {"Fn::GetAtt": ["X", "Value"]}}}, "Resources": {"CdkBootstrapVersion": {"Properties": {"Value": "21abc"}}}}`, 21},
		{`{"Resources": {"CdkBootstrapVersion": {"Properties": {"Value": "abc"}}}}`, 0},
	} {
		v, _ := cfntemplate.ParseJSON([]byte(tc.template))
		if got := TemplateVersion(v.(*cfntemplate.Object)); got != tc.want {
			t.Errorf("TemplateVersion(%s) = %d, want %d", tc.template, got, tc.want)
		}
	}
}

// cancelOn is a host that cancels a context when it is sent a message containing want.
type cancelOn struct {
	iohost.Host
	want   string
	cancel context.CancelFunc
}

func (h *cancelOn) Notify(ctx context.Context, msg iohost.Message) error {
	if strings.Contains(msg.Text, h.want) {
		h.cancel()
	}
	return h.Host.Notify(ctx, msg)
}

func TestDeployCancellation(t *testing.T) {
	runDeploy(t, "a bootstrap cancelled while its change set is computed leaves nothing behind", func(t *testing.T, e *deployEnv) {
		// Found by G.10's audit (#56): the change set and the REVIEW_IN_PROGRESS stack it made were left.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		o := e.o
		o.Parameters.CloudFormationExecutionPolicies = policies
		o.IO = iohelper.New(&cancelOn{Host: e.rec, want: "Initiated creation of changeset", cancel: cancel}, iohost.ActionBootstrap)
		_, err := Deploy(ctx, o)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Deploy() = %v, want it cancelled", err)
		}
		wantNothingLeft(t, e)
		wantNoCallsAfter(t, e.f)
	})
	runDeploy(t, "a bootstrap whose change set fails to execute leaves nothing behind", func(t *testing.T, e *deployEnv) {
		// The path PR #156 fixed: Execute failed and the change set was left.
		e.f.OnError("ExecuteChangeSet", http.StatusBadRequest, "<ErrorResponse><Error><Type>Sender</Type><Code>ValidationError</Code><Message>boom</Message></Error><RequestId>1</RequestId></ErrorResponse>")
		o := e.o
		o.Parameters.CloudFormationExecutionPolicies = policies
		if _, err := Deploy(t.Context(), o); err == nil || !strings.Contains(err.Error(), "boom") {
			t.Errorf("Deploy() = %v, want ExecuteChangeSet's failure", err)
		}
		wantNothingLeft(t, e)
	})
	runDeploy(t, "a bootstrap cancelled as its change set is executed sends the execution whole and stops watching", func(t *testing.T, e *deployEnv) {
		// G.10-D4: the execution is sent whole once begun, so CloudFormation carries on with it, and the error says where the stack was (G.10-D1).
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		o := e.o
		o.Parameters.CloudFormationExecutionPolicies = policies
		o.IO = iohelper.New(&cancelOn{Host: e.rec, want: "Initiating execution of changeset", cancel: cancel}, iohost.ActionBootstrap)
		_, err := Deploy(ctx, o)
		if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "stopped waiting for stack CDKToolkit") {
			t.Errorf("Deploy() = %v, want it cancelled while waiting for CDKToolkit", err)
		}
		if n := len(e.f.CallsTo("ExecuteChangeSet")); n != 1 {
			t.Errorf("%d calls to ExecuteChangeSet, want the execution sent", n)
		}
		for _, s := range e.m.Stacks() {
			if len(s.ChangeSets) != 0 {
				t.Errorf("stack %s holds %d change sets, want the executed one gone", s.Name, len(s.ChangeSets))
			}
		}
		wantNoCallsAfter(t, e.f)
	})
}

// wantNothingLeft fails the test unless every stack the bootstrap touched is deleted, with no change sets.
func wantNothingLeft(t *testing.T, e *deployEnv) {
	t.Helper()
	for _, s := range e.m.Stacks() {
		if s.Status != "DELETE_COMPLETE" || len(s.ChangeSets) != 0 {
			t.Errorf("left behind: stack %s, %s, with %d change sets", s.Name, s.Status, len(s.ChangeSets))
		}
	}
}

// wantNoCallsAfter fails the test if any call reaches the fake after the action returned, in a synctest bubble: a goroutine left polling or cleaning up would make one (G.10-D6).
func wantNoCallsAfter(t *testing.T, f *awsfake.Server) {
	t.Helper()
	n := len(f.Calls())
	time.Sleep(time.Hour)
	if got := len(f.Calls()); got != n {
		t.Errorf("%d calls after the action returned", got-n)
	}
}
