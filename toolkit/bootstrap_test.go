// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/aws/aws-sdk-go-v2/service/cloudformation"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The tests of upstream's actions/bootstrap.test.ts, against L.1's CloudFormation model; the bootstrap stack's parameters are tested in internal/bootstrap.

// bootstrapEnv is the environment the fake toolkit's credentials are for.
const bootstrapEnv = "aws://11111/eu-west-3"

func fakeBootstrap(t *testing.T) (*Toolkit, *awsfake.CloudFormation, func() []iohost.Message) {
	t.Helper()
	tk, rec, f := fakeToolkit(t)
	m := awsfake.NewCloudFormation(f, awsfake.CloudFormationOptions{})
	f.On("ListHookResults", awsfake.QueryResponse("ListHookResults", &cloudformation.ListHookResultsOutput{}))
	return tk, m, rec.Messages
}

func mustEnvironments(t *testing.T, envs ...string) BootstrapEnvironments {
	t.Helper()
	e, err := BootstrapEnvironmentsFromList(envs...)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func withPolicies() BootstrapOptions {
	return BootstrapOptions{Parameters: ParametersWithExisting(BootstrapParameters{CloudFormationExecutionPolicies: []string{"arn:policy"}})}
}

func messagesWithCode(msgs []iohost.Message, code string) []iohost.Message {
	var out []iohost.Message
	for _, m := range msgs {
		if m.Code == code {
			out = append(out, m)
		}
	}
	return out
}

func TestBootstrap(t *testing.T) {
	t.Run("bootstraps an environment", func(t *testing.T) {
		tk, m, msgs := fakeBootstrap(t)
		synctest.Test(t, func(t *testing.T) {
			r, err := tk.Bootstrap(t.Context(), mustEnvironments(t, bootstrapEnv), withPolicies())
			if err != nil {
				t.Fatalf("Bootstrap() = %v", err)
			}
			if len(r.Environments) != 1 || r.Environments[0].Status != BootstrapSuccess || r.Environments[0].Environment.Name != bootstrapEnv {
				t.Errorf("Bootstrap() = %+v, want %s bootstrapped", r, bootstrapEnv)
			}
			if s, ok := m.Stack("CDKToolkit"); !ok || s.Status != "CREATE_COMPLETE" {
				t.Errorf("bootstrap stack = %+v, want it created", s)
			}
			start := messagesWithCode(msgs(), iohost.ToolkitI9100.ID)
			if len(start) != 1 || start[0].Text != bootstrapEnv+": bootstrapping..." {
				t.Errorf("CDK_TOOLKIT_I9100 messages = %+v, want one bootstrapping message", start)
			} else if p, ok := start[0].Data.(iohost.BootstrapEnvironmentProgress); !ok || p.Total != 1 || p.Current != 1 || p.Environment.Name != bootstrapEnv {
				t.Errorf("CDK_TOOLKIT_I9100 data = %#v, want environment 1 of 1", start[0].Data)
			}
			done := messagesWithCode(msgs(), iohost.ToolkitI9900.ID)
			if len(done) != 1 || done[0].Text != "✅  "+bootstrapEnv {
				t.Errorf("CDK_TOOLKIT_I9900 messages = %+v, want the success message", done)
			}
			if n := len(messagesWithCode(msgs(), iohost.ToolkitI9000.ID)); n != 1 {
				t.Errorf("%d span ends, want 1", n)
			}
		})
	})
	t.Run("an up-to-date stack is a no-op", func(t *testing.T) {
		tk, _, msgs := fakeBootstrap(t)
		synctest.Test(t, func(t *testing.T) {
			if _, err := tk.Bootstrap(t.Context(), mustEnvironments(t, bootstrapEnv), withPolicies()); err != nil {
				t.Fatal(err)
			}
			r, err := tk.Bootstrap(t.Context(), mustEnvironments(t, bootstrapEnv), withPolicies())
			if err != nil {
				t.Fatal(err)
			}
			if r.Environments[0].Status != BootstrapNoOp {
				t.Errorf("status = %s, want no-op", r.Environments[0].Status)
			}
			done := messagesWithCode(msgs(), iohost.ToolkitI9900.ID)
			if got := done[len(done)-1].Text; got != "✅  "+bootstrapEnv+" (no changes)" {
				t.Errorf("CDK_TOOLKIT_I9900 = %q, want it to say no changes", got)
			}
		})
	})
	t.Run("a failure is reported and fails the action", func(t *testing.T) {
		tk, _, msgs := fakeBootstrap(t)
		synctest.Test(t, func(t *testing.T) {
			_, err := tk.Bootstrap(t.Context(), mustEnvironments(t, bootstrapEnv), BootstrapOptions{Parameters: ParametersWithExisting(BootstrapParameters{TrustedAccounts: []string{"222222222222"}})})
			if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Code != "MissingExecutionPoliciesForTrust" {
				t.Fatalf("Bootstrap() = %v, want MissingExecutionPoliciesForTrust", err)
			}
			failed := messagesWithCode(msgs(), iohost.ToolkitE9900.ID)
			if len(failed) != 1 || !strings.HasPrefix(failed[0].Text, "❌  "+bootstrapEnv+" failed: ") {
				t.Errorf("CDK_TOOLKIT_E9900 messages = %+v, want the failure", failed)
			}
			// Upstream leaves the environment's span open (K.3-D10).
			if n := len(messagesWithCode(msgs(), iohost.ToolkitI9000.ID)); n != 1 {
				t.Errorf("%d CDK_TOOLKIT_I9000 messages, want the span ended", n)
			}
			wantAfter(t, msgs(), iohost.ToolkitE9900.ID, iohost.ToolkitI9000.ID)
		})
	})
	t.Run("several environments keep their order", func(t *testing.T) {
		tk, _, _ := fakeBootstrap(t)
		synctest.Test(t, func(t *testing.T) {
			envs := []string{"aws://11111/eu-west-3", "11111/us-east-1"}
			r, err := tk.Bootstrap(t.Context(), mustEnvironments(t, envs...), withPolicies())
			if err != nil {
				t.Fatal(err)
			}
			if len(r.Environments) != 2 || r.Environments[0].Environment.Name != envs[0] || r.Environments[1].Environment.Name != envs[1] {
				t.Errorf("Bootstrap() = %+v, want %v in order", r.Environments, envs)
			}
		})
	})
	t.Run("environments still queued when cancelled aren't started", func(t *testing.T) {
		// G.10: with more environments than run at once, the rest wait for a slot, and once the context is done they don't start.
		tk, rec, f := fakeToolkit(t)
		m := awsfake.NewCloudFormation(f, awsfake.CloudFormationOptions{})
		f.On("ListHookResults", awsfake.QueryResponse("ListHookResults", &cloudformation.ListHookResultsOutput{}))
		var envs []string
		for i := range bootstrapConcurrency + 5 {
			envs = append(envs, fmt.Sprintf("aws://11111/region-%d", i))
		}
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			f.Handle("CreateChangeSet", func(c awsfake.Call) awsfake.Response {
				cancel()
				return m.Serve(c)
			})
			if _, err := tk.Bootstrap(ctx, mustEnvironments(t, envs...), withPolicies()); !errors.Is(err, context.Canceled) {
				t.Errorf("Bootstrap() = %v, want it cancelled", err)
			}
			if n := len(messagesWithCode(rec.Messages(), iohost.ToolkitI9100.ID)); n > bootstrapConcurrency {
				t.Errorf("%d environments started, want at most the %d running when the context was cancelled", n, bootstrapConcurrency)
			}
		})
	})
	t.Run("passes ApplyPermissionsBoundaryToAllRoles to the template", func(t *testing.T) {
		tk, _, f := fakeToolkit(t)
		awsfake.NewCloudFormation(f, awsfake.CloudFormationOptions{})
		f.On("ListHookResults", awsfake.QueryResponse("ListHookResults", &cloudformation.ListHookResultsOutput{}))
		synctest.Test(t, func(t *testing.T) {
			p := BootstrapParameters{CloudFormationExecutionPolicies: []string{"arn:policy"}, CustomPermissionsBoundary: "my-boundary", ApplyPermissionsBoundaryToAllRoles: new(true)}
			if _, err := tk.Bootstrap(t.Context(), mustEnvironments(t, bootstrapEnv), BootstrapOptions{Parameters: ParametersWithExisting(p)}); err != nil {
				t.Fatal(err)
			}
			params := f.CallsTo("CreateChangeSet")[0].Params
			for i := 1; params.Get(fmt.Sprintf("Parameters.member.%d.ParameterKey", i)) != ""; i++ {
				if params.Get(fmt.Sprintf("Parameters.member.%d.ParameterKey", i)) == "ApplyPermissionsBoundaryToAllRoles" {
					if got := params.Get(fmt.Sprintf("Parameters.member.%d.ParameterValue", i)); got != "true" {
						t.Errorf("ApplyPermissionsBoundaryToAllRoles = %q, want \"true\"", got)
					}
					return
				}
			}
			t.Errorf("ApplyPermissionsBoundaryToAllRoles not sent: %v", params)
		})
	})
	t.Run("a legacy template is refused", func(t *testing.T) {
		tk, _, _ := fakeBootstrap(t)
		name := filepath.Join(t.TempDir(), "legacy.yaml")
		writeTestFile(t, name, "Resources: {}\n")
		_, err := tk.Bootstrap(t.Context(), mustEnvironments(t, bootstrapEnv), BootstrapOptions{TemplateFile: name})
		if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Code != "LegacyBootstrapNotSupported" {
			t.Errorf("Bootstrap() = %v, want LegacyBootstrapNotSupported", err)
		}
	})
}

func TestBootstrapEnvironmentsFromList(t *testing.T) {
	e, err := BootstrapEnvironmentsFromList("aws://123456789012/us-east-1", "unknown-account/unknown-region")
	if err != nil {
		t.Fatal(err)
	}
	want := []cloudassembly.Environment{
		{Name: "aws://123456789012/us-east-1", Account: "123456789012", Region: "us-east-1"},
		{Name: "unknown-account/unknown-region", Account: "unknown-account", Region: "unknown-region"},
	}
	if len(e.list) != len(want) || e.list[0] != want[0] || e.list[1] != want[1] {
		t.Errorf("environments = %+v, want %+v", e.list, want)
	}
	for _, bad := range []string{"aws://123456789012", "us-east-1", "aws://a/b/c"} {
		_, err := BootstrapEnvironmentsFromList(bad)
		if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Code != "InvalidEnvironmentFormat" {
			t.Errorf("BootstrapEnvironmentsFromList(%q) = %v, want InvalidEnvironmentFormat", bad, err)
		}
	}
}

func TestBootstrapEnvironmentsFromSource(t *testing.T) {
	tk, _, _ := fakeToolkit(t)
	src := FromAssemblyDirectory(writeStacks(t, testStack{name: "One"}, testStack{name: "Two"}), AssemblyDirectoryOptions{})
	envs, err := BootstrapEnvironmentsFromSource(src).environments(t.Context(), tk)
	if err != nil {
		t.Fatal(err)
	}
	// Both stacks are in one environment, which is bootstrapped once.
	if len(envs) != 1 || envs[0].Name != "aws://123456789012/bermuda-triangle-1" {
		t.Errorf("environments = %+v, want the stacks' one environment", envs)
	}
}

func TestBootstrapTemplate(t *testing.T) {
	b, err := LoadBootstrapTemplate("")
	if err != nil {
		t.Fatal(err)
	}
	for name, format := range map[string]func() (string, error){"YAML": b.YAML, "JSON": b.JSON} {
		out, err := format()
		if err != nil {
			t.Fatalf("%s() = %v", name, err)
		}
		v, err := cfntemplate.ParseYAML([]byte(out))
		if err != nil {
			t.Fatalf("%s() output doesn't parse: %v", name, err)
		}
		if !strings.Contains(out, "CdkBootstrapVersion") || v.(*cfntemplate.Object).Len() == 0 {
			t.Errorf("%s() = %.200s..., want the bootstrap template", name, out)
		}
	}
}
