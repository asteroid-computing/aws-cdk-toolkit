// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sync/singleflight"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/assets"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/bootstrap"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/workgraph"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// assetSteps runs the asset nodes of one action's work graph through one publisher: what upstream's createBuildAssetFunction, createPublishAssetFunction and Deployments' buildSingleAsset, publishSingleAsset and isSingleAssetPublished do between a node and cdk-assets (H.5-D3).
// The publish-assets action uses it, deploy's asset publishing reuses it (K.7), and so does online validation's template publishing (M.10).
//
// Nothing here depends on the kind of asset: a node's entry goes to [assets.Publisher], which builds and publishes file assets and container images each with its own handler.
//
// It is safe for concurrent use; the work graph's workers share it.
type assetSteps struct {
	io        *iohelper.Helper
	publisher *assets.Publisher
	access    *awsauth.Access
	registry  *bootstrap.Registry

	crossAccount cache[bool] // by resolved environment, as upstream's allowCrossAccountAssetPublishingCache
}

// newAssetSteps returns the asset steps of one action, with a publisher of its own (H.2-D1), sending their messages with io and reaching AWS through access, whose bootstrap stacks registry reads.
// Container images are built and pushed with the docker CLI that CDK_DOCKER names, run with the process's environment, as upstream runs it (H.3-D2).
func newAssetSteps(io *iohelper.Helper, access *awsauth.Access, registry *bootstrap.Registry) *assetSteps {
	env := os.Environ()
	docker := assets.Docker{Command: assets.DockerCommand(env), Env: env}
	return &assetSteps{io: io, publisher: assets.New(io, access, docker), access: access, registry: registry}
}

// build builds the node's asset in a CDK_TOOLKIT_I5210 span, after checking that its environment's bootstrap stack is at least the version its asset manifest requires: upstream's buildAsset function and buildSingleAsset.
// The check reads the environment through the stack's deploy role, for reading, and its error starts with the stack's name.
func (s *assetSteps) build(ctx context.Context, n *workgraph.AssetBuildNode) error {
	span, err := iohelper.Begin(ctx, s.io, iohelper.SpanBuildAsset, iohost.BuildAsset{Asset: n.Entry})
	if err != nil {
		return err
	}
	if err := s.buildInSpan(ctx, n); err != nil {
		// The span ends when the build fails too, under WithoutCancel, since it is cleanup, which fixes an upstream defect (K.3-D10, #82): upstream ends it only on success, so a host timing the build waits for an end that never comes.
		// Its own error is dropped, as the build's is returned.
		_, _ = span.End(context.WithoutCancel(ctx), iohost.SpanEnd{})
		return err
	}
	_, err = span.End(ctx, iohost.SpanEnd{})
	return err
}

// buildInSpan is the work of build inside its span.
func (s *assetSteps) buildInSpan(ctx context.Context, n *workgraph.AssetBuildNode) error {
	if err := s.checkVersion(ctx, n.Manifest, n.ParentStack); err != nil {
		return err
	}
	e, err := s.entry(ctx, n.Manifest, n.Entry, n.ParentStack)
	if err != nil {
		return err
	}
	return s.publisher.Build(ctx, e)
}

// checkVersion checks that the environment of stack, m's stack, has a bootstrap stack at least the version m requires, reading it through the stack's deploy role, for reading: the check of upstream's buildSingleAsset.
func (s *assetSteps) checkVersion(ctx context.Context, m *cloudassembly.AssetManifestArtifact, stack *cloudassembly.Stack) error {
	t, err := s.access.ForStack(ctx, stack, awsauth.ForReading)
	if err != nil {
		return err
	}
	var required *int
	if m.RequiresBootstrapStackVersion > 0 {
		required = &m.RequiresBootstrapStackVersion
	}
	return s.registry.For(t.Environment, t.Config).ValidateStackVersion(ctx, stack.StackName, required, m.BootstrapStackVersionSSMParameter)
}

// publishTemplates builds and publishes the templates of stack that its asset manifests publish, the file assets whose source path ends in .template.json, nested stacks' included, for a change set that is never executed: upstream's uploadStackTemplateAssets, which its validation and diff change sets call (M.10-D5).
// Each template's manifest has its bootstrap version checked before the build, as upstream's buildSingleAsset checks it; there are no spans, as upstream's Deployments sends none; and nothing is forced, so a destination that has its template already keeps it.
func (s *assetSteps) publishTemplates(ctx context.Context, stack *cloudassembly.Stack) error {
	for _, d := range stack.Dependencies {
		m, ok := d.(*cloudassembly.AssetManifestArtifact)
		if !ok {
			continue
		}
		manifest, err := m.ReadManifest()
		if err != nil {
			return err
		}
		for _, a := range manifest.Entries() {
			if f, ok := a.(*cloudassembly.FileAssetEntry); !ok || !strings.HasSuffix(f.Source.Path, ".template.json") {
				continue
			}
			if err := s.checkVersion(ctx, m, stack); err != nil {
				return err
			}
			e, err := s.entry(ctx, m, a, stack)
			if err != nil {
				return err
			}
			if err := s.publisher.Build(ctx, e); err != nil {
				return err
			}
			allow, err := s.allowCrossAccount(ctx, stack, e.Env)
			if err != nil {
				return err
			}
			if err := s.publisher.Publish(ctx, e, assets.PublishOptions{AllowCrossAccount: allow}); err != nil {
				return err
			}
		}
	}
	return nil
}

// publishAdded builds and then publishes each asset [cfnstack.BodyParameter] added to m for stack, whose resolved environment is env: the template too large to pass directly, before the change set is created, for a deployment and for the change sets of a diff and of online validation: upstream's publishAssets of its legacy asset manifest, here through the action's publisher, a build then a publish.
// The assets' sources are relative to the assembly's directory; their messages carry no stack name and no span, and they are published with the cross-account rule of env, unforced, as upstream's are.
func (s *assetSteps) publishAdded(ctx context.Context, stack *cloudassembly.Stack, env cloudassembly.Environment, m *assets.Manifest) error {
	entries := m.Entries()
	if len(entries) == 0 {
		return nil
	}
	allow, err := s.allowCrossAccount(ctx, stack, env)
	if err != nil {
		return err
	}
	for _, a := range entries {
		// The manifest is the deployment's own, kept apart from the assembly's manifests, as upstream's publisher for it is a new one.
		e := assets.Entry{Dir: stack.Assembly.Dir, Asset: a, Env: env, Manifest: fmt.Sprintf("%p", m)}
		if err := s.publisher.Build(ctx, e); err != nil {
			return err
		}
		if err := s.publisher.Publish(ctx, e, assets.PublishOptions{AllowCrossAccount: allow}); err != nil {
			return err
		}
	}
	return nil
}

// publish publishes the node's asset to its destination in a CDK_TOOLKIT_I5220 span, with the cross-account rule of its stack's environment, uploading it even when the destination has it already if force is set: upstream's publishAsset function and publishSingleAsset.
// The bootstrap version isn't checked again, as upstream's isn't, since the build checked it.
func (s *assetSteps) publish(ctx context.Context, n *workgraph.AssetPublishNode, force bool) error {
	span, err := iohelper.Begin(ctx, s.io, iohelper.SpanPublishAsset, iohost.PublishAsset{Asset: n.Entry})
	if err != nil {
		return err
	}
	if err := s.publishInSpan(ctx, n, force); err != nil {
		// The span ends when the publish fails too, under WithoutCancel, since it is cleanup, which fixes an upstream defect (K.3-D10, #82): upstream ends it only on success, so a host timing the publish waits for an end that never comes.
		// Its own error is dropped, as the publish's is returned.
		_, _ = span.End(context.WithoutCancel(ctx), iohost.SpanEnd{})
		return err
	}
	_, err = span.End(ctx, iohost.SpanEnd{})
	return err
}

// publishInSpan is the work of publish inside its span.
func (s *assetSteps) publishInSpan(ctx context.Context, n *workgraph.AssetPublishNode, force bool) error {
	e, err := s.entry(ctx, n.Manifest, n.Entry, n.ParentStack)
	if err != nil {
		return err
	}
	allow, err := s.allowCrossAccount(ctx, n.ParentStack, e.Env)
	if err != nil {
		return err
	}
	return s.publisher.Publish(ctx, e, assets.PublishOptions{AllowCrossAccount: allow, Force: force})
}

// isPublished reports whether the node's destination has its asset already, for [workgraph.Graph.RemovePublished]: upstream's isSingleAssetPublished.
//
// It reads the cross-account rule of the stack's environment, as publish does, once per environment, and passes it on, so that where cross-account publishing is forbidden an object in another account's bucket isn't published, and its publish runs and refuses the bucket, which fixes an upstream defect (H.2-D5, #63): upstream's check doesn't look at the bucket's owner, and never reads the toolkit stack for the rule.
func (s *assetSteps) isPublished(ctx context.Context, n *workgraph.AssetPublishNode) (bool, error) {
	e, err := s.entry(ctx, n.Manifest, n.Entry, n.ParentStack)
	if err != nil {
		return false, err
	}
	allow, err := s.allowCrossAccount(ctx, n.ParentStack, e.Env)
	if err != nil {
		return false, err
	}
	return s.publisher.IsPublished(ctx, e, allow)
}

// entry returns the publisher's entry for asset a of manifest m, whose stack is stack: the manifest's directory, the stack's environment, resolved, and its name, which starts the publisher's messages, as upstream's cachedPublisher is given them.
func (s *assetSteps) entry(ctx context.Context, m *cloudassembly.AssetManifestArtifact, a cloudassembly.AssetEntry, stack *cloudassembly.Stack) (assets.Entry, error) {
	env, err := s.access.ResolveStackEnvironment(ctx, stack)
	if err != nil {
		return assets.Entry{}, err
	}
	return assets.Entry{Dir: filepath.Dir(m.File), Asset: a, Env: env, StackName: stack.StackName, Manifest: m.File}, nil
}

// allowCrossAccount reports whether assets may be published to a bucket another account owns in env, the stack's environment, resolved: upstream's allowCrossAccountAssetPublishingForEnv.
// It reads the environment's toolkit stack through the stack's deploy role, for reading, once per environment.
func (s *assetSteps) allowCrossAccount(ctx context.Context, stack *cloudassembly.Stack, env cloudassembly.Environment) (bool, error) {
	return s.crossAccount.get(env.Account+":"+env.Region, func() (bool, error) {
		t, err := s.access.ForStack(ctx, stack, awsauth.ForReading)
		if err != nil {
			return false, err
		}
		info, err := s.registry.For(t.Environment, t.Config).Toolkit(ctx)
		if err != nil {
			return false, err
		}
		return assets.AllowCrossAccount(info), nil
	})
}

// cache is a concurrency-safe cache of values by key, whose concurrent lookups of one key share the work; a failed lookup is not cached.
type cache[V any] struct {
	mu    sync.Mutex
	m     map[string]V
	group singleflight.Group
}

func (c *cache[V]) get(key string, lookup func() (V, error)) (V, error) {
	c.mu.Lock()
	v, ok := c.m[key]
	c.mu.Unlock()
	if ok {
		return v, nil
	}
	out, err, _ := c.group.Do(key, func() (any, error) {
		v, err := lookup()
		if err != nil {
			return v, err
		}
		c.mu.Lock()
		if c.m == nil {
			c.m = map[string]V{}
		}
		c.m[key] = v
		c.mu.Unlock()
		return v, nil
	})
	if err != nil {
		var zero V
		return zero, err
	}
	return out.(V), nil
}
