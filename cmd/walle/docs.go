// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// modulePath is the library's module path, under which pkgsite serves its packages.
const modulePath = "github.com/asteroid-computing/aws-cdk-toolkit"

// docsCmd serves the library's package documentation as pkg.go.dev shows it.
type docsCmd struct {
	Addr string `default:"localhost:8080" help:"Address to serve on."`
	Open bool   `help:"Open the documentation in a browser."`
}

func (c *docsCmd) Run(ctx context.Context, r *repo) error {
	pkgsite, err := toolPath(r, "pkgsite")
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "walle: serving the documentation of the working tree at %s (Ctrl-C stops it)\n", c.url())
	err = run(r.root, pkgsite, c.args()...)
	// pkgsite runs until it is interrupted, which the terminal delivers to it as well as to walle, so it exits with a signal's status.
	var exit *exec.ExitError
	if ctx.Err() != nil && errors.As(err, &exit) {
		return nil
	}
	return err
}

// args returns pkgsite's arguments: it serves the module in the working directory, from disk.
func (c *docsCmd) args() []string {
	args := []string{"-http", c.Addr}
	if c.Open {
		args = append(args, "-open")
	}
	return append(args, ".")
}

// url returns where the documentation is served, with localhost for an address that names no host.
func (c *docsCmd) url() string {
	addr := c.Addr
	if strings.HasPrefix(addr, ":") {
		addr = "localhost" + addr
	}
	return "http://" + addr + "/" + modulePath
}
