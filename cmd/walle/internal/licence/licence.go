// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

// Package licence holds the header every Go file in the repository starts with, and adds it to a file's source (L.6, ADR 0002).
//
// The header is the copyright and SPDX lines, then, on a file that ports upstream code, a blank comment line and the derivation line, which says the file is derived from the AWS CDK and modified, as Apache-2.0's section 4(b) asks of modified files.
// It ends with a blank line, so godoc never takes it for the package comment, and it comes before any //go:build line or "Code generated" comment, which Go only requires to come before the package clause.
// A tool can check the first two lines; only a reader knows whether a file ports upstream, so the derivation line is added on request and checked in review.
package licence

import (
	"bytes"
	"errors"
)

const (
	// Copyright is the header's first line.
	Copyright = "// Copyright 2026 Asteroid Computing"

	// SPDX is the header's second line.
	SPDX = "// SPDX-License-Identifier: Apache-2.0"

	// Derived is the line a file that ports upstream code adds below the first two, after a blank comment line.
	Derived = "// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE."
)

// Header returns the header's lines, each ending in a newline, with the derivation line when derived is true, and without the blank line that separates the header from what follows.
func Header(derived bool) string {
	h := Copyright + "\n" + SPDX + "\n"
	if derived {
		h += "//\n" + Derived + "\n"
	}
	return h
}

// Check returns an error if src doesn't start with the copyright and SPDX lines, or if the comment lines they start aren't followed by a blank line.
func Check(src []byte) error {
	lines := bytes.SplitAfter(src, []byte("\n"))
	if len(lines) < 2 || string(lines[0]) != Copyright+"\n" || string(lines[1]) != SPDX+"\n" {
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

// Add returns src with the header added, and whether it changed.
// A file without the header gets it, followed by a blank line; a file that has it gets the derivation line when derived is true and it lacks one.
// A file whose header is malformed, as [Check] reports it, is an error, and so is a file that starts with something else on the same line as the header would.
func Add(src []byte, derived bool) ([]byte, bool, error) {
	if !bytes.HasPrefix(src, []byte(Copyright+"\n")) {
		if bytes.HasPrefix(src, []byte("// Copyright")) {
			return nil, false, errors.New("starts with a different copyright line")
		}
		return append([]byte(Header(derived)+"\n"), src...), true, nil
	}
	if err := Check(src); err != nil {
		return nil, false, err
	}
	if !derived || bytes.Contains(headerBlock(src), []byte(Derived+"\n")) {
		return src, false, nil
	}
	head := Copyright + "\n" + SPDX + "\n"
	return append([]byte(Header(true)), src[len(head):]...), true, nil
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
