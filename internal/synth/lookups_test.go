// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package synth

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/contextprovider"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

const testProvider cloudassembly.ContextProvider = "testprovider"

type providerFunc func(ctx context.Context, q contextprovider.Query) (any, error)

func (f providerFunc) Value(ctx context.Context, q contextprovider.Query) (any, error) {
	return f(ctx, q)
}

// rounds returns a produce function whose nth call produces an assembly missing the keys in missing[n], and nothing after the last.
// Each assembly is in a directory of its own.
func rounds(t *testing.T, missing ...[]string) (func(context.Context) (*Assembly, error), *int) {
	t.Helper()
	calls := 0
	return func(ctx context.Context) (*Assembly, error) {
		var keys []string
		if calls < len(missing) {
			keys = missing[calls]
		}
		calls++
		m := cloudassembly.Manifest{Version: cloudassembly.SchemaVersion}
		for _, k := range keys {
			m.Missing = append(m.Missing, cloudassembly.MissingContext{Key: k, Provider: testProvider, Props: jsontext.Value(`{}`)})
		}
		dir := t.TempDir()
		b, err := json.Marshal(&m)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, cloudassembly.ManifestFile), b, 0o644); err != nil {
			t.Fatal(err)
		}
		io, _ := newHelper()
		return FromDirectory(ctx, io, dir, DirectoryOptions{AllowMissingContext: true})
	}, &calls
}

// recordingOptions returns lookup options whose provider answers with the key's name, or fails for keys in fail, and which record what is saved.
func recordingOptions(fail ...string) (LookupOptions, *[]contextprovider.Update) {
	var saved []contextprovider.Update
	p := providerFunc(func(_ context.Context, q contextprovider.Query) (any, error) {
		if slices.Contains(fail, q.Key) {
			return nil, fmt.Errorf("lookup of %s failed", q.Key)
		}
		return "value of " + q.Key, nil
	})
	return LookupOptions{
		UpdateContext: func(_ context.Context, u []contextprovider.Update) error {
			saved = append(saved, u...)
			return nil
		},
		Providers: contextprovider.Options{Providers: contextprovider.Registry{testProvider: p}},
	}, &saved
}

func keysOf(u []contextprovider.Update) []string {
	var out []string
	for _, x := range u {
		out = append(out, x.Key)
	}
	return out
}

func TestWithLookups(t *testing.T) {
	tests := []struct {
		name      string
		missing   [][]string
		calls     int
		saved     []string
		gaveUp    bool
		remaining []string
	}{
		{"nothing missing", nil, 1, nil, false, nil},
		{"one round", [][]string{{"a"}}, 2, []string{"a"}, false, nil},
		{"several rounds", [][]string{{"a"}, {"b", "c"}}, 3, []string{"a", "b", "c"}, false, nil},
		{"no progress", [][]string{{"a"}, {"a"}}, 2, []string{"a"}, true, []string{"a"}},
		{"alternating sets", [][]string{{"a"}, {"b"}, {"a"}, {"b"}}, 3, []string{"a", "b"}, true, []string{"a"}},
		{"same set in another order", [][]string{{"a", "b"}, {"b", "a"}}, 2, []string{"a", "b"}, true, []string{"b", "a"}},
	}
	for _, tt := range tests {
		produce, calls := rounds(t, tt.missing...)
		opts, saved := recordingOptions()
		io, rec := newHelper()
		a, err := WithLookups(t.Context(), io, produce, opts)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if *calls != tt.calls {
			t.Errorf("%s: produced %d times, want %d", tt.name, *calls, tt.calls)
		}
		if got := keysOf(*saved); !slices.Equal(got, tt.saved) {
			t.Errorf("%s: saved %q, want %q", tt.name, got, tt.saved)
		}
		if got := len(rec.WithCode(iohost.AssemblyI0240.ID)) > 0; got != tt.gaveUp {
			t.Errorf("%s: gave up = %v, want %v", tt.name, got, tt.gaveUp)
		}
		if got := MissingKeys(a.Assembly); !slices.Equal(got, tt.remaining) {
			t.Errorf("%s: the assembly returned is missing %q, want %q", tt.name, got, tt.remaining)
		}
		wantReadLocked(t, a.Dir)
		a.Close()
	}
}

func TestWithLookupsMessages(t *testing.T) {
	produce, _ := rounds(t, []string{"a", "b"})
	opts, _ := recordingOptions()
	io, rec := newHelper()
	a, err := WithLookups(t.Context(), io, produce, opts)
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	msgs := rec.WithCode(iohost.AssemblyI0241.ID)
	if len(msgs) != 1 {
		t.Fatalf("I0241 messages = %+v", msgs)
	}
	if p, _ := iohost.AssemblyI0241.Data(msgs[0]); !slices.Equal(p.MissingKeys, []string{"a", "b"}) {
		t.Errorf("I0241 payload = %+v", msgs[0].Data)
	}
	msgs = rec.WithCode(iohost.AssemblyI0042.ID)
	if len(msgs) != 1 {
		t.Fatalf("I0042 messages = %+v", msgs)
	}
	if p, _ := iohost.AssemblyI0042.Data(msgs[0]); string(p.Context["a"]) != `"value of a"` {
		t.Errorf("I0042 payload = %+v", msgs[0].Data)
	}
}

func TestWithLookupsDisabled(t *testing.T) {
	produce, calls := rounds(t, []string{"a", "b"})
	opts, saved := recordingOptions()
	opts.DisableLookups = true
	io, _ := newHelper()
	var dir string
	wrapped := func(ctx context.Context) (*Assembly, error) {
		a, err := produce(ctx)
		if a != nil {
			dir = a.Dir
		}
		return a, err
	}
	_, err := WithLookups(t.Context(), io, wrapped, opts)
	var e *cdkerr.Error
	if !errors.Is(err, cdkerr.ErrContextLookupsDisabled) || !errors.As(err, &e) || e.Msg[len(e.Msg)-len("'a, b'"):] != "'a, b'" {
		t.Errorf("error = %v, want ContextLookupsDisabled naming the keys", err)
	}
	if *calls != 1 || len(*saved) != 0 {
		t.Errorf("produced %d times and saved %v with lookups disabled", *calls, *saved)
	}
	wantUnlocked(t, dir)
}

// A failed lookup is saved as a transient value, for the app to report; the store leaves it out of the file.
func TestWithLookupsProviderError(t *testing.T) {
	produce, _ := rounds(t, []string{"a"})
	opts, saved := recordingOptions("a")
	io, _ := newHelper()
	a, err := WithLookups(t.Context(), io, produce, opts)
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	if len(*saved) != 1 {
		t.Fatalf("saved %v", *saved)
	}
	var v struct {
		Error     string `json:"$providerError"`
		Transient bool   `json:"$dontSaveContext"`
	}
	if err := json.Unmarshal((*saved)[0].Value, &v); err != nil || v.Error != "lookup of a failed" || !v.Transient {
		t.Errorf("saved %s", (*saved)[0].Value)
	}
}

func TestWithLookupsErrors(t *testing.T) {
	io, _ := newHelper()
	produceErr := errors.New("produce failed")
	if _, err := WithLookups(t.Context(), io, func(context.Context) (*Assembly, error) { return nil, produceErr }, LookupOptions{}); !errors.Is(err, produceErr) {
		t.Errorf("produce error = %v", err)
	}

	// A failing save releases the assembly.
	produce, _ := rounds(t, []string{"a"})
	opts, _ := recordingOptions()
	saveErr := errors.New("save failed")
	opts.UpdateContext = func(context.Context, []contextprovider.Update) error { return saveErr }
	var dir string
	_, err := WithLookups(t.Context(), io, func(ctx context.Context) (*Assembly, error) {
		a, err := produce(ctx)
		dir = a.Dir
		return a, err
	}, opts)
	if !errors.Is(err, saveErr) {
		t.Errorf("save error = %v", err)
	}
	wantUnlocked(t, dir)

	// An unknown provider fails the synthesis.
	produce, _ = rounds(t, []string{"a"})
	if _, err := WithLookups(t.Context(), io, produce, LookupOptions{UpdateContext: opts.UpdateContext}); !errors.Is(err, cdkerr.ErrContextProvider) {
		t.Errorf("unknown provider: error = %v", err)
	}
}

// A round cut short saves the values found before, and returns the context's error (G.10).
func TestWithLookupsCancelled(t *testing.T) {
	produce, calls := rounds(t, []string{"a", "b", "c"})
	opts, saved := recordingOptions()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	opts.Providers.Providers[testProvider] = providerFunc(func(ctx context.Context, q contextprovider.Query) (any, error) {
		if q.Key == "b" {
			cancel()
			return nil, ctx.Err()
		}
		return "value of " + q.Key, nil
	})
	io, _ := newHelper()
	if _, err := WithLookups(ctx, io, produce, opts); !errors.Is(err, context.Canceled) {
		t.Errorf("WithLookups() error = %v, want the context's", err)
	}
	if got := keysOf(*saved); !slices.Equal(got, []string{"a"}) {
		t.Errorf("saved %v, want a's value", got)
	}
	if *calls != 1 {
		t.Errorf("%d syntheses, want no more after the cancellation", *calls)
	}
}

// From upstream's "a signal aborted before produce starts": a context cancelled before a round never produces, and returns its error.
func TestWithLookupsCancelledBefore(t *testing.T) {
	produce, calls := rounds(t)
	opts, _ := recordingOptions()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	io, _ := newHelper()
	if _, err := WithLookups(ctx, io, produce, opts); err != context.Canceled {
		t.Errorf("WithLookups() error = %v, want the context's", err)
	}
	if *calls != 0 {
		t.Errorf("%d syntheses, want none", *calls)
	}
}
