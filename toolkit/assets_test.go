// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/bootstrap"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/workgraph"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The tests of assetSteps itself, which deploy's asset publishing inherits with it (H.5-D3).

// newTestSteps returns the asset steps of a publish-assets action of e's toolkit.
func newTestSteps(t *testing.T, e *publishEnv) *assetSteps {
	t.Helper()
	io := iohelper.New(e.tk.host, iohost.ActionPublishAssets)
	p, err := e.tk.awsProvider(t.Context(), io)
	if err != nil {
		t.Fatal(err)
	}
	registry := bootstrap.NewRegistry("", io)
	return newAssetSteps(io, awsauth.NewAccess(p, io, registry), registry)
}

// graphOf returns the work graph of every stack of the assembly in dir.
func graphOf(t *testing.T, dir string) *workgraph.Graph {
	t.Helper()
	a, err := cloudassembly.Load(dir, cloudassembly.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	g, err := workgraph.Build(a.Stacks(), workgraph.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestAssetStepsEntry(t *testing.T) {
	e := newPublishEnv(t)
	s := newTestSteps(t, e)
	var n *workgraph.AssetPublishNode
	for node := range graphOf(t, fixtures.CloudAssembly(t, "cross-stack-references")).Nodes() {
		if p, ok := node.(*workgraph.AssetPublishNode); ok && p.ParentStack.HierarchicalID() == "Consumer" {
			n = p
		}
	}
	if n == nil || n.ParentStack.StackName == n.ParentStack.DisplayName {
		t.Fatal("no asset of the Consumer stack, whose name differs from its display name")
	}
	got, err := s.entry(t.Context(), n.Manifest, n.Entry, n.ParentStack)
	if err != nil {
		t.Fatal(err)
	}
	// The stack's name, not its display name, starts the publisher's messages, as upstream's stackName does.
	if got.Dir != filepath.Dir(n.Manifest.File) || got.Asset != n.Entry || got.Env != cloudassembly.MakeEnvironment("123456789012", "us-east-1") || got.StackName != "consumer-with-its-own-name" || got.Manifest != n.Manifest.File {
		t.Errorf("entry = %+v", got)
	}
}

func TestAssetStepsCacheDoesNotKeepFailures(t *testing.T) {
	var c cache[int]
	calls := 0
	lookup := func(v int, err error) func() (int, error) {
		return func() (int, error) {
			calls++
			return v, err
		}
	}
	if _, err := c.get("k", lookup(1, errors.New("failed"))); err == nil {
		t.Fatal("get() = nil error, want the lookup's")
	}
	if v, err := c.get("k", lookup(2, nil)); v != 2 || err != nil {
		t.Errorf("get() after a failure = %d, %v; want 2 from a new lookup", v, err)
	}
	if v, err := c.get("k", lookup(3, nil)); v != 2 || err != nil || calls != 2 {
		t.Errorf("get() = %d, %v after %d lookups; want 2, kept, after 2", v, err, calls)
	}
}

func TestAssetStepsSpans(t *testing.T) {
	e := newPublishEnv(t)
	s := newTestSteps(t, e)
	g := graphOf(t, fixtures.CloudAssembly(t, "stack-with-asset"))
	for node := range g.Nodes() {
		var err error
		switch n := node.(type) {
		case *workgraph.AssetBuildNode:
			err = s.build(t.Context(), n)
		case *workgraph.AssetPublishNode:
			err = s.publish(t.Context(), n, false)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		start, end string
		asset      func(iohost.Message) (cloudassembly.AssetEntry, bool)
		want       func(workgraph.Node) (cloudassembly.AssetEntry, bool)
	}{
		{
			iohost.ToolkitI5210.ID, iohost.ToolkitI5211.ID,
			func(m iohost.Message) (cloudassembly.AssetEntry, bool) {
				d, ok := iohost.ToolkitI5210.Data(m)
				return d.Asset, ok
			},
			func(n workgraph.Node) (cloudassembly.AssetEntry, bool) {
				b, ok := n.(*workgraph.AssetBuildNode)
				if !ok {
					return nil, false
				}
				return b.Entry, true
			},
		},
		{
			iohost.ToolkitI5220.ID, iohost.ToolkitI5221.ID,
			func(m iohost.Message) (cloudassembly.AssetEntry, bool) {
				d, ok := iohost.ToolkitI5220.Data(m)
				return d.Asset, ok
			},
			func(n workgraph.Node) (cloudassembly.AssetEntry, bool) {
				p, ok := n.(*workgraph.AssetPublishNode)
				if !ok {
					return nil, false
				}
				return p.Entry, true
			},
		},
	} {
		var want []cloudassembly.AssetEntry
		for n := range g.Nodes() {
			if a, ok := tc.want(n); ok {
				want = append(want, a)
			}
		}
		starts := e.rec.WithCode(tc.start)
		if len(starts) != len(want) || len(e.rec.WithCode(tc.end)) != len(want) {
			t.Errorf("%d %s and %d %s messages, want %d of each", len(starts), tc.start, len(e.rec.WithCode(tc.end)), tc.end, len(want))
			continue
		}
		for i, m := range starts {
			if a, ok := tc.asset(m); !ok || a != want[i] {
				t.Errorf("%s payload asset = %v, want %v", tc.start, a, want[i])
			}
		}
	}
	for _, m := range e.rec.WithCode(iohost.AssetsI5270.ID) {
		if !strings.HasPrefix(m.Text, "Stack1: start: ") {
			t.Errorf("publisher message %q, want it to start with the stack's name", m.Text)
		}
	}
	// The version check and the cross-account rule both read through the deploy role for reading, as upstream's accessStackForReadOnlyStackOperations does, so it is assumed once.
	deploy := 0
	for _, c := range e.f.CallsTo("AssumeRole") {
		if strings.Contains(c.Params.Get("RoleArn"), "deploy-role") {
			deploy++
		}
	}
	if deploy != 1 {
		t.Errorf("the deploy role was assumed %d times, want once", deploy)
	}
}

// The cross-account rule is read once per environment, through the first stack's deploy role, as upstream caches it, so a second stack in the environment with a deploy role of its own doesn't assume it.
func TestAssetStepsCrossAccountOncePerEnvironment(t *testing.T) {
	e := newPublishEnv(t)
	const other = "arn:aws:iam::11111:role/other-deploy-role"
	e.f.RegisterRole("11111", other)
	a, err := cloudassembly.Load(writeAssembly(t,
		handStack{id: "A", resources: handles("R"), props: map[string]any{"assumeRoleArn": "arn:${AWS::Partition}:iam::${AWS::AccountId}:role/cdk-hnb659fds-deploy-role-${AWS::AccountId}-${AWS::Region}"}},
		handStack{id: "B", resources: handles("R"), props: map[string]any{"assumeRoleArn": other}},
	), cloudassembly.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s := newTestSteps(t, e)
	env := cloudassembly.MakeEnvironment("11111", "eu-west-3")
	for _, stack := range a.Stacks() {
		allow, err := s.allowCrossAccount(t.Context(), stack, env)
		if err != nil || !allow {
			t.Fatalf("allowCrossAccount(%s) = %v, %v; want true, as there is no toolkit stack", stack.DisplayName, allow, err)
		}
	}
	for _, c := range e.f.CallsTo("AssumeRole") {
		if c.Params.Get("RoleArn") == other {
			t.Errorf("the second stack's deploy role was assumed")
		}
	}
}
