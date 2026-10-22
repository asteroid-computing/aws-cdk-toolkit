// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package deploy

import (
	"encoding/json/jsontext"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/jsonjs"
)

// OutputsFile collects the outputs of the stacks a deployment deploys, and writes them in the format of upstream's outputs file (G.11-D1).
// It is safe for concurrent use.
//
// The deploy action makes one once it has selected its stacks, adds each stack's outputs as it deploys, and writes it once, when it returns, however it returns (G.11-D3).
type OutputsFile struct {
	path string

	mu      sync.Mutex
	outputs map[string]map[string]string
}

// NewOutputsFile returns an OutputsFile that writes to path.
func NewOutputsFile(path string) *OutputsFile {
	return &OutputsFile{path: path, outputs: map[string]map[string]string{}}
}

// Add records the outputs of the stack named stackName, its CloudFormation name, replacing any recorded for it before.
// A stack with no outputs is left out of the file, as upstream leaves it out.
func (f *OutputsFile) Add(stackName string, outputs map[string]string) {
	if len(outputs) == 0 {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.outputs[stackName] = maps.Clone(outputs)
}

// Write writes the outputs recorded so far, replacing the file, as upstream's writeJson does: an object of stack names to objects of output keys to values, as JSON.stringify writes it with two-space indentation, and a final newline.
// With no outputs recorded, it writes {}.
//
// Stacks are written in the order of their names, and each stack's outputs in the order of their keys, so that the same deployment writes the same bytes, where upstream writes them in the order the stacks finished and CloudFormation returned the outputs (G.11-D5).
// An output key of digits only comes first, as JavaScript orders it.
// Missing parent directories are created, and the file is written in place, keeping a symbolic link and an existing file's mode (G.11-D7).
//
// It fails with a [cdkerr.KindToolkit] error with Code "OutputsFileWriteFailed", wrapping the file system's error.
func (f *OutputsFile) Write() error {
	b, err := f.format()
	if err == nil {
		if err = os.MkdirAll(filepath.Dir(f.path), 0o755); err == nil {
			err = os.WriteFile(f.path, b, 0o644)
		}
	}
	if err != nil {
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "OutputsFileWriteFailed", Msg: "writing the outputs file " + f.path, Err: err}
	}
	return nil
}

// format returns the file's contents.
func (f *OutputsFile) format() ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var b []byte
	b = append(b, '{')
	for i, stack := range slices.Sorted(maps.Keys(f.outputs)) {
		if i > 0 {
			b = append(b, ',')
		}
		b = appendString(b, stack)
		b = append(b, ':', '{')
		outputs := f.outputs[stack]
		for j, key := range slices.Sorted(maps.Keys(outputs)) {
			if j > 0 {
				b = append(b, ',')
			}
			b = appendString(b, key)
			b = append(b, ':')
			b = appendString(b, outputs[key])
		}
		b = append(b, '}')
	}
	b = append(b, '}')
	// Format puts the members in JavaScript's order, and writes the strings as JSON.stringify does.
	out, err := jsonjs.Format(b)
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

func appendString(b []byte, s string) []byte {
	// The minimal escaping of RFC 8785 is JSON.stringify's; invalid UTF-8, which a JavaScript string can't hold, is written as U+FFFD, as Node would decode it, so AppendQuote's error for it is ignored.
	b, _ = jsontext.AppendQuote(b, s)
	return b
}

// OutputsText is the text of the CDK_TOOLKIT_I5901 message that lists a stack's outputs: "Outputs:", then a line "<stack ID>.<key> = <value>" for each output, in the order of their keys, as upstream's is without its colour.
// It is "" for a stack with no outputs, for which upstream sends no such message.
func OutputsText(stackID string, outputs map[string]string) string {
	if len(outputs) == 0 {
		return ""
	}
	lines := []string{"Outputs:"}
	// Output keys are alphanumeric, so their byte order is JavaScript's sort order.
	for _, key := range slices.Sorted(maps.Keys(outputs)) {
		lines = append(lines, stackID+"."+key+" = "+outputs[key])
	}
	return strings.Join(lines, "\n")
}
