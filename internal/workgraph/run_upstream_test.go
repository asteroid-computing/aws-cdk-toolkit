// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package workgraph

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The tests of upstream's work-graph.test.ts, in testing/synctest bubbles, with upstream's 200 ms for a slow node.

const slow = 200 * time.Millisecond

// artifact is upstream's TestArtifact: a stack, or an asset as a build and a publish node.
type artifact struct {
	id        string
	asset     bool
	stackDeps []string
	assetDeps []string
	slow      bool
	fail      string // the error a stack's action fails with; for an asset, its build's when it contains "build", its publish's when it contains "publish"
}

// spec is how a node's test action behaves.
type spec struct {
	duration time.Duration
	fail     string
}

// addArtifacts adds the artifacts to g, as upstream's addTestArtifactsToGraph does, and returns how each node's action behaves.
func addArtifacts(t *testing.T, g *Graph, arts []artifact) map[string]spec {
	t.Helper()
	specs := map[string]spec{}
	dur := func(a artifact) time.Duration {
		if a.slow {
			return slow
		}
		return 0
	}
	deps := func(a artifact) []string {
		out := slices.Clone(a.stackDeps)
		for _, d := range a.assetDeps {
			out = append(out, d+"-publish")
		}
		return out
	}
	add := func(n Node, deps ...string) {
		if err := g.Add(n); err != nil {
			t.Fatal(err)
		}
		for _, d := range deps {
			g.AddDependency(n.Info().ID, d)
		}
	}
	for _, a := range arts {
		if !a.asset {
			add(&StackNode{NodeInfo: NodeInfo{ID: a.id}}, deps(a)...)
			specs[a.id] = spec{dur(a), a.fail}
			continue
		}
		build, publish := a.id+"-build", a.id+"-publish"
		add(&AssetBuildNode{NodeInfo: NodeInfo{ID: build}}, deps(a)...)
		add(&AssetPublishNode{NodeInfo: NodeInfo{ID: publish}}, build)
		s := spec{duration: dur(a)}
		if strings.Contains(a.fail, "build") {
			specs[build] = spec{s.duration, a.fail}
		} else {
			specs[build] = s
		}
		if strings.Contains(a.fail, "publish") {
			specs[publish] = spec{s.duration, a.fail}
		} else {
			specs[publish] = s
		}
	}
	return specs
}

// recorder runs nodes as their specs say and records the order they finish in.
// An action sleeps its duration, plus a nanosecond for each node started before it, so that actions that take as long finish in the order they started, as JavaScript's timers do.
type recorder struct {
	mu       sync.Mutex
	specs    map[string]spec
	started  map[string]int
	actioned []string
}

func newRecorder(t *testing.T, specs map[string]spec) *recorder {
	r := &recorder{specs: specs, started: map[string]int{}}
	startHook = func(n Node) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.started[n.Info().ID] = len(r.started)
	}
	t.Cleanup(func() { startHook = nil })
	return r
}

func (r *recorder) do(id string) error {
	r.mu.Lock()
	s, seq := r.specs[id], r.started[id]
	r.mu.Unlock()
	time.Sleep(s.duration + time.Duration(seq))
	if s.fail != "" {
		return errors.New(s.fail)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.actioned = append(r.actioned, id)
	return nil
}

func (r *recorder) actions() Actions[string] {
	return Actions[string]{
		Stack:        func(_ context.Context, n *StackNode) (string, error) { return n.ID, r.do(n.ID) },
		AssetBuild:   func(_ context.Context, n *AssetBuildNode) error { return r.do(n.ID) },
		AssetPublish: func(_ context.Context, n *AssetPublishNode) error { return r.do(n.ID) },
	}
}

func testIO() *iohelper.Helper {
	return iohelper.New(&toolkittest.Recorder{}, iohost.ActionDeploy)
}

func each(n int) Limits {
	return Limits{Stack: n, AssetBuild: n, AssetPublish: n, Total: n}
}

func stack(id string, deps ...string) artifact { return artifact{id: id, stackDeps: deps} }

func TestRunUpstreamSuccess(t *testing.T) {
	type tc struct {
		name        string
		concurrency int
		arts        []artifact
		want        []string
	}
	slowStack := func(a artifact) artifact { a.slow = true; return a }
	withAssets := func(a artifact, assets ...string) artifact { a.assetDeps = assets; return a }
	asset := func(id string, deps ...string) artifact { return artifact{id: id, asset: true, stackDeps: deps} }
	slowAsset := func(id string) artifact { return artifact{id: id, asset: true, slow: true} }
	var cases []tc
	for _, n := range []int{1, 2} {
		cases = append(cases,
			tc{"No Stacks", n, nil, nil},
			tc{"A", n, []artifact{stack("A")}, []string{"A"}},
			tc{"A -> B", n, []artifact{stack("A"), stack("B", "A")}, []string{"A", "B"}},
			tc{"[unsorted] A -> B", n, []artifact{stack("B", "A"), stack("A")}, []string{"A", "B"}},
			tc{"A -> B -> C", n, []artifact{stack("A"), stack("B", "A"), stack("C", "B")}, []string{"A", "B", "C"}},
			tc{"A -> B, A -> C", n, []artifact{stack("A"), stack("B", "A"), stack("C", "A")}, []string{"A", "B", "C"}},
			tc{"A -> B, C -> D", n, []artifact{stack("A"), stack("B", "A"), stack("C"), stack("D", "C")}, []string{"A", "C", "B", "D"}},
			tc{"A -> a", n, []artifact{withAssets(stack("A"), "a"), asset("a")}, []string{"a-build", "a-publish", "A"}},
			tc{"A -> a, B -> b", n, []artifact{withAssets(stack("A"), "a"), withAssets(stack("B"), "b"), asset("a"), asset("b")}, []string{"a-build", "b-build", "a-publish", "b-publish", "A", "B"}},
			tc{"A, B -> b -> A", n, []artifact{stack("A"), withAssets(stack("B"), "b"), asset("b", "A")}, []string{"A", "b-build", "b-publish", "B"}},
		)
	}
	cases = append(cases,
		tc{"A, B", 1, []artifact{stack("A"), stack("B")}, []string{"A", "B"}},
		tc{"A (slow), B", 1, []artifact{slowStack(stack("A")), stack("B")}, []string{"A", "B"}},
		tc{"A (slow) -> B, C -> D", 1, []artifact{slowStack(stack("A")), stack("B", "A"), stack("C"), stack("D", "C")}, []string{"A", "C", "B", "D"}},
		tc{"A -> [a, B]", 1, []artifact{withAssets(stack("A", "B"), "a"), stack("B"), slowAsset("a")}, []string{"B", "a-build", "a-publish", "A"}},
		tc{"A, B", 2, []artifact{stack("A"), stack("B")}, []string{"A", "B"}},
		tc{"A (slow), B", 2, []artifact{slowStack(stack("A")), stack("B")}, []string{"B", "A"}},
		tc{"A (slow) -> B, C -> D", 2, []artifact{slowStack(stack("A")), stack("B", "A"), stack("C"), stack("D", "C")}, []string{"C", "D", "A", "B"}},
		tc{"A -> B, A not selected", 1, []artifact{stack("B", "A")}, []string{"B"}},
		tc{"A -> [a, B (slow)]", 2, []artifact{withAssets(stack("A", "B"), "a"), slowStack(stack("B")), asset("a")}, []string{"a-build", "a-publish", "B", "A"}},
		tc{"A (slow), B -> [b, c], b -> A", 2, []artifact{slowStack(stack("A")), withAssets(stack("B"), "b", "c"), asset("b", "A"), asset("c")}, []string{"c-build", "c-publish", "A", "b-build", "b-publish", "B"}},
	)
	for _, c := range cases {
		t.Run(c.name+"/concurrency "+string(rune('0'+c.concurrency)), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := New()
				r := newRecorder(t, addArtifacts(t, g, c.arts))
				if _, err := Run(t.Context(), testIO(), g, each(c.concurrency), r.actions()); err != nil {
					t.Fatalf("Run() = %v", err)
				}
				if !slices.Equal(r.actioned, c.want) {
					t.Errorf("actioned %v, want %v", r.actioned, c.want)
				}
			})
		})
	}
}

func TestRunUpstreamFailure(t *testing.T) {
	type tc struct {
		name        string
		concurrency int
		arts        []artifact
		wantErr     string
		want        []string
	}
	failing := func(a artifact, msg string) artifact { a.fail = msg; return a }
	withAssets := func(a artifact, assets ...string) artifact { a.assetDeps = assets; return a }
	asset := func(id, fail string) artifact { return artifact{id: id, asset: true, fail: fail} }
	slowFailing := func(id, msg string) artifact { return artifact{id: id, fail: msg, slow: true} }
	cases := []tc{
		{"A (error)", 1, []artifact{failing(stack("A"), "A")}, "A", nil},
		{"A (error), B", 1, []artifact{failing(stack("A"), "A"), stack("B")}, "A", nil},
		{"A, B (error)", 1, []artifact{stack("A"), failing(stack("B"), "B")}, "B", []string{"A"}},
		{"A (error) -> B", 1, []artifact{failing(stack("A"), "A"), stack("B", "A")}, "A", nil},
		{"[unsorted] A (error) -> B", 1, []artifact{stack("B", "A"), failing(stack("A"), "A")}, "A", nil},
		{"A (error) -> B, C -> D", 1, []artifact{failing(stack("A"), "A"), stack("B", "A"), stack("C"), stack("D", "C")}, "A", nil},
		{"A -> B, C (error) -> D", 1, []artifact{stack("A"), stack("B", "A"), slowFailing("C", "C"), stack("D", "C")}, "C", []string{"A"}},
		{"A -> b (asset build error)", 1, []artifact{withAssets(stack("A"), "b"), asset("b", "build-b")}, "build-b", nil},
		{"A -> b (asset publish error)", 1, []artifact{withAssets(stack("A"), "b"), asset("b", "publish-b")}, "publish-b", []string{"b-build"}},
		{"A (error)", 2, []artifact{failing(stack("A"), "A")}, "A", nil},
		{"A (error), B", 2, []artifact{failing(stack("A"), "A"), stack("B")}, "A", []string{"B"}},
		{"A, B (error)", 2, []artifact{stack("A"), failing(stack("B"), "B")}, "B", []string{"A"}},
		{"A (error) -> B", 2, []artifact{failing(stack("A"), "A"), stack("B", "A")}, "A", nil},
		{"[unsorted] A (error) -> B", 2, []artifact{stack("B", "A"), failing(stack("A"), "A")}, "A", nil},
		{"A (error) -> B, C -> D", 2, []artifact{failing(stack("A"), "A"), stack("B", "A"), stack("C"), stack("D", "C")}, "A", []string{"C"}},
		{"A -> B, C (error) -> D", 2, []artifact{stack("A"), stack("B", "A"), slowFailing("C", "C"), stack("D", "C")}, "C", []string{"A", "B"}},
		{"A -> b (asset build error), C", 2, []artifact{withAssets(stack("A"), "b"), asset("b", "build-b"), stack("C")}, "build-b", []string{"C"}},
		{"A -> b (asset publish error), C", 2, []artifact{withAssets(stack("A"), "b"), asset("b", "publish-b"), stack("C")}, "publish-b", []string{"b-build", "C"}},
	}
	for _, c := range cases {
		t.Run(c.name+"/concurrency "+string(rune('0'+c.concurrency)), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := New()
				r := newRecorder(t, addArtifacts(t, g, c.arts))
				if _, err := Run(t.Context(), testIO(), g, each(c.concurrency), r.actions()); err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Errorf("Run() = %v, want %q", err, c.wantErr)
				}
				if !slices.Equal(r.actioned, c.want) {
					t.Errorf("actioned %v, want %v", r.actioned, c.want)
				}
			})
		})
	}
}

func TestRunUpstreamCycles(t *testing.T) {
	cases := []struct {
		name string
		arts []artifact
		want string
	}{
		{"A -> A", []artifact{stack("A", "A")}, "A -> A"},
		{"A -> B, B -> A", []artifact{stack("A", "B"), stack("B", "A")}, "A -> B -> A"},
		{"A, B -> C, C -> D, D -> B", []artifact{stack("A"), stack("B", "C"), stack("C", "D"), stack("D", "B")}, "B -> C -> D -> B"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := New()
				r := newRecorder(t, addArtifacts(t, g, c.arts))
				_, err := Run(t.Context(), testIO(), g, each(1), r.actions())
				if err == nil || !regexp.MustCompile("Unable to make progress.*"+regexp.QuoteMeta(c.want)).MatchString(err.Error()) {
					t.Errorf("Run() = %v, want the cycle %s", err, c.want)
				}
			})
		})
	}
}
