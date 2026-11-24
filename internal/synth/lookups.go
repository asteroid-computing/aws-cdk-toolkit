// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package synth

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/contextprovider"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// LookupOptions are the options for [WithLookups].
type LookupOptions struct {
	// DisableLookups fails a synthesis that reports missing context, rather than looking it up.
	DisableLookups bool

	// UpdateContext saves the values the lookups found, for the next synthesis to read.
	UpdateContext func(ctx context.Context, updates []contextprovider.Update) error

	// Providers are the options for looking up values.
	Providers contextprovider.Options
}

// WithLookups produces an assembly, and while its manifest lists missing context, looks the context up, saves it, and produces it again: upstream's ContextAwareCloudAssemblySource.
//
// It stops looking up when the missing keys are a set it has seen before, and returns that assembly with its context still missing, as upstream gives up when it stops making progress.
// Upstream compares only with the previous round, so a set that alternates between two values loops forever.
//
// With opts.DisableLookups, missing context fails with the [cdkerr.ErrContextLookupsDisabled] error.
// A context that is done before a round starts returns its error, the bare ctx.Err(), without producing, as upstream checks its abort signal before each round and throws the bare AbortError; unlike a build cancelled while it runs, it isn't wrapped in an AssemblyError, since nothing was synthesized.
func WithLookups(ctx context.Context, io *iohelper.Helper, produce func(context.Context) (*Assembly, error), opts LookupOptions) (*Assembly, error) {
	var seen [][]string
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		a, err := produce(ctx)
		if err != nil {
			return nil, err
		}
		if len(a.Manifest.Missing) == 0 {
			return a, nil
		}
		keys := MissingKeys(a.Assembly)
		if opts.DisableLookups {
			a.Close()
			return nil, &cdkerr.Error{
				Kind: cdkerr.KindToolkit,
				Code: cdkerr.CodeContextLookupsDisabled,
				Msg:  fmt.Sprintf("context lookups have been disabled. Make sure all necessary context is already in 'cdk.context.json' by running 'cdk synth' on a machine with sufficient AWS credentials and committing the result. Missing context keys: '%s'", strings.Join(keys, ", ")),
			}
		}
		set := slices.Sorted(slices.Values(keys))
		if slices.ContainsFunc(seen, func(s []string) bool { return slices.Equal(s, set) }) {
			if err := io.Notify(ctx, iohost.AssemblyI0240.Msg("Not making progress trying to resolve environmental context. Giving up.", iohost.MissingContext{MissingKeys: keys})); err != nil {
				a.Close()
				return nil, err
			}
			return a, nil
		}
		seen = append(seen, set)

		if err := lookupRound(ctx, io, a, keys, opts); err != nil {
			a.Close()
			return nil, err
		}
		// Release the read lock, so the next synthesis can take the write lock.
		if err := a.Close(); err != nil {
			return nil, err
		}
	}
}

// lookupRound looks up the context a is missing and saves it.
// A round ctx cuts short saves the values found before, so that the next synthesis needn't look them up again, and returns ctx's error (G.10).
func lookupRound(ctx context.Context, io *iohelper.Helper, a *Assembly, keys []string, opts LookupOptions) error {
	if err := io.Notify(ctx, iohost.AssemblyI0241.Msg("Some context information is missing. Fetching...", iohost.MissingContext{MissingKeys: keys})); err != nil {
		return err
	}
	updates, err := contextprovider.ProvideValues(ctx, io, a.Manifest.Missing, opts.Providers)
	if err != nil && ctx.Err() != nil && len(updates) > 0 {
		return errors.Join(err, opts.UpdateContext(context.WithoutCancel(ctx), updates))
	}
	if err != nil {
		return err
	}
	payload := iohost.UpdatedContext{Context: map[string]jsontext.Value{}}
	for _, u := range updates {
		payload.Context[u.Key] = u.Value
	}
	if err := io.Notify(ctx, iohost.AssemblyI0042.Msg("Writing context updates...", payload)); err != nil {
		return err
	}
	return opts.UpdateContext(ctx, updates)
}
