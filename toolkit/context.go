// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"sync"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/jsonjs"
)

// TransientContextKey marks a context value that must not be saved: a value that is an object whose member of this name is truthy is returned by [ContextStore.Read] but never written to a file.
// Context providers return their errors as such values.
const TransientContextKey = "$dontSaveContext"

// ContextStore holds the context a CDK app is synthesized with: upstream's IContextStore.
// Implementations must be safe for concurrent use.
type ContextStore interface {
	// Read returns the context: the stored values, and every update made so far, transient values included.
	Read(ctx context.Context) (map[string]jsontext.Value, error)

	// Update applies updates, in order, and saves them, except for transient values (see [TransientContextKey]).
	Update(ctx context.Context, updates []ContextUpdate) error
}

// ContextUpdate is one change to a [ContextStore].
type ContextUpdate struct {
	Key string

	// Value is the new value, or nil to remove the key.
	Value jsontext.Value
}

// AppContextOptions are the options for [AppContext].
type AppContextOptions struct {
	// CommandLine is context that overrides every file, such as the CLI's --context values.
	// It is never saved.
	CommandLine map[string]jsontext.Value

	// UserFile is the user's own settings file, whose "context" member applies under every other source.
	// The CLI reads ~/.cdk.json; this store reads no such file unless it is named here, because the toolkit never looks up the home directory itself.
	UserFile string
}

// AppContext returns the context store of the CDK app in dir, as the CLI keeps it: upstream's CdkAppMultiContext.
//
// Context comes from, highest precedence first:
//
//  1. opts.CommandLine;
//  2. the "context" member of dir/cdk.json;
//  3. dir/cdk.context.json;
//  4. the "context" member of opts.UserFile, when it is set.
//
// Where an object value is under the same key in more than one source, the objects are merged, member by member; other values come whole from the highest source.
// Updates are written to dir/cdk.context.json, the only source written, exactly as the TypeScript CLI writes it, so the two can take turns without changing the file needlessly.
// The files are read once, on first use; a missing file counts as empty.
func AppContext(dir string, opts AppContextOptions) ContextStore {
	return &appContext{dir: dir, opts: opts}
}

type appContext struct {
	dir  string
	opts AppContextOptions

	mu      sync.Mutex
	loaded  bool
	project *jsonjs.Object // cdk.json's context, read-only
	file    *jsonjs.Object // cdk.context.json
	user    *jsonjs.Object // the user file's context, read-only
}

func (c *appContext) contextFile() string {
	return filepath.Join(c.dir, "cdk.context.json")
}

func (c *appContext) load() error {
	if c.loaded {
		return nil
	}
	var err error
	if c.project, err = readContextMember(filepath.Join(c.dir, "cdk.json")); err != nil {
		return err
	}
	if c.file, err = readObjectFile(c.contextFile()); err != nil {
		return err
	}
	c.user = &jsonjs.Object{}
	if c.opts.UserFile != "" {
		if c.user, err = readContextMember(c.opts.UserFile); err != nil {
			return err
		}
	}
	c.loaded = true
	return nil
}

func (c *appContext) Read(context.Context) (map[string]jsontext.Value, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.load(); err != nil {
		return nil, err
	}
	out := map[string]jsontext.Value{}
	merge := func(key string, v jsontext.Value) error {
		merged, err := jsonjs.Merge(out[key], v)
		if err != nil {
			return contextError("merging context value "+key, err)
		}
		out[key] = merged
		return nil
	}
	// Lowest precedence first, as upstream merges the layers.
	for _, o := range []*jsonjs.Object{c.user, c.file, c.project} {
		for _, k := range o.Keys() {
			v, _ := o.Get(k)
			if err := merge(k, v); err != nil {
				return nil, err
			}
		}
	}
	for k, v := range c.opts.CommandLine {
		if err := merge(k, v); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (c *appContext) Update(_ context.Context, updates []ContextUpdate) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.load(); err != nil {
		return err
	}
	apply(c.file, updates)
	return writeContextFile(c.contextFile(), c.file)
}

// FileContext returns a context store kept in one JSON file: upstream's FileContext.
// The file is read once, on first use, and a missing file counts as empty.
// Updates are written to it as [AppContext] writes cdk.context.json.
func FileContext(file string) ContextStore {
	return &fileContext{file: file}
}

type fileContext struct {
	file string

	mu     sync.Mutex
	values *jsonjs.Object
}

func (c *fileContext) load() error {
	if c.values != nil {
		return nil
	}
	o, err := readObjectFile(c.file)
	if err != nil {
		return err
	}
	c.values = o
	return nil
}

func (c *fileContext) Read(context.Context) (map[string]jsontext.Value, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.load(); err != nil {
		return nil, err
	}
	return toMap(c.values), nil
}

func (c *fileContext) Update(_ context.Context, updates []ContextUpdate) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.load(); err != nil {
		return err
	}
	apply(c.values, updates)
	return writeContextFile(c.file, c.values)
}

// MemoryContext returns a context store that is never saved: upstream's MemoryContext.
func MemoryContext(initial map[string]jsontext.Value) ContextStore {
	return &memoryContext{values: maps.Clone(initial)}
}

type memoryContext struct {
	mu     sync.Mutex
	values map[string]jsontext.Value
}

func (c *memoryContext) Read(context.Context) (map[string]jsontext.Value, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.values), nil
}

func (c *memoryContext) Update(_ context.Context, updates []ContextUpdate) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.values == nil {
		c.values = map[string]jsontext.Value{}
	}
	for _, u := range updates {
		if u.Value == nil {
			delete(c.values, u.Key)
		} else {
			c.values[u.Key] = u.Value
		}
	}
	return nil
}

// apply applies updates to o: an existing key keeps its position, and a new one is appended.
func apply(o *jsonjs.Object, updates []ContextUpdate) {
	for _, u := range updates {
		if u.Value == nil {
			o.Delete(u.Key)
		} else {
			o.Set(u.Key, u.Value)
		}
	}
}

func toMap(o *jsonjs.Object) map[string]jsontext.Value {
	out := make(map[string]jsontext.Value, o.Len())
	for _, k := range o.Keys() {
		out[k], _ = o.Get(k)
	}
	return out
}

// writeContextFile writes the values of o that are not transient to file, as the TypeScript CLI writes cdk.context.json: two-space JSON in JavaScript's key order, with a final newline.
func writeContextFile(file string, o *jsonjs.Object) error {
	persist := &jsonjs.Object{}
	for _, k := range o.Keys() {
		v, _ := o.Get(k)
		if !isTransient(v) {
			persist.Set(k, v)
		}
	}
	b, err := persist.Format(true)
	if err != nil {
		return contextError("encoding "+file, err)
	}
	if err := os.WriteFile(file, b, 0o644); err != nil {
		return contextError("writing context", err)
	}
	return nil
}

// isTransient reports whether v is a transient context value: an object whose TransientContextKey member is truthy.
func isTransient(v jsontext.Value) bool {
	if v.Kind() != '{' {
		return false
	}
	o, err := jsonjs.ParseObject(v)
	if err != nil {
		return false
	}
	m, ok := o.Get(TransientContextKey)
	return ok && jsonjs.Truthy(m)
}

// readObjectFile reads a file that holds a JSON object; a missing file is an empty object.
func readObjectFile(file string) (*jsonjs.Object, error) {
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return &jsonjs.Object{}, nil
	}
	if err != nil {
		return nil, contextError("reading context", err)
	}
	o, err := jsonjs.ParseObject(b)
	if err != nil {
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "InvalidContextFile", Msg: file + " must contain a JSON object", Err: err}
	}
	return o, nil
}

// readContextMember reads the "context" member of a settings file such as cdk.json; a missing file, or one without the member, is an empty object.
func readContextMember(file string) (*jsonjs.Object, error) {
	o, err := readObjectFile(file)
	if err != nil {
		return nil, err
	}
	v, ok := o.Get("context")
	if !ok || v.Kind() != '{' {
		return &jsonjs.Object{}, nil
	}
	return jsonjs.ParseObject(v)
}

func contextError(msg string, err error) error {
	return &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: msg, Err: err}
}
