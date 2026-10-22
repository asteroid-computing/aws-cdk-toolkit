// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package gc

import (
	"context"
	"encoding/json/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/jsonjs"
)

// CloudFormation is the part of the CloudFormation API the active set reads.
type CloudFormation interface {
	ListStacks(ctx context.Context, in *cloudformation.ListStacksInput, opts ...func(*cloudformation.Options)) (*cloudformation.ListStacksOutput, error)
	GetTemplateSummary(ctx context.Context, in *cloudformation.GetTemplateSummaryInput, opts ...func(*cloudformation.Options)) (*cloudformation.GetTemplateSummaryOutput, error)
	GetTemplate(ctx context.Context, in *cloudformation.GetTemplateInput, opts ...func(*cloudformation.Options)) (*cloudformation.GetTemplateOutput, error)
}

// activeAssets is the text of every live stack, in which an asset that is in use is named: upstream's ActiveAssetCache.
// Texts are only ever added, so a stack deleted during a run keeps its assets active until the run ends, as upstream's do.
// It is safe for concurrent use.
type activeAssets struct {
	mu    sync.Mutex
	seen  map[string]bool
	texts []string
}

// remember adds texts to the set, all at once.
func (a *activeAssets) remember(texts []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.seen == nil {
		a.seen = map[string]bool{}
	}
	for _, t := range texts {
		if !a.seen[t] {
			a.seen[t] = true
			a.texts = append(a.texts, t)
		}
	}
}

// snapshot returns the texts remembered so far, which one batch is judged against, as upstream judges a batch with no refresh landing in between.
func (a *activeAssets) snapshot() stackTexts {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clip(a.texts)
}

// stackTexts are the texts of the live stacks.
type stackTexts []string

// contains reports whether asset is in any of the texts.
// The empty string is in every text, but in none when there are no texts.
func (s stackTexts) contains(asset string) bool {
	for _, t := range s {
		if strings.Contains(t, asset) {
			return true
		}
	}
	return false
}

// ignoredStatuses are the statuses of stacks whose assets upstream counts as no longer live.
var ignoredStatuses = []types.StackStatus{
	types.StackStatusCreateFailed,
	types.StackStatusDeleteComplete,
	types.StackStatusDeleteInProgress,
	types.StackStatusDeleteFailed,
	types.StackStatusReviewInProgress,
}

// refreshStacks reads every live stack's text into active: upstream's refreshStacks.
// It fails with Code "StackRefreshFailed".
func refreshStacks(ctx context.Context, cfn CloudFormation, io *iohelper.Helper, active *activeAssets, qualifier string) error {
	texts, err := stackTemplates(ctx, cfn, io, qualifier)
	if err != nil {
		return failed("StackRefreshFailed", "Error refreshing stacks", err)
	}
	active.remember(texts)
	return nil
}

// stackTemplates returns the text of each stack outside the ignored statuses, by its ID, that isn't bootstrapped with another qualifier: its template body followed by its parameters as JSON.stringify writes them: upstream's fetchAllStackTemplates.
func stackTemplates(ctx context.Context, cfn CloudFormation, io *iohelper.Helper, qualifier string) ([]string, error) {
	var stacks []string
	var token *string
	for {
		out, err := cfn.ListStacks(ctx, &cloudformation.ListStacksInput{NextToken: token})
		if err != nil {
			return nil, err
		}
		for _, s := range out.StackSummaries {
			if slices.Contains(ignoredStatuses, s.StackStatus) {
				continue
			}
			id := s.StackId
			if id == nil {
				id = s.StackName
			}
			stacks = append(stacks, aws.ToString(id))
		}
		if token = out.NextToken; token == nil {
			break
		}
	}
	if err := io.Debugf(ctx, "Parsing through %d stacks", len(stacks)); err != nil {
		return nil, err
	}
	var texts []string
	for _, stack := range stacks {
		summary, err := cfn.GetTemplateSummary(ctx, &cloudformation.GetTemplateSummaryInput{StackName: aws.String(stack)})
		if err != nil {
			return nil, err
		}
		if otherQualifier(summary.Parameters, qualifier) {
			continue
		}
		tpl, err := cfn.GetTemplate(ctx, &cloudformation.GetTemplateInput{StackName: aws.String(stack)})
		if err != nil {
			return nil, err
		}
		params, err := parametersJSON(summary.Parameters)
		if err != nil {
			return nil, err
		}
		texts = append(texts, aws.ToString(tpl.TemplateBody)+params)
	}
	if err := io.Debugf(ctx, "Done parsing through stacks"); err != nil {
		return nil, err
	}
	return texts, nil
}

// otherQualifier reports whether a stack is certainly bootstrapped with another qualifier than the toolkit stack's, from its BootstrapVersion parameter's default, /cdk-bootstrap/<qualifier>/version: upstream's bootstrapFilter.
// Only a default of exactly four "/"-separated parts, the third not the qualifier, says so; a stack that doesn't say is kept, so that its assets stay active.
func otherQualifier(params []types.ParameterDeclaration, qualifier string) bool {
	if qualifier == "" {
		return false
	}
	for _, p := range params {
		if aws.ToString(p.ParameterKey) != "BootstrapVersion" {
			continue
		}
		if p.DefaultValue == nil {
			return false
		}
		parts := strings.Split(*p.DefaultValue, "/")
		return len(parts) == 4 && parts[2] != qualifier
	}
	return false
}

// parametersJSON returns params as JSON.stringify writes the JavaScript SDK's parameter declarations: each member in the order the SDK sets them, only those present, and "undefined" when the response had no Parameters at all.
//
// M.3-D16: mirrors upstream, approved by the owner (#95): the text "undefined" is part of the stack's text, so an object whose key's prefix is in it, such as "fine", counts as in use; a text can only keep assets, never free one.
func parametersJSON(params []types.ParameterDeclaration) (string, error) {
	if params == nil {
		return "undefined", nil
	}
	type constraints struct {
		AllowedValues []string `json:",omitzero"`
	}
	type declaration struct {
		ParameterKey         *string      `json:",omitzero"`
		DefaultValue         *string      `json:",omitzero"`
		ParameterType        *string      `json:",omitzero"`
		NoEcho               *bool        `json:",omitzero"`
		Description          *string      `json:",omitzero"`
		ParameterConstraints *constraints `json:",omitzero"`
	}
	out := make([]declaration, 0, len(params))
	for _, p := range params {
		d := declaration{ParameterKey: p.ParameterKey, DefaultValue: p.DefaultValue, ParameterType: p.ParameterType, NoEcho: p.NoEcho, Description: p.Description}
		if p.ParameterConstraints != nil {
			d.ParameterConstraints = &constraints{AllowedValues: p.ParameterConstraints.AllowedValues}
		}
		out = append(out, d)
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "", err
	}
	b, err = jsonjs.Stringify(b, "")
	return string(b), err
}

// The background refresh's timings: upstream's 5-minute schedule, and the age past which a batch waits for a refresh, which is also how long it waits.
const (
	refreshInterval = 5 * time.Minute
	refreshHorizon  = 10 * time.Minute
)

// refresher refreshes the active set in the background while a collection runs: upstream's BackgroundStackRefresh.
// The first refresh is 5 minutes after start, and each next one 5 minutes after the last began, or at once if it took longer.
// stop cancels a refresh in progress and waits for it, so that none outlives the collection, where upstream's carries on.
type refresher struct {
	cfn       CloudFormation
	io        *iohelper.Helper
	active    *activeAssets
	qualifier string

	mu     sync.Mutex
	last   int64         // when the last refresh landed, in milliseconds, or when the refresher was made
	landed chan struct{} // closed when the next refresh lands, or fails
	err    error         // the error of the refresh that failed, after which none is made

	cancel context.CancelFunc
	done   chan struct{}
}

func newRefresher(cfn CloudFormation, io *iohelper.Helper, active *activeAssets, qualifier string) *refresher {
	return &refresher{cfn: cfn, io: io, active: active, qualifier: qualifier, last: time.Now().UnixMilli(), landed: make(chan struct{})}
}

// start starts refreshing in the background, until stop or ctx's end.
func (r *refresher) start(ctx context.Context) {
	ctx, r.cancel = context.WithCancel(ctx)
	r.done = make(chan struct{})
	go r.run(ctx)
}

func (r *refresher) run(ctx context.Context) {
	defer close(r.done)
	timer := time.NewTimer(refreshInterval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		began := time.Now()
		if err := refreshStacks(ctx, r.cfn, r.io, r.active, r.qualifier); err != nil {
			r.fail(err)
			return
		}
		r.mu.Lock()
		r.last = time.Now().UnixMilli()
		close(r.landed)
		r.landed = make(chan struct{})
		r.mu.Unlock()
		timer.Reset(max(time.Until(began.Add(refreshInterval)), 0))
	}
}

// fail keeps the error of a background refresh, err, for the next wait to return at once, and wakes a wait in progress, which returns it too.
//
// The error is kept, which fixes an upstream defect (M.3-D8, #95): upstream's refresh runs from a timer, so its failure is an unhandled promise rejection that nothing reports, and no refresh is scheduled after it; the next batch to wait for a refresh fails with StackRefreshTimeout once its wait runs out, 10 minutes later, without the cause.
func (r *refresher) fail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.err = err
	close(r.landed)
}

// noOlderThan returns at once when the last refresh landed no more than d ago, and otherwise waits up to d for the next one: upstream's noOlderThan.
// It fails with Code "StackRefreshTimeout" when none lands in time, or with ctx's error.
// Once a background refresh has failed, it returns that refresh's error, Code "StackRefreshFailed" with its cause, at once, or as soon as the refresh fails when it is waiting for it (M.3-D8).
func (r *refresher) noOlderThan(ctx context.Context, d time.Duration) error {
	r.mu.Lock()
	failed := r.err
	fresh := r.last >= time.Now().UnixMilli()-d.Milliseconds()
	landed := r.landed
	r.mu.Unlock()
	if failed != nil || fresh {
		return failed
	}

	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-landed:
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.err // nil when the refresh landed
	case <-timer.C:
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "StackRefreshTimeout", Msg: "refreshStacks took too long; the background thread likely threw an error"}
	case <-ctx.Done():
		return ctx.Err()
	}
}

// stop stops refreshing, cancelling a refresh in progress, and returns once the background goroutine has.
func (r *refresher) stop() {
	if r.cancel != nil {
		r.cancel()
		<-r.done
	}
}
