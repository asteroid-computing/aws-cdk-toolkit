// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package synth produces cloud assemblies for the toolkit's sources: from an existing directory, by running a CDK app, or by calling an in-process builder, with the lookup loop around the last two.
//
// Every assembly it produces is held under a read lock on its directory (package lock) until it is closed, so nothing synthesizes into the directory while it is in use.
// Upstream's ReadableCloudAssembly, CachedCloudAssembly and BorrowedAssembly are the one [Assembly] type here.
package synth

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/lock"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// Assembly is a loaded cloud assembly, held under a read lock on its directory until Close.
type Assembly struct {
	*cloudassembly.Assembly

	lock *lock.Lock

	// remove is the directory Close removes, if any: the output directory, which a builder's assembly need not be in.
	remove string

	closeOnce sync.Once
	closeErr  error
}

// Close releases the read lock, and removes the output directory if it was a temporary one.
// Closing again does nothing.
func (a *Assembly) Close() error {
	a.closeOnce.Do(func() {
		a.closeErr = a.lock.Release()
		if a.remove != "" {
			if err := os.RemoveAll(a.remove); err != nil {
				a.closeErr = errors.Join(a.closeErr, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: "removing " + a.remove, Err: err})
			}
		}
	})
	return a.closeErr
}

// DirectoryOptions are the options for [FromDirectory].
type DirectoryOptions struct {
	// SkipVersionCheck loads an assembly whose schema version is newer than this module reads.
	SkipVersionCheck bool

	// AllowMissingContext accepts an assembly whose manifest still lists missing context.
	AllowMissingContext bool
}

// FromDirectory loads the cloud assembly in dir, under a read lock, without synthesizing: upstream's fromAssemblyDirectory.
//
// It fails with a [cdkerr.Error] of Kind [cdkerr.KindLock] if something is synthesizing into dir, of Code [cdkerr.CodeAssemblyVersionMismatch] if the assembly is newer than this module reads, and of Kind [cdkerr.KindAssembly] if it cannot be loaded or still lists missing context.
func FromDirectory(ctx context.Context, io *iohelper.Helper, dir string, opts DirectoryOptions) (*Assembly, error) {
	if err := io.Notify(ctx, iohost.AssemblyI0150.Msg("Using the pre-synthesized cloud assembly in "+dir, nil)); err != nil {
		return nil, err
	}
	l, err := lock.Read(dir)
	if err != nil {
		return nil, err
	}
	a, err := load(ctx, io, dir, l, cloudassembly.LoadOptions{SkipVersionCheck: opts.SkipVersionCheck})
	if err != nil {
		return nil, err
	}
	if len(a.Manifest.Missing) > 0 && !opts.AllowMissingContext {
		a.Close()
		return nil, &cdkerr.Error{
			Kind: cdkerr.KindAssembly,
			Code: "AssemblyError",
			Msg:  fmt.Sprintf("assembly contains missing context. Make sure all necessary context is already in 'cdk.context.json' by running 'cdk synth' on a machine with sufficient AWS credentials and committing the result. Missing context keys: '%s'", strings.Join(MissingKeys(a.Assembly), ", ")),
		}
	}
	return a, nil
}

// load loads the assembly in dir, which l locks, and returns it holding l; on failure it releases l.
// A version mismatch is reported to the host before it is returned, as upstream reports it.
func load(ctx context.Context, io *iohelper.Helper, dir string, l *lock.Lock, opts cloudassembly.LoadOptions) (*Assembly, error) {
	ca, err := cloudassembly.Load(dir, opts)
	if err != nil {
		l.Release()
		if errors.Is(err, cdkerr.ErrAssemblyVersionMismatch) {
			msg := iohost.AssemblyE1111.Msg("This AWS CDK Toolkit is not compatible with the AWS CDK library used by your application. Please upgrade to the latest version.", iohost.ErrorPayload{Err: err})
			if nerr := io.Notify(ctx, msg); nerr != nil {
				return nil, nerr
			}
		}
		return nil, err
	}
	return &Assembly{Assembly: ca, lock: l}, nil
}

// MissingKeys returns the keys of the context the assembly's manifest lists as missing, each once, in manifest order.
func MissingKeys(a *cloudassembly.Assembly) []string {
	var keys []string
	for _, m := range a.Manifest.Missing {
		if !slices.Contains(keys, m.Key) {
			keys = append(keys, m.Key)
		}
	}
	return keys
}
