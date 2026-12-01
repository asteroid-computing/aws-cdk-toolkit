// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"slices"
	"testing"
)

func TestDocsArgs(t *testing.T) {
	tests := []struct {
		name string
		cmd  docsCmd
		want []string
	}{
		{"default", docsCmd{Addr: "localhost:8080"}, []string{"-http", "localhost:8080", "."}},
		{"open on another port", docsCmd{Addr: "localhost:9000", Open: true}, []string{"-http", "localhost:9000", "-open", "."}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.cmd.args(); !slices.Equal(got, tt.want) {
				t.Errorf("args() = %q, want %q", got, tt.want)
			}
		})
	}
}
