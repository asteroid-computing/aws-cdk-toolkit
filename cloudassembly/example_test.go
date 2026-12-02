// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cloudassembly_test

import (
	"fmt"
	"log"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
)

// SelectStacks chooses stacks by strategy and by patterns matched against each stack's hierarchical ID, and an expansion adds the stacks the selection depends on.
func ExampleAssembly_SelectStacks() {
	asm, err := cloudassembly.Load("../toolkit/testdata/example/cdk.out", cloudassembly.LoadOptions{})
	if err != nil {
		log.Fatal(err)
	}

	sel, err := asm.SelectStacks(cloudassembly.Selector{
		Strategy: cloudassembly.StrategyPatternMustMatch,
		Patterns: []string{"Service"},
		Expand:   cloudassembly.ExpandUpstream,
	}, cloudassembly.SelectOptions{})
	if err != nil {
		log.Fatal(err)
	}
	for _, s := range sel.Stacks {
		fmt.Println(s.HierarchicalID())
	}
	fmt.Println("added:", sel.Added)
	// Output:
	// Network
	// Service
	// added: [Network]
}
