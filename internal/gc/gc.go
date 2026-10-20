// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package gc

import (
	"context"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/bootstrap"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
)

// Action is what a collection does with the unused assets it finds: upstream's GcAction, without the actions that delete, which part 2 of M.3 adds.
type Action int

const (
	// ActionPrint reports the unused assets, and changes nothing.
	ActionPrint Action = iota + 1

	// ActionTag tags the unused assets, when there is a rollback buffer, and untags those in use again.
	ActionTag
)

// tags reports whether the action tags and untags assets: upstream's permissionToTag.
func (a Action) tags() bool {
	return a == ActionTag
}

// AssetType is which assets a collection looks at.
type AssetType int

const (
	// TypeAll is the objects in the bootstrap bucket, then the images in the bootstrap repository.
	TypeAll AssetType = iota
	// TypeS3 is the objects in the bootstrap bucket.
	TypeS3
	// TypeECR is the images in the bootstrap repository.
	TypeECR
)

// Options are a collection's options: upstream's GarbageCollectorProps, without the environment, credentials and host, which [Collect] takes.
type Options struct {
	Action Action
	Type   AssetType

	// RollbackBufferDays is how many days an unused asset stays tagged before it may be deleted; with none, nothing is tagged.
	// A negative value is refused (M.3-D4).
	RollbackBufferDays float64

	// CreatedBufferDays protects assets written less than this many days before the pass starts; zero protects none but those written since.
	// A negative value is refused (M.3-D4).
	CreatedBufferDays float64

	// ToolkitStackName names the environment's toolkit stack; empty means [bootstrap.DefaultToolkitStackName].
	ToolkitStackName string
}

// The tags that mark an asset as unused since a time, which the CDK CLI reads and writes too.
const (
	s3IsolatedTag  = "aws-cdk:isolated"
	ecrIsolatedTag = "aws-cdk.isolated" // ':' isn't valid in an ECR tag
)

// batchSize is the least number of assets a batch holds, unless the listing runs out first.
const batchSize = 1000

// Collect looks for the assets in env's bootstrap bucket and repository that no live stack refers to, and reports or tags them as opts.Action says: upstream's GarbageCollector.garbageCollect.
// env must be resolved, and cfg its base credentials for writing, never a deploy role.
//
// A negative buffer fails with a [cdkerr.Error] of Kind [cdkerr.KindToolkit] naming the option, before anything is sent or read, which fixes an upstream defect (M.3-D4, #95): upstream checks neither, so a negative rollback buffer counts as none, and a negative created buffer puts the cutoff after the start, so that it protects nothing, not even the assets a deployment in progress has just uploaded.
// Part 1 has no public action, so Collect refuses it, where the recommendation has the public action refuse it.
//
// It fails with a [cdkerr.Error] of Kind [cdkerr.KindToolkit]: Code "StackRefreshFailed" when the stacks can't be read at the start, the toolkit stack's errors when it can't be found, and otherwise Code "GarbageCollectionFailed"; each wraps its cause, so that errors.As finds an AWS error (M.3-D5).
// A cancelled collection's error satisfies errors.Is(err, ctx.Err()).
func Collect(ctx context.Context, io *iohelper.Helper, env cloudassembly.Environment, cfg aws.Config, opts Options) error {
	if err := refuseNegative("RollbackBufferDays", opts.RollbackBufferDays); err != nil {
		return err
	}
	if err := refuseNegative("CreatedBufferDays", opts.CreatedBufferDays); err != nil {
		return err
	}
	collectS3 := opts.Type == TypeS3 || opts.Type == TypeAll
	collectECR := opts.Type == TypeECR || opts.Type == TypeAll
	if err := io.Debugf(ctx, "%t %t", collectS3, collectECR); err != nil {
		return err
	}
	info, err := bootstrap.NewRegistry(opts.ToolkitStackName, io).For(env, cfg).Toolkit(ctx)
	if err != nil {
		return err
	}
	stack, err := info.Stack()
	if err != nil {
		return err
	}
	c := &collector{
		io:      io,
		opts:    opts,
		toolkit: info,
		active:  &activeAssets{},
		s3:      s3.NewFromConfig(cfg, awsauth.S3Options),
		ecr:     ecr.NewFromConfig(cfg),
	}
	qualifier := stack.Parameters()["Qualifier"]
	cfn := cloudformation.NewFromConfig(cfg, awsauth.CloudFormationOptions)
	if err := refreshStacks(ctx, cfn, io, c.active, qualifier); err != nil {
		return err
	}
	c.refresh = newRefresher(cfn, io, c.active, qualifier)
	c.refresh.start(ctx)
	defer c.refresh.stop()

	if collectS3 {
		if err := c.collectS3(ctx); err != nil {
			return failed("GarbageCollectionFailed", "", err)
		}
	}
	if collectECR {
		if err := c.collectECR(ctx); err != nil {
			return failed("GarbageCollectionFailed", "", err)
		}
	}
	return nil
}

// refuseNegative returns the error for the buffer option name when its days are negative.
func refuseNegative(name string, days float64) error {
	if days < 0 {
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("%s must not be negative, got %v", name, days)}
	}
	return nil
}

// collector is one collection's state.
type collector struct {
	io      *iohelper.Helper
	opts    Options
	toolkit *bootstrap.ToolkitInfo
	active  *activeAssets
	refresh *refresher
	s3      S3
	ecr     ECR
}

// failed returns err as upstream wraps an error in a ToolkitError, with Code code and the text msg, but keeping err as its cause, so that errors.Is and errors.As find it, a cancellation's included (G.10).
// A pass's error is wrapped twice, as S3GarbageCollectionFailed or EcrGarbageCollectionFailed and then as GarbageCollectionFailed, as upstream's is.
//
// The cause is kept, which fixes an upstream defect (M.3-D5, #95): upstream passes the error where the constructor takes a message, so the cause is lost and only its text, "<name>: <message>", is kept, stringified once more at each wrapping.
func failed(code, msg string, err error) error {
	return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: code, Msg: msg, Err: err}
}

// debug sends each line as a debug message, in order.
func (c *collector) debug(ctx context.Context, lines ...string) error {
	for _, l := range lines {
		if err := c.io.Debugf(ctx, "%s", l); err != nil {
			return err
		}
	}
	return nil
}

// now returns the current time in milliseconds, as Date.now() does.
func now() int64 {
	return time.Now().UnixMilli()
}
