// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package cfndiff

import (
	"errors"
	"strings"
	"testing"
)

func TestFormatMappings(t *testing.T) {
	tests := []struct {
		name  string
		write func(*strings.Builder) error
		want  string
	}{
		{
			name:  "environment header",
			write: func(b *strings.Builder) error { return FormatEnvironmentHeader(b, "aws://123456789012/us-east-1") },
			want:  "aws://123456789012/us-east-1\n\n",
		},
		{
			name: "typed mappings",
			write: func(b *strings.Builder) error {
				return FormatTypedMappings(b, []TypedMapping{
					{Type: "AWS::S3::Bucket", SourcePath: "Stack1/Old/Resource", DestinationPath: "Stack1/New/Resource"},
					{Type: "AWS::SQS::Queue", SourcePath: "Stack1.Queue", DestinationPath: "Stack2.Queue"},
				})
			},
			want: `The following resources were moved or renamed:
┌─────────────────┬─────────────────────┬─────────────────────┐
│ Resource Type   │ Old Construct Path  │ New Construct Path  │
├─────────────────┼─────────────────────┼─────────────────────┤
│ AWS::S3::Bucket │ Stack1/Old/Resource │ Stack1/New/Resource │
├─────────────────┼─────────────────────┼─────────────────────┤
│ AWS::SQS::Queue │ Stack1.Queue        │ Stack2.Queue        │
└─────────────────┴─────────────────────┴─────────────────────┘
 
`,
		},
		{
			name:  "no typed mappings",
			write: func(b *strings.Builder) error { return FormatTypedMappings(b, nil) },
		},
		{
			name: "ambiguous mappings",
			write: func(b *strings.Builder) error {
				return FormatAmbiguousMappings(b, []AmbiguousMove{
					{Removed: []string{"Stack1/Cat", "Stack1/Dog"}, Added: []string{"Stack1/B1", "Stack1/B2"}},
					{Removed: []string{"Q"}, Added: []string{"Q1", "Q2"}},
				})
			},
			want: `Detected ambiguities:
┌───┬────────────┐
│   │ Resource   │
├───┼────────────┤
│ - │ Stack1/Cat │
│   │ Stack1/Dog │
├───┼────────────┤
│ + │ Stack1/B1  │
│   │ Stack1/B2  │
└───┴────────────┘

┌───┬──────────┐
│   │ Resource │
├───┼──────────┤
│ - │ Q        │
├───┼──────────┤
│ + │ Q1       │
│   │ Q2       │
└───┴──────────┘
 
Please provide an override file to resolve these ambiguous mappings.
 
`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var b strings.Builder
			if err := tt.write(&b); err != nil {
				t.Fatal(err)
			}
			if b.String() != tt.want {
				t.Errorf("wrote:\n%s\nwant:\n%s", b.String(), tt.want)
			}
		})
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestFormatMappingsWriteError(t *testing.T) {
	want := errors.New("full")
	w := failingWriter{want}
	for name, err := range map[string]error{
		"FormatEnvironmentHeader": FormatEnvironmentHeader(w, "aws://1/r"),
		"FormatTypedMappings":     FormatTypedMappings(w, []TypedMapping{{}}),
		"FormatAmbiguousMappings": FormatAmbiguousMappings(w, []AmbiguousMove{{}}),
	} {
		if !errors.Is(err, want) {
			t.Errorf("%s error = %v, want the writer's", name, err)
		}
	}
}
