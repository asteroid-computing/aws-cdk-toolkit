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

func TestDocsURL(t *testing.T) {
	tests := []struct{ addr, want string }{
		{"localhost:8080", "http://localhost:8080/github.com/asteroid-computing/aws-cdk-toolkit"},
		{":9000", "http://localhost:9000/github.com/asteroid-computing/aws-cdk-toolkit"},
	}
	for _, tt := range tests {
		if got := (&docsCmd{Addr: tt.addr}).url(); got != tt.want {
			t.Errorf("url() with %q = %q, want %q", tt.addr, got, tt.want)
		}
	}
}
