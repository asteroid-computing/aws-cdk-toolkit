// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package assets

import (
	"context"
	"errors"
	"sync"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/aws/smithy-go"
	"golang.org/x/sync/singleflight"
)

// Publisher builds and publishes the assets of one action: upstream's AssetPublishing, its file and container image handlers, and toolkit-lib's PublishingAws and cachedPublisher.
// One Publisher serves every stack and manifest of the action (H.2-D1).
// It is safe for concurrent use; the work graph's workers share it.
type Publisher struct {
	io     *iohelper.Helper
	access *awsauth.Access
	docker Docker

	accounts    cache[string]
	ownerships  cache[ownership]
	encryptions cache[bucketEncryption]
	packages    cache[packaged]  // by manifest directory and asset ID (H.2-D4)
	repos       cache[imageRepo] // by imageKey
	images      cache[imageInit] // by imageKey
	logins      registryLogins   // for the whole action (H.3-D3)

	mu    sync.Mutex
	local map[string]string // the local image each container image asset's build made, by buildKey (H.3-D4)
}

// New returns a publisher that sends its messages with io, reaches each destination through access, and builds and pushes container images with docker.
func New(io *iohelper.Helper, access *awsauth.Access, docker Docker) *Publisher {
	return &Publisher{io: io, access: access, docker: docker, local: map[string]string{}}
}

// Entry is an asset entry with what building and publishing it needs.
type Entry struct {
	// Dir is the directory of the asset's manifest, which its source's path is relative to.
	Dir string

	// Asset is the asset and one of its destinations: a *cloudassembly.FileAssetEntry or a *cloudassembly.DockerImageAssetEntry.
	Asset cloudassembly.AssetEntry

	// Env is the environment of the stack whose asset it is, resolved, which the destination's placeholders are resolved with and whose account and region it is published to unless it names its own region.
	Env cloudassembly.Environment

	// StackName starts each message, as "<stack name>: "; empty for none.
	StackName string

	// Manifest identifies the asset manifest the entry is in, such as the manifest's file.
	Manifest string
}

// PublishOptions are the options for [Publisher.Publish].
type PublishOptions struct {
	// AllowCrossAccount allows publishing to a bucket another account owns: [AllowCrossAccount]'s answer for the stack's environment.
	// Its zero value forbids it, where upstream's default allows it; the toolkit always passes upstream's answer.
	AllowCrossAccount bool

	// Force uploads the asset even when the destination has it already.
	Force bool
}

// Build builds e's asset, sending a start message and then a success or failure message, as upstream's buildEntry does.
// Building a file asset only checks its source: packaging happens when it is published, as upstream's does.
// Building a container image logs in to the destination's registry and makes the local image, which every destination's publish tags and pushes, whether or not a destination has the image already (H.3-D4).
//
// A failure is a [cdkerr.KindToolkit] error with Code "AssetBuildFailed", which wraps this entry's error only, where upstream's carries every failure the manifest's publisher has had (Epic H's EH-5).
func (p *Publisher) Build(ctx context.Context, e Entry) error {
	label := e.Asset.Label(false)
	if err := p.event(ctx, e, iohost.AssetEventStart, "Building "+label); err != nil {
		return err
	}
	var err error
	switch a := e.Asset.(type) {
	case *cloudassembly.FileAssetEntry:
		err = validateFile(a)
	case *cloudassembly.DockerImageAssetEntry:
		err = p.buildImage(ctx, e, a)
	}
	if notify, ok := errors.AsType[notifyError](err); ok {
		return notify.err
	}
	if err != nil {
		if nerr := p.event(ctx, e, iohost.AssetEventFail, errorText(err)); nerr != nil {
			return nerr
		}
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "AssetBuildFailed", Msg: "Failed to build asset " + label, Err: err}
	}
	return p.event(ctx, e, iohost.AssetEventSuccess, "Built "+label)
}

// Publish publishes e's asset to its destination, sending a start message and then a success or failure message, as upstream's publishEntry does.
//
// A failure is a [cdkerr.KindToolkit] error with Code "AssetPublishFailed", which wraps this entry's error only (Epic H's EH-5).
func (p *Publisher) Publish(ctx context.Context, e Entry, opts PublishOptions) error {
	label := e.Asset.Label(true)
	if err := p.event(ctx, e, iohost.AssetEventStart, "Publishing "+label); err != nil {
		return err
	}
	var err error
	switch a := e.Asset.(type) {
	case *cloudassembly.FileAssetEntry:
		err = p.publishFile(ctx, e, a, opts)
	case *cloudassembly.DockerImageAssetEntry:
		// A container image ignores opts, as upstream's handler does: the bootstrap repository's tags are immutable, so a published tag can't be replaced.
		err = p.publishImage(ctx, e, a)
	}
	if notify, ok := errors.AsType[notifyError](err); ok {
		return notify.err
	}
	if err != nil {
		if nerr := p.event(ctx, e, iohost.AssetEventFail, errorText(err)); nerr != nil {
			return nerr
		}
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "AssetPublishFailed", Msg: "Failed to publish asset " + label, Err: err}
	}
	return p.event(ctx, e, iohost.AssetEventSuccess, "Published "+label)
}

// IsPublished reports whether e's destination has its asset already, as upstream's isEntryPublished does; the work graph's pruning calls it before a run (I.2).
// allowCrossAccount is [AllowCrossAccount]'s answer for the stack's environment.
//
// A failure to check counts as not published, after a debug message, as upstream's does; only a failure to send a message is returned, and, for a file asset, an invalid source or a failure to resolve the destination's placeholders.
func (p *Publisher) IsPublished(ctx context.Context, e Entry, allowCrossAccount bool) (bool, error) {
	var ok bool
	var err error
	switch a := e.Asset.(type) {
	case *cloudassembly.FileAssetEntry:
		ok, err = p.fileIsPublished(ctx, e, a, allowCrossAccount)
	case *cloudassembly.DockerImageAssetEntry:
		ok, err = p.imageIsPublished(ctx, e, a)
	}
	if notify, isNotify := errors.AsType[notifyError](err); isNotify {
		return false, notify.err
	}
	return ok, err
}

// notifyError is a host's failure to take a message, which fails the action rather than the asset.
type notifyError struct{ err error }

func (e notifyError) Error() string { return e.err.Error() }
func (e notifyError) Unwrap() error { return e.err }

// errorText returns err's text as upstream's messages carry an error's message: an AWS error's message without the SDK's operation and request details, and Go's text otherwise.
func errorText(err error) string {
	if e, ok := errors.AsType[smithy.APIError](err); ok {
		if e.ErrorMessage() != "" {
			return e.ErrorMessage()
		}
		return e.ErrorCode()
	}
	return err.Error()
}

// event sends a message about e: upstream's progressEvent, as toolkit-lib's listener turns it into a message.
// Upstream's shell_stdout, shell_stderr and shell_close events are dropped by that listener; here a command's output lines are sent (Epic H's EH-2), and its close is never sent.
func (p *Publisher) event(ctx context.Context, e Entry, t iohost.AssetEventType, text string) error {
	code := iohost.AssetsI5271
	switch t {
	case iohost.AssetEventStart:
		code = iohost.AssetsI5270
	case iohost.AssetEventSuccess:
		code = iohost.AssetsI5275
	case iohost.AssetEventFail:
		code = iohost.AssetsE5279
	}
	payload := publishEvent(e, t, text)
	return p.io.Notify(ctx, code.Msg(payload.Message, payload))
}

// publishEvent returns the payload of an event about e: upstream's ParallelSafeAssetProgress's, with the entry as its asset, the entry's own progress, 0 until it finishes and 100 when it succeeds or fails, and the stack name of this call's entry.
//
// This fixes three upstream defects (H.2-D8, #63): upstream never sets the asset, though the payload documents it as the asset being published; its percentage counts builds and publishes over the manifest's entries, so it passes 100; and every message starts with the stack name of the first caller of the publisher it keeps per manifest and environment.
func publishEvent(e Entry, t iohost.AssetEventType, text string) iohost.PublishAssetEvent {
	percent := 0
	if t == iohost.AssetEventSuccess || t == iohost.AssetEventFail {
		percent = 100
	}
	msg := string(t) + ": " + text
	if e.StackName != "" {
		msg = e.StackName + ": " + msg
	}
	return iohost.PublishAssetEvent{Type: t, Message: msg, ProgressPercentage: percent, Asset: e.Asset}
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
