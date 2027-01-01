// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package refactor

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/bootstrap"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
)

const (
	// pollingInterval is how long a wait leaves between reads of a refactor's status, as upstream's waiters do.
	pollingInterval = 6 * time.Second

	// minBootstrapVersion is the bootstrap version whose deploy role may refactor stacks.
	minBootstrapVersion = 28
)

// Executor moves resources between stacks with CloudFormation's stack refactors: the writing half of upstream's RefactoringContext.
type Executor struct {
	IO       *iohelper.Helper
	Provider *awsauth.Provider

	// Registry reads the bootstrap stack of each environment.
	Registry *bootstrap.Registry

	// RoleARN is the role to refactor with, as it is, its placeholders not replaced; empty means the deploy role the local stacks share.
	RoleARN string
}

// Execute moves c's mapped resources, giving the stacks the templates of definitions, and waits until the stacks have settled: upstream's execute.
// It does nothing when c has no mappings.
// It reports whether CloudFormation moved the resources, which it may have done when Execute fails: a stack may not settle after that.
//
// The refactor is created and executed through x.RoleARN, or the deploy role all of c's local stacks name, or the base credentials when none names one.
// As for any role, the base credentials are used, with a warning, when the role can't be assumed and they are for c's account.
//
// It fails with a [cdkerr.KindToolkit] error with Code "MultipleDeploymentRoles" when the local stacks' deploy roles differ, one without a role included, or "BootstrapVersionTooLow" when the environment's bootstrap version is below 28, whose deploy role can't refactor; a version that can't be read is let through.
// When CloudFormation can't create or execute the refactor, the error has no Code, and its message gives CloudFormation's statuses and reasons.
//
// The requests that create and execute the refactor are sent whole once begun, so when ctx is done the error says what was left running: it names the refactor and the status last read, and wraps ctx's error.
func (x *Executor) Execute(ctx context.Context, c *Context, definitions []types.StackDefinition) (moved bool, err error) {
	if len(c.mappings) == 0 {
		return false, nil
	}
	role, err := x.role(ctx, c)
	if err != nil {
		return false, err
	}
	cfg, _, err := x.Provider.ForEnvironment(ctx, c.env, awsauth.ForWriting, role)
	if err != nil {
		return false, err
	}
	if err := checkBootstrapVersion(ctx, x.Registry.For(c.env, cfg), c.env); err != nil {
		return false, err
	}
	cfn := cloudformation.NewFromConfig(cfg, awsauth.CloudFormationOptions)

	in := &cloudformation.CreateStackRefactorInput{StackDefinitions: definitions}
	for _, m := range c.mappings {
		in.ResourceMappings = append(in.ResourceMappings, types.ResourceMapping{Source: m.Source.cloudFormation(), Destination: m.Destination.cloudFormation()})
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	created, err := cfn.CreateStackRefactor(context.WithoutCancel(ctx), in)
	if err != nil {
		return false, err
	}
	id := aws.ToString(created.StackRefactorId)
	if err := waitForRefactor(ctx, cfn, id, creationProgress); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("stack refactor %s was created but not executed: %w", id, err)
	}
	if _, err := cfn.ExecuteStackRefactor(context.WithoutCancel(ctx), &cloudformation.ExecuteStackRefactorInput{StackRefactorId: aws.String(id)}); err != nil {
		return false, err
	}
	if err := waitForRefactor(ctx, cfn, id, executionProgress); err != nil {
		return false, err
	}

	// The refactor is complete a few seconds before its stacks are, and another operation can start on a stack only once it is.
	// The definitions name every stack the refactor updates, those none of whose resources move included.
	for _, d := range definitions {
		name := aws.ToString(d.StackName)
		if i := slices.IndexFunc(c.deployed, func(s *Stack) bool { return s.Name == name && s.ID != "" }); i >= 0 {
			name = c.deployed[i].ID
		}
		if _, err := cfnstack.Stabilize(ctx, x.IO, cfn, name, cfnstack.StabilizeOptions{}); err != nil {
			return true, fmt.Errorf("waiting for refactored stack %s: %w", aws.ToString(d.StackName), err)
		}
	}
	return true, nil
}

// role returns the role to refactor c's environment with, or nil for the base credentials: upstream's findRoleToAssume.
func (x *Executor) role(ctx context.Context, c *Context) (*awsauth.Role, error) {
	if x.RoleARN != "" {
		return &awsauth.Role{ARN: x.RoleARN}, nil
	}
	if len(c.local) == 0 {
		return nil, nil
	}
	arn := c.local[0].AssumeRoleARN
	if slices.ContainsFunc(c.local, func(s *Stack) bool { return s.AssumeRoleARN != arn }) {
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "MultipleDeploymentRoles", Msg: fmt.Sprintf("Multiple stacks in environment %s have different deployment role ARNs. Cannot proceed.", c.env.Name)}
	}
	if arn == "" {
		return nil, nil
	}
	arn, err := cloudassembly.ResolvePlaceholders(ctx, arn, awsauth.NewAccess(x.Provider, x.IO, x.Registry).Placeholders(c.env))
	if err != nil {
		return nil, err
	}
	return &awsauth.Role{ARN: arn}, nil
}

// checkBootstrapVersion fails when the bootstrap version of e, env's, is known to be too low to refactor with: upstream's checkBootstrapVersion.
func checkBootstrapVersion(ctx context.Context, e *bootstrap.Environment, env cloudassembly.Environment) error {
	info, err := e.Toolkit(ctx)
	if err != nil {
		return err
	}
	// A version that can't be read may still be enough.
	if version, err := info.Version(); err == nil && version < minBootstrapVersion {
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "BootstrapVersionTooLow", Msg: fmt.Sprintf("The CDK toolkit stack in environment %s doesn't support refactoring. Please run 'cdk bootstrap %s' to update it.", env.Name, env.Name)}
	}
	return nil
}

// progress is what a wait makes of a refactor's status.
type progress int

const (
	inProgress progress = iota
	succeeded
	failed
)

// creationProgress judges a refactor being created, and returns the status it judged.
func creationProgress(out *cloudformation.DescribeStackRefactorOutput) (progress, string) {
	switch s := out.Status; s {
	case types.StackRefactorStatusCreateComplete:
		return succeeded, string(s)
	case types.StackRefactorStatusCreateInProgress, "":
		return inProgress, string(s)
	default:
		return failed, string(s)
	}
}

// executionProgress judges a refactor being executed, and returns the execution status it judged.
func executionProgress(out *cloudformation.DescribeStackRefactorOutput) (progress, string) {
	switch s := out.ExecutionStatus; s {
	case types.StackRefactorExecutionStatusExecuteComplete:
		return succeeded, string(s)
	case types.StackRefactorExecutionStatusExecuteFailed, types.StackRefactorExecutionStatusRollbackComplete, types.StackRefactorExecutionStatusRollbackFailed, types.StackRefactorExecutionStatusObsolete:
		return failed, string(s)
	default:
		// A refactor read back as AVAILABLE is one whose execution hasn't started yet.
		return inProgress, string(s)
	}
}

// waitForRefactor reads the refactor's status, at once and then every [pollingInterval], until judge says it has succeeded or failed: upstream's waitUntilStackRefactorCreateComplete and waitUntilStackRefactorExecuteComplete.
func waitForRefactor(ctx context.Context, cfn *cloudformation.Client, id string, judge func(*cloudformation.DescribeStackRefactorOutput) (progress, string)) error {
	last := "not yet read"
	stopped := func() error {
		return fmt.Errorf("stopped waiting for stack refactor %s, %s; it continues in CloudFormation: %w", id, last, ctx.Err())
	}
	for {
		out, err := cfn.DescribeStackRefactor(ctx, &cloudformation.DescribeStackRefactorInput{StackRefactorId: aws.String(id)})
		if ctx.Err() != nil {
			return stopped()
		}
		if err != nil {
			return fmt.Errorf("reading the status of stack refactor %s, %s: %w", id, last, err)
		}
		p, status := judge(out)
		last = "last seen " + status
		switch p {
		case succeeded:
			return nil
		case failed:
			return &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: failureMessage(id, out)}
		}
		t := time.NewTimer(pollingInterval)
		select {
		case <-ctx.Done():
			t.Stop()
			return stopped()
		case <-t.C:
		}
	}
}

// failureMessage says why a refactor couldn't be created or executed, from its statuses and their reasons: upstream's formatError.
// A failed execution's status is given even without a reason.
func failureMessage(id string, out *cloudformation.DescribeStackRefactorOutput) string {
	unknown := fmt.Sprintf("Unknown error (Stack refactor ID: %s)", id)
	creation, execution := aws.ToString(out.StatusReason), aws.ToString(out.ExecutionStatusReason)
	if p, _ := executionProgress(out); p == failed && execution == "" {
		execution = unknown
	}
	var lines []string
	if creation != "" {
		lines = append(lines, fmt.Sprintf("Refactor creation: [%s] %s", out.Status, creation))
	}
	if execution != "" {
		lines = append(lines, fmt.Sprintf("Refactor execution: [%s] %s", out.ExecutionStatus, execution))
	}
	if len(lines) == 0 {
		return unknown
	}
	return strings.Join(lines, "\n")
}
