// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package diagnose

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
)

// SourceTracer traces CloudFormation resources and stacks to the CDK code that defines them: upstream's ISourceTracer.
// A tracer returns nil when it finds no trace.
type SourceTracer interface {
	// TraceResource traces the resource with the given logical ID, in the stack with the given ID, nested in the stacks with the given logical IDs, outermost first.
	TraceResource(stackARN string, parents []string, logicalID string) (*cdkerr.SourceTrace, error)

	// TraceStack traces the stack with the given ID, nested in the stacks with the given logical IDs, outermost first.
	TraceStack(stackARN string, parents []string) (*cdkerr.SourceTrace, error)
}

// NoSourceTrace is a tracer that finds no traces.
var NoSourceTrace SourceTracer = noSourceTrace{}

type noSourceTrace struct{}

func (noSourceTrace) TraceResource(string, []string, string) (*cdkerr.SourceTrace, error) {
	return nil, nil
}

func (noSourceTrace) TraceStack(string, []string) (*cdkerr.SourceTrace, error) {
	return nil, nil
}

// NewStackTracer returns a tracer of the problems of stack, and of the stacks nested in it: upstream's StackArtifactSourceTracer.
// It reads a resource's construct path from its aws:cdk:path metadata in the template, following nested stacks to their templates by their aws:asset:path metadata, and the creation stack trace from the stack's aws:cdk:logicalId or aws:cdk:creationStack metadata.
func NewStackTracer(stack *cloudassembly.Stack) SourceTracer {
	return stackTracer{stack}
}

type stackTracer struct {
	stack *cloudassembly.Stack
}

// template is the part of a template the tracer reads.
type template struct {
	Resources map[string]struct {
		Metadata map[string]any
	}
}

func (t stackTracer) TraceResource(_ string, parents []string, logicalID string) (*cdkerr.SourceTrace, error) {
	tpl, err := t.template(parents)
	if tpl == nil || err != nil {
		return nil, err
	}
	path, _ := tpl.Resources[logicalID].Metadata["aws:cdk:path"].(string)
	if path == "" {
		return nil, nil
	}
	trace, err := t.creationStackTrace(path)
	if err != nil {
		return nil, err
	}
	return &cdkerr.SourceTrace{ConstructPath: path, CreationStackTrace: trace}, nil
}

func (t stackTracer) TraceStack(stackARN string, parents []string) (*cdkerr.SourceTrace, error) {
	// A nested stack is traced as the resource that defines it in its parent.
	if n := len(parents); n > 0 {
		return t.TraceResource(stackARN, parents[:n-1:n-1], parents[n-1])
	}
	path := t.stack.HierarchicalID()
	trace, err := t.creationStackTrace(path)
	if err != nil {
		return nil, err
	}
	return &cdkerr.SourceTrace{ConstructPath: path, CreationStackTrace: trace}, nil
}

// template reads the template of the stack nested in the stack by the given logical IDs, or returns nil when a nested stack names no template file.
func (t stackTracer) template(parents []string) (*template, error) {
	tpl, err := readTemplate(t.stack.TemplatePath())
	if err != nil {
		return nil, err
	}
	for _, id := range parents {
		file, _ := tpl.Resources[id].Metadata["aws:asset:path"].(string)
		if file == "" {
			return nil, nil
		}
		if tpl, err = readTemplate(filepath.Join(filepath.Dir(t.stack.TemplatePath()), file)); err != nil {
			return nil, err
		}
	}
	return tpl, nil
}

func readTemplate(path string) (*template, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var tpl template
	if err := json.Unmarshal(b, &tpl); err != nil {
		return nil, fmt.Errorf("decoding %s: %w", path, err)
	}
	return &tpl, nil
}

// creationStackTrace returns the stack trace of the code that created the construct at path: the trace of its aws:cdk:logicalId metadata, or else its aws:cdk:creationStack metadata, or nil when there is neither.
// Paths in the metadata start with "/", where a construct path may not.
func (t stackTracer) creationStackTrace(path string) ([]string, error) {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	entries, _ := t.stack.Metadata.Get(path)
	for _, e := range entries {
		if e.Type == cloudassembly.MetadataTypeLogicalID && e.Trace != nil {
			return e.Trace, nil
		}
	}
	for _, e := range entries {
		if e.Type == "aws:cdk:creationStack" && len(e.Data) > 0 {
			var trace []string
			if err := json.Unmarshal(e.Data, &trace); err != nil {
				return nil, fmt.Errorf("metadata entry %s of %s: %w", e.Type, path, err)
			}
			return trace, nil
		}
	}
	return nil, nil
}
