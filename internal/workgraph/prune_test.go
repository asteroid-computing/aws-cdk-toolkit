// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package workgraph

import (
	"context"
	"errors"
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

// publishedIf returns a check that reports the publishes whose IDs start with prefix as done.
func publishedIf(prefix string) func(context.Context, *AssetPublishNode) (bool, error) {
	return func(_ context.Context, n *AssetPublishNode) (bool, error) {
		return strings.HasPrefix(n.ID, prefix), nil
	}
}

func ids(g *Graph) []string {
	var out []string
	for n := range g.Nodes() {
		out = append(out, n.Info().ID)
	}
	return out
}

// Upstream's "can remove unnecessary assets".
func TestRemovePublishedUpstream(t *testing.T) {
	g := New()
	specs := addArtifacts(t, g, []artifact{{id: "a", asset: true}, {id: "b", asset: true}, {id: "A", assetDeps: []string{"a", "b"}}})
	if err := g.RemovePublished(t.Context(), testIO(), publishedIf("b")); err != nil {
		t.Fatal(err)
	}
	r := newRecorder(t, specs)
	synctest.Test(t, func(t *testing.T) {
		if _, err := Run(t.Context(), testIO(), g, each(1), r.actions()); err != nil {
			t.Fatal(err)
		}
	})
	if want := []string{"a-build", "a-publish", "A"}; !slices.Equal(r.actioned, want) {
		t.Errorf("actioned = %v, want %v", r.actioned, want)
	}
}

func TestRemovePublished(t *testing.T) {
	// One asset with two destinations, of which one is published, and markers.
	newGraph := func() *Graph {
		g := New()
		for _, n := range []Node{
			&MarkerNode{NodeInfo: NodeInfo{ID: "start-x"}, Marker: MarkerStartAsset},
			&AssetBuildNode{NodeInfo: NodeInfo{ID: "build-x"}},
			&AssetPublishNode{NodeInfo: NodeInfo{ID: "publish-x-1"}},
			&AssetPublishNode{NodeInfo: NodeInfo{ID: "publish-x-2"}},
			&MarkerNode{NodeInfo: NodeInfo{ID: "end-x"}, Marker: MarkerEndAsset},
			&StackNode{NodeInfo: NodeInfo{ID: "Stack"}},
		} {
			if err := g.Add(n); err != nil {
				t.Fatal(err)
			}
		}
		g.AddDependency("build-x", "start-x")
		for _, p := range []string{"publish-x-1", "publish-x-2"} {
			g.AddDependency(p, "build-x")
			g.AddDependency("end-x", p)
			g.AddDependency("Stack", p)
		}
		return g
	}

	t.Run("one destination published", func(t *testing.T) {
		g := newGraph()
		rec := &toolkittest.Recorder{}
		if err := g.RemovePublished(t.Context(), iohelper.New(rec, iohost.ActionDeploy), publishedIf("publish-x-1")); err != nil {
			t.Fatal(err)
		}
		if want := []string{"start-x", "build-x", "publish-x-2", "end-x", "Stack"}; !slices.Equal(ids(g), want) {
			t.Errorf("nodes = %v, want %v, the build kept for the other destination", ids(g), want)
		}
		var texts []string
		for _, m := range rec.Messages() {
			if m.Level == iohost.LevelDebug {
				texts = append(texts, m.Text)
			}
		}
		if want := []string{"Checking for previously published assets", "2 total assets, 1 still need to be published"}; !slices.Equal(texts, want) {
			t.Errorf("debug messages = %q, want %q", texts, want)
		}
	})

	t.Run("every destination published", func(t *testing.T) {
		g := newGraph()
		if err := g.RemovePublished(t.Context(), testIO(), publishedIf("publish-x")); err != nil {
			t.Fatal(err)
		}
		if want := []string{"start-x", "end-x", "Stack"}; !slices.Equal(ids(g), want) {
			t.Errorf("nodes = %v, want %v, the markers kept", ids(g), want)
		}
	})

	t.Run("a check fails", func(t *testing.T) {
		g := newGraph()
		err := g.RemovePublished(t.Context(), testIO(), func(_ context.Context, n *AssetPublishNode) (bool, error) {
			if n.ID == "publish-x-2" {
				return false, errors.New("no environment")
			}
			return true, nil
		})
		if err == nil || err.Error() != "no environment" {
			t.Errorf("RemovePublished = %v, want the check's error", err)
		}
		if got := ids(g); len(got) != 6 {
			t.Errorf("nodes = %v, want nothing removed", got)
		}
	})

	t.Run("cancelled", func(t *testing.T) {
		g := newGraph()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		calls := 0
		err := g.RemovePublished(ctx, testIO(), func(context.Context, *AssetPublishNode) (bool, error) { calls++; return true, nil })
		if !errors.Is(err, context.Canceled) || calls != 0 {
			t.Errorf("RemovePublished = %v after %d checks, want the context's error and no check", err, calls)
		}
		if got := ids(g); len(got) != 6 {
			t.Errorf("nodes = %v, want nothing removed", got)
		}
	})
}

// After a check fails, no new check starts, the running ones finish, and every error is returned.
func TestRemovePublishedStopsChecking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := New()
		for i := range 20 {
			if err := g.Add(&AssetPublishNode{NodeInfo: NodeInfo{ID: "publish-" + string(rune('a'+i))}}); err != nil {
				t.Fatal(err)
			}
		}
		var (
			mu         sync.Mutex
			bothFailed sync.WaitGroup
		)
		bothFailed.Add(2)
		running, most, calls := 0, 0, 0
		err := g.RemovePublished(t.Context(), testIO(), func(_ context.Context, n *AssetPublishNode) (bool, error) {
			mu.Lock()
			calls++
			running++
			most = max(most, running)
			mu.Unlock()
			// The first two fail once both have started, so neither failure can stop the other starting; the others take a second.
			if n.ID == "publish-a" || n.ID == "publish-b" {
				bothFailed.Done()
				bothFailed.Wait()
				mu.Lock()
				running--
				mu.Unlock()
				return false, errors.New("failed " + n.ID)
			}
			time.Sleep(time.Second)
			mu.Lock()
			running--
			mu.Unlock()
			return true, nil
		})
		if err == nil || !strings.Contains(err.Error(), "failed publish-a") || !strings.Contains(err.Error(), "failed publish-b") {
			t.Errorf("RemovePublished = %v, want both failures joined", err)
		}
		if calls >= 20 {
			t.Errorf("%d checks ran, want none started after the failures", calls)
		}
		if most > 8 {
			t.Errorf("%d checks ran at once, want at most 8", most)
		}
		if got := len(ids(g)); got != 20 {
			t.Errorf("%d nodes left, want nothing removed", got)
		}
	})
}

func TestRemovePublishedLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := New()
		for i := range 30 {
			if err := g.Add(&AssetPublishNode{NodeInfo: NodeInfo{ID: "publish-" + string(rune('A'+i))}}); err != nil {
				t.Fatal(err)
			}
		}
		var mu sync.Mutex
		running, most := 0, 0
		err := g.RemovePublished(t.Context(), testIO(), func(context.Context, *AssetPublishNode) (bool, error) {
			mu.Lock()
			running++
			most = max(most, running)
			mu.Unlock()
			time.Sleep(time.Second)
			mu.Lock()
			running--
			mu.Unlock()
			return true, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		// Upstream's 8, written out, so that a change to the limit fails here.
		if most != 8 {
			t.Errorf("%d checks ran at once, want 8", most)
		}
		if got := ids(g); len(got) != 0 {
			t.Errorf("nodes = %v, want every publish removed", got)
		}
	})
}
