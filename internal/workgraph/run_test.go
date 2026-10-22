// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package workgraph

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// Tests of what I.1 adds to upstream's: the limits, the order, the refusals, failure and cancellation (I.1-D8).

func mustAdd(t *testing.T, g *Graph, nodes ...Node) {
	t.Helper()
	if err := g.Add(nodes...); err != nil {
		t.Fatal(err)
	}
}

// wideGraph returns a graph of n stacks, each with its own asset's build and publish, and a few chains between the stacks.
func wideGraph(t *testing.T, n int) *Graph {
	g := New()
	for i := range n {
		s, b, p := fmt.Sprintf("S%d", i), fmt.Sprintf("b%d", i), fmt.Sprintf("p%d", i)
		mustAdd(t, g, &StackNode{NodeInfo: NodeInfo{ID: s, Priority: PriorityStack}}, &AssetBuildNode{NodeInfo: NodeInfo{ID: b, Priority: PriorityAssetBuild}}, &AssetPublishNode{NodeInfo: NodeInfo{ID: p, Priority: PriorityAssetPublish}})
		g.AddDependency(p, b)
		g.AddDependency(s, p)
		if i%3 == 2 {
			g.AddDependency(s, fmt.Sprintf("S%d", i-1))
		}
	}
	return g
}

func TestRunNeverExceedsLimits(t *testing.T) {
	for _, limits := range []Limits{{1, 1, 1, 0}, {2, 1, 8, 0}, {3, 2, 4, 5}, {4, 4, 4, 4}, {8, 8, 8, 0}} {
		t.Run(fmt.Sprintf("%+v", limits), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var mu sync.Mutex
				var running, peak [numKinds]int
				total, peakTotal := 0, 0
				work := func(k kind, i int) {
					mu.Lock()
					running[k]++
					total++
					peak[k] = max(peak[k], running[k])
					peakTotal = max(peakTotal, total)
					mu.Unlock()
					time.Sleep(time.Duration(1+i%5) * time.Second)
					mu.Lock()
					running[k]--
					total--
					mu.Unlock()
				}
				index := func(id string) int {
					var i int
					fmt.Sscanf(id[1:], "%d", &i)
					return i
				}
				_, err := Run(t.Context(), testIO(), wideGraph(t, 30), limits, Actions[struct{}]{
					Stack: func(_ context.Context, n *StackNode) (struct{}, error) {
						work(kindStack, index(n.ID))
						return struct{}{}, nil
					},
					AssetBuild:   func(_ context.Context, n *AssetBuildNode) error { work(kindAssetBuild, index(n.ID)); return nil },
					AssetPublish: func(_ context.Context, n *AssetPublishNode) error { work(kindAssetPublish, index(n.ID)); return nil },
				})
				if err != nil {
					t.Fatal(err)
				}
				for k, l := range []int{limits.Stack, limits.AssetBuild, limits.AssetPublish} {
					if peak[k] > l {
						t.Errorf("%d %s nodes ran at once, over the limit of %d", peak[k], kindNames[k], l)
					}
					if peak[k] == 0 {
						t.Errorf("no %s node ran", kindNames[k])
					}
				}
				if limits.Total > 0 && peakTotal > limits.Total {
					t.Errorf("%d nodes ran at once, over the total of %d", peakTotal, limits.Total)
				}
				if peak[kindAssetPublish] < min(limits.AssetPublish, 2) {
					t.Errorf("at most %d publishes ran at once, want the limit used", peak[kindAssetPublish])
				}
			})
		})
	}
}

func TestRunOrderIsStable(t *testing.T) {
	// At deploy's limits, with the asset and marker actions nil, as an existing change set's deployment has them, which exercises the rule for nodes with no action.
	a := newAsm(t)
	addSomeStacksAndAssets(a, "")
	a.stack("stack3", "", "stack2")
	a.assets("stack4assets", map[string]any{"F2": file("abc", map[string]string{"D1": "bucket", "D2": "bucket2"})})
	a.stack("stack4", "", "stack4assets", "stack0")
	g := mustBuild(t, a.load().Stacks(), BuildOptions{})
	var first []string
	for range 20 {
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			var order []string
			startHook = func(n Node) {
				mu.Lock()
				defer mu.Unlock()
				order = append(order, n.Info().ID)
			}
			defer func() { startHook = nil }()
			_, err := Run(t.Context(), testIO(), g, Limits{Stack: 2, AssetBuild: 1, AssetPublish: 8}, Actions[string]{
				Stack: func(_ context.Context, n *StackNode) (string, error) {
					time.Sleep(time.Second)
					return n.ID, nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if first == nil {
				first = order
			} else if !slices.Equal(order, first) {
				t.Errorf("start order %v, want %v, as on the first run", order, first)
			}
		})
	}
	if len(first) != len(slices.Collect(g.Nodes())) {
		t.Errorf("%d nodes started, want all %d", len(first), len(slices.Collect(g.Nodes())))
	}
}

// startOrder runs g at limits with actions, recording the order nodes start in.
func startOrder(t *testing.T, g *Graph, limits Limits, actions Actions[string]) []string {
	t.Helper()
	var mu sync.Mutex
	var order []string
	startHook = func(n Node) {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, n.Info().ID)
	}
	defer func() { startHook = nil }()
	if _, err := Run(t.Context(), testIO(), g, limits, actions); err != nil {
		t.Fatal(err)
	}
	return order
}

func TestRunPriorities(t *testing.T) {
	// Upstream's: the ready nodes sorted by priority, highest first, and in the order they were added otherwise.
	g := New()
	mustAdd(t, g,
		&StackNode{NodeInfo: NodeInfo{ID: "S1", Priority: PriorityStack}},
		&AssetPublishNode{NodeInfo: NodeInfo{ID: "p", Priority: PriorityAssetPublish}},
		&StackNode{NodeInfo: NodeInfo{ID: "S2", Priority: PriorityStack}},
		&AssetBuildNode{NodeInfo: NodeInfo{ID: "b", Priority: PriorityAssetBuild}},
	)
	got := startOrder(t, g, each(1), Actions[string]{})
	if want := []string{"b", "S1", "S2", "p"}; !slices.Equal(got, want) {
		t.Errorf("start order %v, want %v", got, want)
	}
}

func TestRunNoActionNodes(t *testing.T) {
	// A node with no action completes once its pass ends, before any action's completion is read, as upstream's NOOP settles before real work: Y, after the marker, starts before Z, after X, though X takes no time.
	synctest.Test(t, func(t *testing.T) {
		g := New()
		mustAdd(t, g, &StackNode{NodeInfo: NodeInfo{ID: "X"}}, &MarkerNode{NodeInfo: NodeInfo{ID: "M"}}, &StackNode{NodeInfo: NodeInfo{ID: "Z"}}, &StackNode{NodeInfo: NodeInfo{ID: "Y"}})
		g.AddDependency("Z", "X")
		g.AddDependency("Y", "M")
		got := startOrder(t, g, Limits{Stack: 2}, Actions[string]{Stack: func(_ context.Context, n *StackNode) (string, error) { return n.ID, nil }})
		if want := []string{"X", "M", "Y", "Z"}; !slices.Equal(got, want) {
			t.Errorf("start order %v, want %v", got, want)
		}
	})
}

func TestRunRefusesLimitsBelowOne(t *testing.T) {
	// I.1-D4: upstream's run starts nothing and never settles.
	g := New()
	mustAdd(t, g, &StackNode{NodeInfo: NodeInfo{ID: "A"}}, &AssetBuildNode{NodeInfo: NodeInfo{ID: "a"}})
	ran := false
	actions := Actions[struct{}]{Stack: func(context.Context, *StackNode) (struct{}, error) { ran = true; return struct{}{}, nil }}
	for _, limits := range []Limits{{Stack: 1, AssetBuild: 0}, {Stack: -1, AssetBuild: 1}, {Stack: 1, AssetBuild: 1, Total: -1}} {
		_, err := Run(t.Context(), testIO(), g, limits, actions)
		if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Kind != cdkerr.KindToolkit {
			t.Errorf("Run(%+v) = %v, want a toolkit error", limits, err)
		}
	}
	if ran {
		t.Error("an action ran")
	}
	// A kind the graph has no nodes of needs no limit, as the destroy action gives only Stack.
	stacks := New()
	mustAdd(t, stacks, &StackNode{NodeInfo: NodeInfo{ID: "A"}})
	if _, err := Run(t.Context(), testIO(), stacks, Limits{Stack: 1}, actions); err != nil || !ran {
		t.Errorf("Run(Limits{Stack: 1}) on stacks alone = %v, ran %t; want A run", err, ran)
	}
}

func TestRunCycleStartsNothing(t *testing.T) {
	// I.1-D6: upstream runs A, outside the cycle, before failing.
	g := New()
	mustAdd(t, g, &StackNode{NodeInfo: NodeInfo{ID: "A"}}, &StackNode{NodeInfo: NodeInfo{ID: "B"}}, &StackNode{NodeInfo: NodeInfo{ID: "C"}})
	g.AddDependency("B", "C")
	g.AddDependency("C", "B")
	rec := &toolkittest.Recorder{}
	ran := false
	_, err := Run(t.Context(), iohelper.New(rec, iohost.ActionDeploy), g, each(1), Actions[struct{}]{Stack: func(context.Context, *StackNode) (struct{}, error) { ran = true; return struct{}{}, nil }})
	if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Code != "DependencyCycle" || e.Msg != "Unable to make progress anymore, dependency cycle between remaining artifacts: B -> C -> B (run with -vv for full graph)" {
		t.Errorf("Run() = %v, want DependencyCycle", err)
	}
	if ran {
		t.Error("A ran, want nothing started")
	}
	msgs := rec.Messages()
	if len(msgs) != 1 || msgs[0].Level != iohost.LevelTrace || !strings.HasPrefix(msgs[0].Text, "Cycle B -> C -> B in graph digraph D {") {
		t.Errorf("messages = %+v, want the cycle traced with the graph", msgs)
	}
}

func TestRunFailure(t *testing.T) {
	// EI-1 and EI-4: concurrent failures are joined, and the results of what completed are returned.
	synctest.Test(t, func(t *testing.T) {
		g := New()
		mustAdd(t, g, &StackNode{NodeInfo: NodeInfo{ID: "A"}}, &StackNode{NodeInfo: NodeInfo{ID: "B"}}, &StackNode{NodeInfo: NodeInfo{ID: "C"}}, &StackNode{NodeInfo: NodeInfo{ID: "D"}})
		g.AddDependency("D", "A")
		errB, errC := errors.New("B failed"), errors.New("C failed")
		results, err := Run(t.Context(), testIO(), g, each(3), Actions[string]{Stack: func(_ context.Context, n *StackNode) (string, error) {
			switch n.ID {
			case "B":
				time.Sleep(time.Second)
				return "", errB
			case "C":
				time.Sleep(2 * time.Second)
				return "", errC
			}
			return n.ID, nil
		}})
		if !errors.Is(err, errB) || !errors.Is(err, errC) || err.Error() != "B failed\nC failed" {
			t.Errorf("Run() error = %q, want both failures, in the order they came", err)
		}
		if !slices.Equal(results, []string{"A", "D"}) {
			t.Errorf("results = %v, want A's and D's, which completed", results)
		}
	})
	t.Run("one failure's message is the action's alone", func(t *testing.T) {
		g := New()
		mustAdd(t, g, &StackNode{NodeInfo: NodeInfo{ID: "A"}})
		_, err := Run(t.Context(), testIO(), g, each(1), Actions[string]{Stack: func(context.Context, *StackNode) (string, error) { return "", errors.New("boom") }})
		if err == nil || err.Error() != "boom" {
			t.Errorf("Run() error = %q, want boom", err)
		}
	})
}

func TestRunCancellation(t *testing.T) {
	// G.10-D3 and I.1-D5: nothing new starts, the running action is waited for, and the error wraps the context's.
	t.Run("nothing new starts, and the running action is waited for", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			g := New()
			mustAdd(t, g, &StackNode{NodeInfo: NodeInfo{ID: "A"}}, &StackNode{NodeInfo: NodeInfo{ID: "B"}}, &StackNode{NodeInfo: NodeInfo{ID: "C"}})
			g.AddDependency("B", "A")
			g.AddDependency("C", "B")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var started []string
			finished := false
			_, err := Run(ctx, testIO(), g, each(1), Actions[string]{Stack: func(ctx context.Context, n *StackNode) (string, error) {
				started = append(started, n.ID)
				if n.ID == "B" {
					cancel()
					<-ctx.Done()
					time.Sleep(time.Second) // cleaning up
					finished = true
					return "", fmt.Errorf("deploying B: %w", ctx.Err())
				}
				return n.ID, nil
			}})
			if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "stopped before starting 1 of 3 steps") {
				t.Errorf("Run() = %v, want B's error and the unstarted step's, wrapping context.Canceled", err)
			}
			if !slices.Equal(started, []string{"A", "B"}) || !finished {
				t.Errorf("started %v, B finished %t; want A and B, B waited for, and C not started", started, finished)
			}
		})
	})
	t.Run("a context cancelled before the run starts nothing", func(t *testing.T) {
		g := New()
		mustAdd(t, g, &StackNode{NodeInfo: NodeInfo{ID: "A"}})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		results, err := Run(ctx, testIO(), g, each(1), Actions[string]{Stack: func(context.Context, *StackNode) (string, error) { return "A", nil }})
		if !errors.Is(err, context.Canceled) || results != nil {
			t.Errorf("Run() = %v, %v; want nothing run, and the context's error", results, err)
		}
	})
	t.Run("a cancellation once every node has started and succeeded is no error", func(t *testing.T) {
		g := New()
		mustAdd(t, g, &StackNode{NodeInfo: NodeInfo{ID: "A"}})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		results, err := Run(ctx, testIO(), g, each(1), Actions[string]{Stack: func(context.Context, *StackNode) (string, error) {
			cancel()
			return "A", nil
		}})
		if err != nil || !slices.Equal(results, []string{"A"}) {
			t.Errorf("Run() = %v, %v; want A's result and no error, since the work is done", results, err)
		}
	})
}

func TestGraph(t *testing.T) {
	t.Run("a duplicate ID is refused", func(t *testing.T) {
		g := New()
		mustAdd(t, g, &StackNode{NodeInfo: NodeInfo{ID: "A"}})
		err := g.Add(&MarkerNode{NodeInfo: NodeInfo{ID: "A"}})
		if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Code != "DuplicateNodeId" || e.Msg != "Duplicate use of node id: A" {
			t.Errorf("Add() = %v, want DuplicateNodeId", err)
		}
	})
	t.Run("a dependency can be added before its nodes", func(t *testing.T) {
		g := New()
		g.AddDependency("B", "A")
		g.AddDependency("B", "A")
		mustAdd(t, g, &StackNode{NodeInfo: NodeInfo{ID: "B"}}, &StackNode{NodeInfo: NodeInfo{ID: "A"}})
		if deps := g.dependencies("B"); !slices.Equal(deps, []string{"A"}) {
			t.Errorf("B depends on %v, want A, once", deps)
		}
	})
	t.Run("removing a node removes the dependencies on it", func(t *testing.T) {
		g := New()
		mustAdd(t, g, &AssetPublishNode{NodeInfo: NodeInfo{ID: "p"}}, &StackNode{NodeInfo: NodeInfo{ID: "A"}}, &StackNode{NodeInfo: NodeInfo{ID: "B"}})
		g.AddDependency("A", "p")
		g.AddDependency("B", "p")
		var dependents []string
		for n := range g.Dependents("p") {
			dependents = append(dependents, n.Info().ID)
		}
		if !slices.Equal(dependents, []string{"A", "B"}) {
			t.Errorf("Dependents(p) = %v, want A and B", dependents)
		}
		g.Remove("p")
		if _, ok := g.Node("p"); ok || len(g.deps["A"]) != 0 || len(g.deps["B"]) != 0 {
			t.Errorf("after Remove, p is in the graph or still depended on: %v", g.deps)
		}
	})
	t.Run("String writes DOT, with long hex runs shortened", func(t *testing.T) {
		g := New()
		mustAdd(t, g, &AssetBuildNode{NodeInfo: NodeInfo{ID: "build-x-0123456789abcdef", Note: "my asset"}}, &StackNode{NodeInfo: NodeInfo{ID: "S"}})
		g.AddDependency("S", "build-x-0123456789abcdef")
		g.AddDependency("S", "absent")
		want := "digraph D {\n  \"build-x-012345\" [comment=\"my asset\"];\n  \"S\";\n  \"S\" -> \"build-x-012345\";\n}"
		if got := g.String(); got != want {
			t.Errorf("String() =\n%s\nwant\n%s", got, want)
		}
	})
}
