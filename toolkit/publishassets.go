// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"cmp"
	"context"
	"fmt"
	"sync"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/bootstrap"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/validation"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/workgraph"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// PublishAssetsOptions are the options for [Toolkit.PublishAssets]: upstream's PublishAssetsOptions.
type PublishAssetsOptions struct {
	// Stacks selects the stacks whose assets to publish; the zero Selector selects every stack, those in nested assemblies included, with no expansion.
	// cdk publish-assets adds the stacks the ones named depend on, ExpandUpstream, unless given --exclusively, which the default doesn't.
	Stacks cloudassembly.Selector

	// Force publishes every file asset, even those whose destinations have them already, without checking first.
	// A container image whose repository has its tag is still left as it is, as upstream's is, since the bootstrap repository's tags are immutable.
	Force bool

	// Concurrency is how many assets are built, and how many published, at once; zero means 4, and a negative value is refused (I.1-D4).
	Concurrency int
}

// PublishAssetsResult is what [Toolkit.PublishAssets] published: upstream's PublishAssetsResult.
type PublishAssetsResult struct {
	// Assets are the assets published, one entry per asset and destination, in the order the work graph has them: upstream's publishedAssets.
	// An asset its destination had already isn't among them, unless Force was set.
	Assets []cloudassembly.AssetEntry
}

// PublishAssets produces the cloud assembly from src and builds and publishes the assets of the selected stacks, without deploying them: upstream's publishAssets.
//
// Upstream marks the action unstable, and refuses it unless the toolkit enables the publish-assets feature; this toolkit has no list of unstable features, so the action runs for every caller, and its options may change as upstream's do (H.5-D2).
//
// The selected stacks' validation findings are checked first, as [Toolkit.Synth] checks them; a selection of no stacks gets CDK_TOOLKIT_E5001 and an empty result.
// The assets are those of the stacks' asset manifests, every one built before any stack would need it, as I.1's work graph builds them; a stack's CDK v1 metadata assets, which aren't in an asset manifest, are ignored, as upstream ignores them.
// Unless Force is set, the destinations that have their assets already are left out, as I.2's pruning leaves them out, following the cross-account rule of each stack's environment, as publishing does; when none is left, CDK_TOOLKIT_I9400 says so and the result is empty.
// Otherwise CDK_TOOLKIT_I9401 lists the assets to publish, they are built and published, Concurrency builds and Concurrency publishes at once, and CDK_TOOLKIT_I9402 lists them again.
// Each build checks first that the environment's bootstrap stack is at least the version the asset manifest requires, read through the stack's deploy role, and each publish follows the cross-account rule of the stack's environment, read once per environment from its toolkit stack.
// Each build and publish is a span, CDK_TOOLKIT_I5210 and CDK_TOOLKIT_I5220, around the publisher's messages.
// Container images are built and pushed with the docker CLI that CDK_DOCKER names, or docker, run with the process's environment, as upstream runs it (H.3-D2).
//
// It departs from upstream in five places:
//
//   - it runs without opting in to an unstable feature, where upstream refuses it (H.5-D2);
//   - a negative Concurrency is refused before synthesis, and zero means 4, where upstream's work graph never settles for either (I.1-D4);
//   - when an asset fails, the assets published until then are returned beside the errors of every asset that failed, joined, where upstream rejects with the last error only (H.5-D4, EI-1, EI-4);
//   - where the cross-account rule forbids publishing to another account's bucket, an object in such a bucket isn't counted as published, so that its publish runs and refuses the bucket, where upstream's check reads no rule and counts it published (H.2-D5);
//   - an asset's span ends when its build or publish fails, where upstream leaves it open (K.3-D10).
//
// Cancelling ctx stops new builds and publishes; an upload already started is stopped too, and a multipart upload aborted, as the toolkit's Cancellation section says.
func (t *Toolkit) PublishAssets(ctx context.Context, src Source, opts PublishAssetsOptions) (*PublishAssetsResult, error) {
	if opts.Concurrency < 0 {
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("the publish-assets concurrency must not be negative, got %d", opts.Concurrency)}
	}
	sv := t.services(iohost.ActionPublishAssets)
	a, err := synthAndMeasure(ctx, sv, src, opts.Stacks)
	if err != nil {
		return nil, err
	}
	defer a.Close()
	return t.publishAssets(ctx, sv, a.Assembly, opts)
}

// publishAssets publishes the assets of the selected stacks of a: the body of upstream's publishAssets.
func (t *Toolkit) publishAssets(ctx context.Context, sv services, a *cloudassembly.Assembly, opts PublishAssetsOptions) (*PublishAssetsResult, error) {
	io := sv.io
	selection, err := selectStacks(a, opts.Stacks)
	if err != nil {
		return nil, err
	}
	if err := validation.Check(ctx, io, a, selection.Stacks, t.failAt); err != nil {
		return nil, err
	}
	if len(selection.Stacks) == 0 {
		if err := io.Notify(ctx, iohost.ToolkitE5001.Msg("No stacks selected", nil)); err != nil {
			return nil, err
		}
		return &PublishAssetsResult{Assets: []cloudassembly.AssetEntry{}}, nil
	}

	p, err := sv.aws(ctx)
	if err != nil {
		return nil, err
	}
	registry := bootstrap.NewRegistry(t.toolkitStackName, io)
	steps := newAssetSteps(io, awsauth.NewAccess(p, io, registry), registry)
	// Every asset is built ahead of the stacks, as upstream's prebuild true builds them.
	g, err := workgraph.Build(selection.Stacks, workgraph.BuildOptions{})
	if err != nil {
		return nil, err
	}
	if !opts.Force {
		if err := g.RemovePublished(ctx, io, steps.isPublished); err != nil {
			return nil, err
		}
	}
	var planned []*workgraph.AssetPublishNode
	for n := range g.Nodes() {
		if pn, ok := n.(*workgraph.AssetPublishNode); ok {
			planned = append(planned, pn)
		}
	}
	if len(planned) == 0 {
		if err := io.Notify(ctx, iohost.ToolkitI9400.Msg("\n✨  All assets are already published\n", nil)); err != nil {
			return nil, err
		}
		return &PublishAssetsResult{Assets: []cloudassembly.AssetEntry{}}, nil
	}
	all := make([]cloudassembly.AssetEntry, len(planned))
	for i, n := range planned {
		all[i] = n.Entry
	}
	if err := io.Notify(ctx, iohost.ToolkitI9401.Msg("Publishing assets", iohost.AssetsPayload{Assets: all})); err != nil {
		return nil, err
	}

	var mu sync.Mutex
	published := map[string]bool{}
	c := cmp.Or(opts.Concurrency, 4)
	// The stacks and markers have no action: the stacks aren't deployed.
	_, runErr := workgraph.Run(ctx, io, g, workgraph.Limits{Stack: 1, AssetBuild: c, AssetPublish: c}, workgraph.Actions[struct{}]{
		AssetBuild: steps.build,
		AssetPublish: func(ctx context.Context, n *workgraph.AssetPublishNode) error {
			if err := steps.publish(ctx, n, opts.Force); err != nil {
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			published[n.ID] = true
			return nil
		},
	})
	if runErr != nil {
		// H.5-D4: the assets published until then, in the graph's order, beside the errors.
		res := &PublishAssetsResult{Assets: []cloudassembly.AssetEntry{}}
		mu.Lock()
		defer mu.Unlock()
		for _, n := range planned {
			if published[n.ID] {
				res.Assets = append(res.Assets, n.Entry)
			}
		}
		return res, runErr
	}
	res := &PublishAssetsResult{Assets: all}
	return res, io.Notify(ctx, iohost.ToolkitI9402.Msg("\n✨  Assets published successfully\n", iohost.AssetsPayload{Assets: all}))
}
