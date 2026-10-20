// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cdkerr_test

import (
	"errors"
	"fmt"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// deploy stands in for a toolkit action that fails because its environment is not bootstrapped.
func deploy() error {
	err := &cdkerr.Error{
		Kind:        cdkerr.KindBootstrap,
		Code:        "BootstrapStackNotFound",
		Msg:         "environment aws://123456789012/eu-west-2 is not bootstrapped",
		Environment: &cdkerr.Environment{Account: "123456789012", Region: "eu-west-2"},
	}
	return fmt.Errorf("deploying MyStack: %w", err)
}

// Test for a category with errors.Is, then reach the details with errors.As.
func Example() {
	err := deploy()
	if errors.Is(err, cdkerr.ErrBootstrap) {
		var e *cdkerr.Error
		errors.As(err, &e)
		fmt.Println(e.Code)
		fmt.Println("bootstrap", e.Environment.Account, e.Environment.Region)
	}
	// Output:
	// BootstrapStackNotFound
	// bootstrap 123456789012 eu-west-2
}
