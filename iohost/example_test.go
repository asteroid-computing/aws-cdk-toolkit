// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package iohost_test

import (
	"context"
	"fmt"
	"log"
	"sync"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkit"
)

// stackCounter is a host that matches messages on their codes, and takes each payload as the type its code names.
// It is safe for concurrent use, as a Host must be.
type stackCounter struct {
	mu     sync.Mutex
	listed int
}

func (h *stackCounter) Notify(_ context.Context, msg iohost.Message) error {
	if list, ok := iohost.ToolkitI2901.Data(msg); ok {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.listed += len(list.Stacks)
	}
	return nil
}

// Request answers nothing, which accepts the request's default.
func (h *stackCounter) Request(context.Context, iohost.Request) (any, error) {
	return nil, nil
}

// A host matches a message on its code, never on its text or its level, and reads its payload through the code.
func ExampleHost() {
	h := &stackCounter{}
	tk, err := toolkit.New(toolkit.Options{Host: h})
	if err != nil {
		log.Fatal(err)
	}

	src := toolkit.FromAssemblyDirectory("../toolkit/testdata/example/cdk.out", toolkit.AssemblyDirectoryOptions{})
	if _, err := tk.List(context.Background(), src, toolkit.ListOptions{}); err != nil {
		log.Fatal(err)
	}
	fmt.Println("stacks listed:", h.listed)
	// Output:
	// stacks listed: 2
}

// A request carries the response the toolkit uses when its host gives none.
// A host answers with a value of the default's type, such as false to decline a deployment.
func ExampleRequest() {
	req := iohost.ToolkitI5060.Req("Do you wish to deploy these changes?", iohost.DeployConfirmationRequest{})
	fmt.Println(req.Default, req.DefaultNote())
	// Output:
	// true (auto-confirmed)
}
