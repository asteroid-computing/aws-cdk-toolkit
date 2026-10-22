// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkit"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// lockResult is the one JSON line `actioncheck lock` prints for each synthesis.
type lockResult struct {
	OK    bool   `json:"ok,omitzero"`
	Held  bool   `json:"held,omitzero"`  // the read lock is held until standard input closes
	Code  string `json:"code,omitzero"`  // the lock error's code, such as ConcurrentWriteLock
	Error string `json:"error,omitzero"` // any error's message
}

// lockCheck is the toolkit's side of `./walle compare interop` (L.3-D2): it synthesizes once, and prints a [lockResult] as one line of JSON.
//
//	actioncheck lock -app <command> -out <dir>  synthesize the app into dir, holding the write lock for as long as the app runs
//	actioncheck lock -dir <dir> [-hold]         synthesize from the assembly in dir, under a read lock; with -hold, keep it until stdin closes
//
// A synthesis a lock refuses is a result, not a failure; any other error is a failure.
// The app gets no default environment and no lookups, so nothing calls AWS.
func lockCheck(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("actioncheck lock", flag.ContinueOnError)
	app := fs.String("app", "", "the CDK app's command")
	out := fs.String("out", "", "the app's output directory")
	dir := fs.String("dir", "", "an assembly directory")
	hold := fs.Bool("hold", false, "keep the read lock on -dir until standard input closes")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var src toolkit.Source
	switch {
	case *app != "" && *out != "" && *dir == "" && !*hold:
		src = toolkit.FromCdkApp(*app, toolkit.CdkAppOptions{Outdir: *out, ContextStore: toolkit.MemoryContext(nil), DisableDefaultEnvironment: true, DisableLookups: true})
	case *dir != "" && *app == "" && *out == "":
		src = toolkit.FromAssemblyDirectory(*dir, toolkit.AssemblyDirectoryOptions{AllowMissingContext: true})
	default:
		return errors.New("usage: actioncheck lock -app <command> -out <dir> | -dir <dir> [-hold]")
	}
	tk, err := toolkit.New(toolkit.Options{Host: &toolkittest.Recorder{}})
	if err != nil {
		return err
	}
	a, err := tk.Synth(ctx, src, toolkit.SynthOptions{})
	if err != nil {
		var e *cdkerr.Error
		if !errors.As(err, &e) || e.Kind != cdkerr.KindLock {
			return err
		}
		return writeResult(stdout, lockResult{Code: e.Code, Error: err.Error()})
	}
	if *hold {
		if err := writeResult(stdout, lockResult{OK: true, Held: true}); err != nil {
			a.Close()
			return err
		}
		if _, err := io.Copy(io.Discard, bufio.NewReader(stdin)); err != nil {
			a.Close()
			return err
		}
	}
	if err := a.Close(); err != nil {
		return fmt.Errorf("releasing the lock: %w", err)
	}
	if *hold {
		return nil
	}
	return writeResult(stdout, lockResult{OK: true})
}

func writeResult(w io.Writer, r lockResult) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}
