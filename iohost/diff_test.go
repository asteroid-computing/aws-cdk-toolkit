// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package iohost

import (
	jsonv1 "encoding/json"
	"encoding/json/v2"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// A tree of diffs encodes as JSON with each diff's differences, the nested stacks' included, with both encoders.
func TestStackDiffsJSON(t *testing.T) {
	template := func(s string) *cfntemplate.Object {
		v, err := cfntemplate.ParseJSON([]byte(s))
		if err != nil {
			t.Fatal(err)
		}
		return v.(*cfntemplate.Object)
	}
	d := cfndiff.FullDiff(template(`{}`), template(`{"Resources": {"Queue": {"Type": "AWS::SQS::Queue"}}}`), cfndiff.Options{})
	tree := StackDiffs{Diff: d, Nested: []NestedStackDiff{{LogicalID: "Nested", PhysicalName: "Parent-Nested-1", StackDiffs: StackDiffs{Diff: d}}}}
	for name, marshal := range map[string]func(any) ([]byte, error){
		"encoding/json":    func(v any) ([]byte, error) { return jsonv1.Marshal(v) },
		"encoding/json/v2": func(v any) ([]byte, error) { return json.Marshal(v) },
	} {
		t.Run(name, func(t *testing.T) {
			b, err := marshal(tree)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Diff struct {
					Resources map[string]struct{ NewType string }
				}
				Nested []struct {
					LogicalID string
					Diff      struct {
						Resources map[string]struct{ NewType string }
					}
				}
			}
			if err := json.Unmarshal(b, &got); err != nil {
				t.Fatal(err)
			}
			if got.Diff.Resources["Queue"].NewType != "AWS::SQS::Queue" || len(got.Nested) != 1 || got.Nested[0].LogicalID != "Nested" || got.Nested[0].Diff.Resources["Queue"].NewType != "AWS::SQS::Queue" {
				t.Errorf("encoded %s, want the queue's addition in the stack's diff and the nested stack's", b)
			}
		})
	}
}
