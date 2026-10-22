// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package bootstrap

import (
	"context"
	"fmt"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
)

// ToolkitInfo is an environment's toolkit stack, or the fact that it wasn't found: upstream's ToolkitInfo.
// A toolkit stack that wasn't found isn't an error until something needs it: then its methods fail with the reason.
type ToolkitInfo struct {
	// StackName is the toolkit stack's name.
	StackName string

	stack    *cfnstack.Stack // nil when not found
	notFound string          // why, when not found
}

// Found reports whether the toolkit stack was found.
func (i *ToolkitInfo) Found() bool {
	return i.stack != nil
}

// Stack returns the toolkit stack.
func (i *ToolkitInfo) Stack() (*cfnstack.Stack, error) {
	if err := i.requireFound(); err != nil {
		return nil, err
	}
	return i.stack, nil
}

// BucketName returns the name of the staging bucket, from the BucketName output.
func (i *ToolkitInfo) BucketName() (string, error) {
	return i.requireOutput(outputBucketName)
}

// BucketURL returns the staging bucket's URL, https:// and the BucketDomainName output.
func (i *ToolkitInfo) BucketURL() (string, error) {
	d, err := i.requireOutput(outputBucketDomainName)
	if err != nil {
		return "", err
	}
	return "https://" + d, nil
}

// RepositoryName returns the name of the container image repository, from the ImageRepositoryName output.
func (i *ToolkitInfo) RepositoryName() (string, error) {
	return i.requireOutput(outputRepositoryName)
}

// Version returns the bootstrap version, from the BootstrapVersion output, read as parseInt reads it: 0 when there is no such output.
// It fails with Code "InvalidBootstrapVersion" when the output isn't a number.
func (i *ToolkitInfo) Version() (int, error) {
	v, ok, err := i.version()
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "InvalidBootstrapVersion", Msg: fmt.Sprintf("Invalid BootstrapVersion value: %s", i.stack.Outputs()[outputVersion])}
	}
	return v, nil
}

// version returns the bootstrap version, and false when the output isn't a number, which upstream reads as NaN.
func (i *ToolkitInfo) version() (int, bool, error) {
	if err := i.requireFound(); err != nil {
		return 0, false, err
	}
	out, ok := i.stack.Outputs()[outputVersion]
	if !ok {
		out = "0"
	}
	v, ok := parseInt(out)
	return v, ok, nil
}

// Variant returns the bootstrap variant, from the BootstrapVariant parameter, or [DefaultVariant] when there is no such parameter.
func (i *ToolkitInfo) Variant() (string, error) {
	if err := i.requireFound(); err != nil {
		return "", err
	}
	if v, ok := i.stack.Parameters()[parameterVariant]; ok {
		return v, nil
	}
	return DefaultVariant, nil
}

func (i *ToolkitInfo) requireFound() error {
	if i.stack == nil {
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "BootstrapStackNotFound", Msg: i.notFound}
	}
	return nil
}

func (i *ToolkitInfo) requireOutput(name string) (string, error) {
	if err := i.requireFound(); err != nil {
		return "", err
	}
	v, ok := i.stack.Outputs()[name]
	if !ok {
		return "", &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "MissingBootstrapStackOutput", Msg: fmt.Sprintf("The CDK toolkit stack (%s) does not have an output named %s. Use 'cdk bootstrap' to correct this.", i.StackName, name)}
	}
	return v, nil
}

// Toolkit returns the environment's toolkit stack, waiting for any operation on it to finish, as upstream's ToolkitInfo.lookup does.
// It looks the stack up once per environment in the registry, and returns the same result after that, found or not.
//
// A stack that doesn't exist, or whose creation failed, is not found.
// So is one that couldn't be looked up, whose error is kept for the methods that need the stack; but when ctx is done, Toolkit returns the error, and keeps nothing.
func (e *Environment) Toolkit(ctx context.Context) (*ToolkitInfo, error) {
	e.cache.toolkitMu.Lock()
	defer e.cache.toolkitMu.Unlock()
	if e.cache.toolkit != nil {
		return e.cache.toolkit, nil
	}
	info, err := e.lookupToolkit(ctx)
	if err != nil {
		return nil, err
	}
	e.cache.toolkit = info
	return info, nil
}

func (e *Environment) lookupToolkit(ctx context.Context) (*ToolkitInfo, error) {
	name := e.stackName
	s, err := cfnstack.Stabilize(ctx, e.io, e.cfn, name, cfnstack.StabilizeOptions{})
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		return &ToolkitInfo{StackName: name, notFound: fmt.Sprintf("This deployment requires a bootstrap stack with a known name, but during its lookup the following error occurred: %s; pass '--toolkit-stack-name' or switch to using the 'DefaultStackSynthesizer' (see https://docs.aws.amazon.com/cdk/latest/guide/bootstrapping.html)", err)}, nil
	}
	if s == nil {
		if err := e.io.Debugf(ctx, "The environment %s doesn't have the CDK toolkit stack (%s) installed. Use %s to setup your environment for use with the toolkit.", e.env.Name, name, `cdk bootstrap "`+e.env.Name+`"`); err != nil {
			return nil, err
		}
		return notFound(name), nil
	}
	if s.Status().IsCreationFailure() {
		if err := e.io.Debugf(ctx, "The environment %s has a CDK toolkit stack (%s) that failed to create. Use %s to try provisioning it again.", e.env.Name, name, `cdk bootstrap "`+e.env.Name+`"`); err != nil {
			return nil, err
		}
		return notFound(name), nil
	}
	return &ToolkitInfo{StackName: name, stack: s}, nil
}

// notFound returns the toolkit stack named name, not found.
func notFound(name string) *ToolkitInfo {
	return &ToolkitInfo{StackName: name, notFound: "This deployment requires a bootstrap stack with a known name; pass '--toolkit-stack-name' or switch to using the 'DefaultStackSynthesizer' (see https://docs.aws.amazon.com/cdk/latest/guide/bootstrapping.html)"}
}
