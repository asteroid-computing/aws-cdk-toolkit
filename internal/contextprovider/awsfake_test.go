// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package contextprovider

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"sync"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
	"github.com/aws/aws-sdk-go-v2/aws"
)

// awsFake is the AWS fake, which also implements AWS by handing out a configuration that points the clients at it.
type awsFake struct {
	*awsfake.Server
	t *testing.T

	mu sync.Mutex
	// role is the lookup role of the last Config call.
	role LookupRole
}

func newAWSFake(t *testing.T) *awsFake {
	return &awsFake{Server: awsfake.New(t), t: t}
}

func (f *awsFake) ResolveEnvironment(_ context.Context, env cloudassembly.Environment) (cloudassembly.Environment, error) {
	return env, nil
}

func (f *awsFake) Partition(context.Context, cloudassembly.Environment) (string, error) {
	return "aws", nil
}

func (f *awsFake) Config(_ context.Context, env cloudassembly.Environment, role LookupRole) (aws.Config, error) {
	f.mu.Lock()
	f.role = role
	f.mu.Unlock()
	return f.ConfigFor(env.Region), nil
}

// value asks p for the value of a query with props, in account 123456789012 and region us-east-1, through the fake.
func (f *awsFake) value(p Provider, props string) (any, error) {
	f.t.Helper()
	q := Query{
		Key:         "key",
		Props:       []byte(props),
		Environment: cloudassembly.MakeEnvironment("123456789012", "us-east-1"),
		Messages:    Messages{io: iohelper.New(&toolkittest.Recorder{}, iohost.ActionSynth), provider: "test"},
		aws:         f,
	}
	return p.Value(f.t.Context(), q)
}

// wantValue checks that p answers the query with props with the value that encodes as want, in the same key order.
func (f *awsFake) wantValue(p Provider, props, want string) {
	f.t.Helper()
	v, err := f.value(p, props)
	if err != nil {
		f.t.Fatalf("lookup failed: %v", err)
	}
	got, err := json.Marshal(v)
	if err != nil {
		f.t.Fatal(err)
	}
	compact := jsontext.Value(want)
	if err := compact.Compact(); err != nil {
		f.t.Fatalf("want: %v", err)
	}
	if string(got) != string(compact) {
		f.t.Errorf("value =\n%s\nwant\n%s", got, compact)
	}
}
