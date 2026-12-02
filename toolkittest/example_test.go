// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package toolkittest_test

import (
	"context"
	"fmt"
	"log"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkit"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// A Recorder keeps every message a toolkit sends, so that a test can check what an action reported.
func ExampleRecorder() {
	rec := &toolkittest.Recorder{}
	tk, err := toolkit.New(toolkit.Options{Host: rec})
	if err != nil {
		log.Fatal(err)
	}

	src := toolkit.FromAssemblyDirectory("../toolkit/testdata/example/cdk.out", toolkit.AssemblyDirectoryOptions{})
	if _, err := tk.List(context.Background(), src, toolkit.ListOptions{}); err != nil {
		log.Fatal(err)
	}

	for _, msg := range rec.WithCode(iohost.ToolkitI2901.ID) {
		fmt.Println(msg.Code)
		fmt.Println(msg.Text)
	}
	// Output:
	// CDK_TOOLKIT_I2901
	// Network
	// Service
}

// A Recorder answers a request from its canned responses, by code, and accepts the request's default when it has none.
// Here a test declines a deployment that its toolkit would otherwise approve.
func ExampleRecorder_Request() {
	rec := &toolkittest.Recorder{Responses: map[string]any{iohost.ToolkitI5060.ID: false}}

	req := iohost.ToolkitI5060.Req("Do you wish to deploy these changes?", iohost.DeployConfirmationRequest{})
	approved, err := rec.Request(context.Background(), req)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(approved, len(rec.Requests()))
	// Output:
	// false 1
}
