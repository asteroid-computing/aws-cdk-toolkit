// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"os"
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
	fmt.Fprintf(os.Stderr, "walle: serving the documentation of the working tree at http://%s/%s (Ctrl-C stops it)\n", c.Addr, modulePath)
	err = run(r.root, pkgsite, c.args()...)
	// pkgsite runs until it is interrupted, which the terminal delivers to it as well as to walle.
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// args returns pkgsite's arguments: it serves the module in the working directory, as a module the pkgsite.dev proxy has never seen.
func (c *docsCmd) args() []string {
	args := []string{"-http", c.Addr}
	if c.Open {
		args = append(args, "-open")
	}
	return append(args, ".")
}
