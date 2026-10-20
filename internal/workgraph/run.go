// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package workgraph

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
)

// Limits are how many nodes of each kind [Run] runs at once, and in all; markers run one at a time, as every upstream caller has them.
// Upstream's number form, n for every kind and in all, is Limits{Stack: n, AssetBuild: n, AssetPublish: n, Total: n}.
type Limits struct {
	Stack, AssetBuild, AssetPublish int

	// Total limits the nodes running at once whatever their kind; zero means no limit beyond each kind's.
	Total int
}

// Actions are what [Run] does for each kind of node: upstream's WorkGraphActions.
// A nil action does nothing, as upstream's WorkGraph.NOOP, and its node completes as soon as it starts.
type Actions[R any] struct {
	Stack        func(context.Context, *StackNode) (R, error)
	AssetBuild   func(context.Context, *AssetBuildNode) error
	AssetPublish func(context.Context, *AssetPublishNode) error
	Marker       func(context.Context, *MarkerNode) error
}

// kind is a node's kind, by which the limits apply.
type kind int

const (
	kindStack kind = iota
	kindAssetBuild
	kindAssetPublish
	kindMarker
	numKinds
)

var kindNames = [numKinds]string{"stack", "asset-build", "asset-publish", "marker"}

func kindOf(n Node) kind {
	switch n.(type) {
	case *StackNode:
		return kindStack
	case *AssetBuildNode:
		return kindAssetBuild
	case *AssetPublishNode:
		return kindAssetPublish
	}
	return kindMarker
}

// state is a node's state during a run: upstream's DeploymentState.
type state int

const (
	pending state = iota
	queued
	running
	completed
	failed
	skipped
)

// startHook, when set, is called with each node as the run starts it, in the order it starts them, so that tests can tell nodes started together apart.
var startHook func(Node)

// outcome is what a node's action came to.
type outcome[R any] struct {
	id     string
	result R
	ok     bool // the action returned a result
	err    error
}

// Run runs every node of g after the nodes it depends on, within limits, and returns the stack actions' results in the order they finished, beside their errors joined: upstream's doParallel.
// A stack node with no action adds no result.
//
// Each pass appends the nodes newly ready, in the order they were added, after those already waiting, sorts them by priority, highest first, keeping their order otherwise, and starts each one whose kind and the total are under their limits, as upstream's does.
// A node with no action completes once the pass that started it ends, before any action's completion is read, as upstream's NOOP settles before any real work; then a pass follows each completion.
// The goroutine that calls Run owns the run's state, and every action runs on a goroutine of its own, with ctx.
//
// Before starting anything it fails with a [cdkerr.KindToolkit] error when a kind the graph has nodes of has a limit below 1, or the total is negative, where upstream's run never settles (I.1-D4), and with Code "DependencyCycle" when the graph has a cycle, which it traces with the graph, where upstream runs everything outside the cycle first (I.1-D6).
//
// When an action fails, nothing new starts, the running actions finish, and the errors are joined in the order they came, where upstream keeps only the last (EI-1).
// When ctx is done, nothing new starts, the running actions, which have ctx, are waited for, and if any node was left unstarted the error also holds one that wraps ctx's error (G.10-D3, I.1-D5).
// Run never returns while an action is running.
func Run[R any](ctx context.Context, io *iohelper.Helper, g *Graph, limits Limits, actions Actions[R]) ([]R, error) {
	max := [numKinds]int{limits.Stack, limits.AssetBuild, limits.AssetPublish, 1}
	if err := checkLimits(g, max, limits.Total); err != nil {
		return nil, err
	}
	if cycle := g.FindCycle(); cycle != nil {
		path := strings.Join(cycle, " -> ")
		if err := io.Tracef(ctx, "Cycle %s in graph %s", path, g); err != nil {
			return nil, err
		}
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "DependencyCycle", Msg: fmt.Sprintf("Unable to make progress anymore, dependency cycle between remaining artifacts: %s (run with -vv for full graph)", path)}
	}

	states := map[string]state{}
	var pool []Node
	var active [numKinds]int
	totalActive := 0
	var results []R
	var errs []error
	outcomes := make(chan outcome[R])
	var wg sync.WaitGroup
	defer wg.Wait()

	// skipRest marks every node not yet started as skipped, as upstream's skipRest does, and empties the pool.
	skipRest := func() {
		for id, s := range states {
			if s == pending || s == queued {
				states[id] = skipped
			}
		}
		pool = nil
	}
	for n := range g.Nodes() {
		states[n.Info().ID] = pending
	}
	halted, stopped := false, false // ctx was seen done; and nodes were then left unstarted, whether skipped after a failure or not yet started
	halt := func() {
		halted = true
		for _, s := range states {
			stopped = stopped || s == pending || s == queued || s == skipped
		}
		skipRest()
	}

	for {
		if ctx.Err() != nil && !halted {
			halt()
		}

		// Refresh the pool.
		for n := range g.Nodes() {
			id := n.Info().ID
			if states[id] == pending && !slices.ContainsFunc(g.dependencies(id), func(d string) bool { return states[d] != completed }) {
				states[id] = queued
				pool = append(pool, n)
			}
		}
		slices.SortStableFunc(pool, func(a, b Node) int { return cmp.Compare(b.Info().Priority, a.Info().Priority) })

		// Start what the limits allow.
		var instant []Node // started nodes with no action, which complete when the pass ends
		for i := 0; i < len(pool); {
			n := pool[i]
			k := kindOf(n)
			if active[k] >= max[k] || (limits.Total > 0 && totalActive >= limits.Total) {
				i++
				continue
			}
			pool = slices.Delete(pool, i, i+1)
			id := n.Info().ID
			states[id] = running
			active[k]++
			totalActive++
			if startHook != nil {
				startHook(n)
			}
			act := actions.action(n)
			if act == nil {
				instant = append(instant, n)
				continue
			}
			wg.Go(func() {
				r, ok, err := act(ctx)
				outcomes <- outcome[R]{id: id, result: r, ok: ok, err: err}
			})
		}
		if len(instant) > 0 {
			for _, n := range instant {
				states[n.Info().ID] = completed
				active[kindOf(n)]--
				totalActive--
			}
			continue
		}
		if totalActive == 0 {
			break
		}

		// Wait for an action to finish; nothing can start meanwhile, so ctx is checked when it has.
		o := <-outcomes
		active[kindOf(g.nodes[o.id])]--
		totalActive--
		if o.err != nil {
			states[o.id] = failed
			errs = append(errs, o.err)
			skipRest()
			continue
		}
		states[o.id] = completed
		if o.ok {
			results = append(results, o.result)
		}
	}
	if stopped {
		left := 0
		for _, s := range states {
			if s == skipped {
				left++
			}
		}
		errs = append(errs, fmt.Errorf("stopped before starting %d of %d steps: %w", left, len(states), ctx.Err()))
	}
	return results, errors.Join(errs...)
}

// checkLimits fails for a limit below 1 for a kind g has nodes of, and for a negative total.
func checkLimits(g *Graph, max [numKinds]int, total int) error {
	var has [numKinds]bool
	for n := range g.Nodes() {
		has[kindOf(n)] = true
	}
	for k := range numKinds {
		if has[k] && max[k] < 1 {
			return &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("the %s concurrency must be at least 1, got %d", kindNames[k], max[k])}
		}
	}
	if total < 0 {
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("the total concurrency must not be negative, got %d", total)}
	}
	return nil
}

// action returns the function that runs n's action, or nil when its kind has none.
func (a Actions[R]) action(n Node) func(context.Context) (R, bool, error) {
	var zero R
	switch n := n.(type) {
	case *StackNode:
		if a.Stack == nil {
			return nil
		}
		return func(ctx context.Context) (R, bool, error) {
			r, err := a.Stack(ctx, n)
			return r, err == nil, err
		}
	case *AssetBuildNode:
		if a.AssetBuild == nil {
			return nil
		}
		return func(ctx context.Context) (R, bool, error) { return zero, false, a.AssetBuild(ctx, n) }
	case *AssetPublishNode:
		if a.AssetPublish == nil {
			return nil
		}
		return func(ctx context.Context) (R, bool, error) { return zero, false, a.AssetPublish(ctx, n) }
	case *MarkerNode:
		if a.Marker == nil {
			return nil
		}
		return func(ctx context.Context) (R, bool, error) { return zero, false, a.Marker(ctx, n) }
	}
	return nil
}
