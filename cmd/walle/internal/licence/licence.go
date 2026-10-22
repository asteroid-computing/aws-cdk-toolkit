// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

// Package licence holds the header every Go file in the repository starts with, and adds it to a file's source (L.6, ADR 0002).
//
// The header is the copyright and SPDX lines, then, on a file that ports upstream code, a blank comment line and the derivation line, which says the file is derived from the AWS CDK and modified, as Apache-2.0's section 4(b) asks of modified files.
// It ends with a blank line, so godoc never takes it for the package comment, and it comes before any //go:build line or "Code generated" comment, which Go only requires to come before the package clause.
// A tool can check the first two lines; only a reader knows whether a file ports upstream, so the derivation line is added on request and checked in review.
//
// The files in [SemverDir], a port of node-semver, are the one exception: their SPDX line is [SemverSPDX], and their derivation line, always present, is [SemverDerived].
package licence

import (
	"bytes"
	"errors"
	"path"
)

const (
	// Copyright is the header's first line.
	Copyright = "// Copyright 2026 Asteroid Computing"

	// SPDX is the header's second line.
	SPDX = "// SPDX-License-Identifier: Apache-2.0"

	// Derived is the line a file that ports upstream code adds below the first two, after a blank comment line.
	Derived = "// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE."

	// SemverDir is the directory of the port of node-semver, relative to the repository root, whose files carry their own SPDX and derivation lines (approved on L.6, 2026-10-22).
	SemverDir = "internal/notices/semver"

	// SemverSPDX is the second line of the header of a file in [SemverDir].
	SemverSPDX = "// SPDX-License-Identifier: Apache-2.0 AND ISC"

	// SemverDerived is the derivation line of a file in [SemverDir], with the copyright holder node-semver's LICENSE names.
	SemverDerived = "// Portions derived from node-semver (github.com/npm/node-semver), Copyright (c) Isaac Z. Schlueter and Contributors, licensed under the ISC License, and modified; see the LICENSE file beside this one."
)

// Header returns the header's lines, each ending in a newline, with the derivation line when derived is true, and without the blank line that separates the header from what follows.
func Header(derived bool) string {
	return header(SPDX, derivation(derived))
}

// HeaderFor returns the header of the Go file at name, a slash-separated path relative to the repository root: [Header] for most files, and for a file in [SemverDir] the node-semver header, whose derivation line is always there.
func HeaderFor(name string, derived bool) string {
	if isSemver(name) {
		return header(SemverSPDX, SemverDerived)
	}
	return Header(derived)
}

func header(spdx, derived string) string {
	h := Copyright + "\n" + spdx + "\n"
	if derived != "" {
		h += "//\n" + derived + "\n"
	}
	return h
}

func derivation(derived bool) string {
	if derived {
		return Derived
	}
	return ""
}

func isSemver(name string) bool {
	return path.Dir(name) == SemverDir
}

// spdxFor returns the SPDX line the Go file at name must have.
func spdxFor(name string) string {
	if isSemver(name) {
		return SemverSPDX
	}
	return SPDX
}

// Check returns an error if src, the Go file at name, a slash-separated path relative to the repository root, doesn't start with the copyright line and the SPDX line its directory calls for, or if the comment lines they start aren't followed by a blank line.
func Check(src []byte, name string) error {
	lines := bytes.SplitAfter(src, []byte("\n"))
	if len(lines) < 2 || string(lines[0]) != Copyright+"\n" || string(lines[1]) != spdxFor(name)+"\n" {
		return errors.New("doesn't start with the licence header")
	}
	for _, l := range lines[2:] {
		if bytes.HasPrefix(l, []byte("//")) {
			continue
		}
		if string(l) != "\n" {
			break
		}
		return nil
	}
	return errors.New("the licence header isn't followed by a blank line")
}

// Add returns src, the Go file at name, a slash-separated path relative to the repository root, with the header added, and whether it changed.
// A file without the header gets [HeaderFor]'s, followed by a blank line; a file that has it gets the derivation line when derived is true, or it is in [SemverDir], and it lacks one.
// A file whose header is malformed, as [Check] reports it, is an error, and so is a file that starts with something else on the same line as the header would.
func Add(src []byte, name string, derived bool) ([]byte, bool, error) {
	if !bytes.HasPrefix(src, []byte(Copyright+"\n")) {
		if bytes.HasPrefix(src, []byte("// Copyright")) {
			return nil, false, errors.New("starts with a different copyright line")
		}
		return append([]byte(HeaderFor(name, derived)+"\n"), src...), true, nil
	}
	if err := Check(src, name); err != nil {
		return nil, false, err
	}
	want := derivation(derived)
	if isSemver(name) {
		want = SemverDerived
	}
	if want == "" || bytes.Contains(headerBlock(src), []byte(want+"\n")) {
		return src, false, nil
	}
	short := header(spdxFor(name), "")
	return append([]byte(header(spdxFor(name), want)), src[len(short):]...), true, nil
}

// headerBlock returns the comment lines src starts with.
func headerBlock(src []byte) []byte {
	n := 0
	for _, l := range bytes.SplitAfter(src, []byte("\n")) {
		if !bytes.HasPrefix(l, []byte("//")) {
			break
		}
		n += len(l)
	}
	return src[:n]
}
