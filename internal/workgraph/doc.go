// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package workgraph runs a set of interdependent steps, stacks to deploy or destroy and assets to build and publish, in dependency order within concurrency limits: upstream's api/work-graph (I.1).
//
// A [Graph] holds [Node] values and the dependencies between them; [Build] makes the graph for deploying stacks and publishing their assets, which the deploy and publish-assets actions share; [Run] runs a graph with an [Actions] value per kind of node and returns the stack actions' results.
// The destroy action's graph is built from the stacks alone (G.8).
// [Graph.RemovePublished] prunes the asset publishes already done, and the builds left unused, before a run, as deploy and publish-assets do unless forced (I.2).
//
// # Design
//
// Upstream's run is a promise loop over a mutable record of nodes; here the goroutine that calls Run owns the run's state, keeps each node's state itself, so that a graph is never changed by running it, and runs each action on a goroutine of its own, which reports its outcome on a channel.
// Its order is upstream's: each pass appends newly ready nodes after those already waiting, sorts them by priority, keeping their order otherwise, and starts what the limits allow, skipping a node whose kind is full for a lower one behind it.
// A node with no action completes as soon as its pass ends, as upstream's NOOP settles before any real work does, so with a total limit of 1 the order nodes start in depends on the graph alone.
// Errors are joined rather than the last kept (EI-1), the stack results completed before a failure are returned beside it (EI-4), and every action gets Run's own context, never one cancelled because a sibling failed (G.10-D3).
//
// Node IDs: a stack's is its hierarchical ID, as cloudassembly tells stacks apart; an asset's follow upstream's scheme with the port's own hash, since two manifests can give the same asset and destination IDs different buckets, which must be two publishes (I.1-D2).
// The builder takes the selected stacks, and reads each one's asset manifests from its dependencies, as both upstream callers flatten them; upstream's branch for a nested assembly artifact isn't ported, since no caller reaches it.
//
// Upstream's defects that are fixed:
//
//   - a limit below 1 for a kind the graph has nodes of is refused before anything starts, where upstream's run starts nothing and never settles, which a concurrency of zero reaches through ?? defaults in publish-assets and deploy (I.1-D4);
//   - a cycle is found before anything starts, where upstream runs everything outside it first, deploying or destroying those stacks before it fails (I.1-D6);
//   - removing the waits the builder adds for display never removes a publish's wait for its build, where upstream's can, with just-in-time builds, so that a container image is pushed before it is built (I.1-D7).
package workgraph
