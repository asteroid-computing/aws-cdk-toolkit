// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package workgraph

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
)

// checkLimit is how many existence checks [Graph.RemovePublished] runs at once, as upstream's.
const checkLimit = 8

// RemovePublished removes the asset publishes isPublished reports as done, checking at most 8 at once, and then the asset builds no node depends on any more: upstream's removeUnnecessaryAssets (I.2).
// The start and end markers stay.
//
// When a check fails, no new check starts, the running ones finish, nothing is removed, and the errors are returned joined, where upstream rejects with the last (EI-1); a done ctx stops it the same way, with ctx's error among those returned (I.2-D2).
func (g *Graph) RemovePublished(ctx context.Context, io *iohelper.Helper, isPublished func(context.Context, *AssetPublishNode) (bool, error)) error {
	if err := io.Debugf(ctx, "Checking for previously published assets"); err != nil {
		return err
	}
	var publishes []*AssetPublishNode
	for n := range g.Nodes() {
		if p, ok := n.(*AssetPublishNode); ok {
			publishes = append(publishes, p)
		}
	}

	var (
		mu        sync.Mutex
		errs      []error
		published = make([]bool, len(publishes))
		wg        sync.WaitGroup
		sem       = make(chan struct{}, checkLimit)
	)
	failed := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(errs) > 0
	}
	for i, p := range publishes {
		sem <- struct{}{}
		if failed() {
			<-sem
			break
		}
		if err := ctx.Err(); err != nil {
			<-sem
			mu.Lock()
			errs = append(errs, fmt.Errorf("checking for previously published assets: %w", err))
			mu.Unlock()
			break
		}
		wg.Go(func() {
			defer func() { <-sem }()
			ok, err := isPublished(ctx, p)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			published[i] = ok
		})
	}
	wg.Wait()
	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	left := len(publishes)
	for i, p := range publishes {
		if published[i] {
			g.Remove(p.ID)
			left--
		}
	}
	if err := io.Debugf(ctx, "%d total assets, %d still need to be published", len(publishes), left); err != nil {
		return err
	}
	// Collected first, since removing a node changes the order Nodes walks.
	var unused []string
	for n := range g.Nodes() {
		if b, ok := n.(*AssetBuildNode); ok && !hasDependents(g, b.ID) {
			unused = append(unused, b.ID)
		}
	}
	for _, id := range unused {
		g.Remove(id)
	}
	return nil
}

func hasDependents(g *Graph, id string) bool {
	for range g.Dependents(id) {
		return true
	}
	return false
}
