// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package deploy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"uuid"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/stackevents"
)

// DestroyOptions are the options for [Destroy], resolved by the caller, as G.1-D2 has a deployment's (G.8-D2).
type DestroyOptions struct {
	// CFN is the CloudFormation client of the stack's environment, with the credentials to delete it.
	CFN CloudFormation

	// IO is where the deletion sends its messages.
	IO *iohelper.Helper

	// Artifact is the stack's cloud assembly artifact, whose metadata names each event's construct; it may be nil.
	Artifact *cloudassembly.Stack

	// Name is the name the stack is deployed as.
	Name string

	// RoleARN is the role CloudFormation deletes the stack with, its placeholders replaced; empty leaves it out, so that the stack's role is used.
	RoleARN string

	// Express deletes the stack in express mode.
	Express bool

	// PollingInterval is how long to wait between reads of the stack's events, and of its status; zero means each one's default, 2 s and 5 s.
	PollingInterval time.Duration
}

// Destroyed is a stack [Destroy] deleted, or found not to exist: upstream's DestroyStackResult.
type Destroyed struct {
	// StackARN is the stack's ARN, or empty when the stack didn't exist.
	StackARN string

	// StabilizingResources are the resources that express mode reported deleted while they were still tearing down.
	StabilizingResources []stackevents.StabilizingResource
}

// Destroy deletes the stack and waits for it to go: upstream's destroyStack (G.8).
// The caller has accessed the environment for mutation and resolved the role, as upstream's Deployments.destroyStack does first.
//
// A stack that doesn't exist isn't touched, and the result has no ARN.
// One that does, REVIEW_IN_PROGRESS included, is deleted by its ARN, its events monitored from the local clock's time before the request, as upstream's are.
//
// A deletion that fails, leaving the stack DELETE_FAILED or in any other status but deleted, fails with a [cdkerr.KindDeployment] error with upstream's message, the resources' failures appended, and DeploymentCode the root cause's error code, or "StackDestroyFailed".
// Any other error is returned as it is, where upstream wraps every error as a failed deletion (G.8-D3): a refused DeleteStack, such as for a stack with termination protection, is the API's error, which errors.As finds as a smithy.APIError, and a cancelled wait wraps ctx's error, with the deletion left running in CloudFormation (G.10-D1).
// The request is sent whole once begun (G.10-D4).
func Destroy(ctx context.Context, opts DestroyOptions) (*Destroyed, error) {
	stack, err := cfnstack.Lookup(ctx, opts.CFN, opts.Name, false)
	if err != nil {
		return nil, err
	}
	if !stack.Exists() {
		return &Destroyed{}, nil
	}
	stackARN, _ := stack.StackID()
	m := stackevents.NewMonitor(opts.CFN, opts.IO, stackevents.MonitorOptions{Stack: opts.Artifact, StackARN: stackARN, Since: time.Now(), PollingInterval: opts.PollingInterval})
	if err := m.Start(ctx); err != nil {
		return nil, err
	}
	failure, err := deleteAndWait(ctx, opts, stackARN)
	// The monitor is stopped before the error is built, so that its result has every event (G.4-D5).
	res, stopErr := m.Stop(ctx)
	if err != nil {
		return nil, err
	}
	if failure != "" {
		code := "StackDestroyFailed"
		if res.Errors != nil {
			if messages := res.Errors.Messages(); len(messages) > 0 {
				failure += ": " + strings.Join(messages, ", ")
			}
			code = cmp.Or(res.Errors.RootCauseErrorCode(), code)
		}
		return nil, deploymentError(failure, code)
	}
	if stopErr != nil {
		return nil, stopErr
	}
	return &Destroyed{StackARN: stackARN, StabilizingResources: res.StabilizingResources}, nil
}

// deleteAndWait deletes the stack and waits for it, and returns the message of a deletion that failed, or the error of a request or wait that couldn't finish.
func deleteAndWait(ctx context.Context, opts DestroyOptions, stackARN string) (failure string, err error) {
	mode := types.DeploymentConfigModeStandard
	if opts.Express {
		mode = types.DeploymentConfigModeExpress
	}
	startCtx, err := startContext(ctx)
	if err != nil {
		return "", err
	}
	if _, err := opts.CFN.DeleteStack(startCtx, &cloudformation.DeleteStackInput{StackName: aws.String(stackARN), RoleARN: optional(opts.RoleARN), ClientRequestToken: aws.String(uuid.NewV4().String()), DeploymentConfig: &types.DeploymentConfig{Mode: mode}}); err != nil {
		return "", err
	}
	left, err := cfnstack.WaitForDelete(ctx, opts.IO, opts.CFN, stackARN, opts.PollingInterval)
	if e, ok := errors.AsType[*cdkerr.Error](err); ok && e.Code == "StackDeleteFailed" {
		return e.Msg, nil
	}
	if err != nil {
		return "", err
	}
	if left != nil && left.Status().Name != "DELETE_COMPLETE" {
		return fmt.Sprintf("Failed to destroy %s: %s", opts.Name, left.Status()), nil
	}
	return "", nil
}
