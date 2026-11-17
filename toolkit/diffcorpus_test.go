// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package toolkit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The diff of the fixture corpus against goldens in testdata/diff, and of nested stacks, with the template-only method against L.1's model (J.6-D12).

// diffMessages returns the text of the messages the diff span sent at info level and above, each after a line naming its code or level, as a golden holds them.
func (e *deployEnv) diffMessages() string {
	var b strings.Builder
	started := false
	for _, m := range e.rec.Messages() {
		if m.Code == iohost.ToolkitI4000.ID {
			started = true
		}
		if !started || m.Level != iohost.LevelInfo && m.Level != iohost.LevelWarn && m.Level != iohost.LevelResult {
			continue
		}
		b.WriteString(strings.TrimSpace("--- "+m.Level.String()+" "+m.Code) + "\n" + m.Text + "\n")
	}
	return b.String()
}

// wantGolden compares got with the golden file testdata/diff/<name>.txt, or rewrites it with -update.
func wantGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "diff", name+".txt")
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("diff of %s differs from %s; got:\n%s", name, path, got)
	}
}

func TestDiffCorpus(t *testing.T) {
	for _, tc := range []struct {
		name, fixture string
		deployed      func(t *testing.T) string // the template file deployed as Stack1, or nil for nothing deployed
		synthesized   string                    // a template file in place of the fixture's Stack1, or empty for the fixture's
	}{
		{name: "stack-with-bucket", fixture: "stack-with-bucket"},
		{name: "stack-with-role", fixture: "stack-with-role"},
		{name: "two-different-stacks", fixture: "two-different-stacks"},
		{name: "stack-with-notification-arns", fixture: "stack-with-notification-arns"},
		{name: "nested-assembly", fixture: "nested-assembly"},
		{name: "cross-stack-references", fixture: "cross-stack-references"},
		{name: "nested-stack", fixture: "nested-stack"},
		// An addition, a removed condition, and the metadata's change hidden.
		{name: "two-empty-stacks-to-stack-with-bucket", fixture: "stack-with-bucket", deployed: func(t *testing.T) string { return fixtureFile(t, "two-empty-stacks", "Stack1.template.json") }},
		// A removal with DeletionPolicy Retain, so an orphan, and two additions.
		{name: "stack-with-bucket-to-stack-with-two-buckets", fixture: "stack-with-two-buckets", deployed: func(t *testing.T) string { return fixtureFile(t, "stack-with-bucket", "Stack1.template.json") }},
		// The security tables and the broadening warning.
		{name: "two-empty-stacks-to-stack-with-role", fixture: "stack-with-role", deployed: func(t *testing.T) string { return fixtureFile(t, "two-empty-stacks", "Stack1.template.json") }},
		// An update: a BucketName removed, which replaces the bucket, and Tags removed, which updates it.
		{name: "stack-with-bucket-edited-to-stack-with-bucket", fixture: "stack-with-bucket", deployed: func(*testing.T) string {
			return filepath.Join("testdata", "diff", "stack-with-bucket-edited.template.json")
		}},
		// An update in place: Tags and VersioningConfiguration's Status change value, with their old and new values shown.
		{name: "stack-with-bucket-properties-updated", fixture: "stack-with-bucket", deployed: func(*testing.T) string {
			return filepath.Join("testdata", "diff", "stack-with-bucket-old-properties.template.json")
		}, synthesized: filepath.Join("testdata", "diff", "stack-with-bucket-new-properties.template.json")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newDiffEnv(t)
			if tc.deployed != nil {
				e.deployedFrom(t, "Stack1", tc.deployed(t))
			}
			src := fixture(tc.fixture)
			if tc.synthesized != "" {
				b, err := os.ReadFile(tc.synthesized)
				if err != nil {
					t.Fatal(err)
				}
				src = edited(tc.fixture, func(t *testing.T, dir string) {
					if err := os.WriteFile(filepath.Join(dir, "Stack1.template.json"), b, 0o644); err != nil {
						t.Fatal(err)
					}
				})
			}
			e.mustDiff(t, src, DiffOptions{Method: &TemplateOnlyDiff{}})
			wantGolden(t, tc.name, e.diffMessages())
		})
	}
}

// nestedStackID is the ARN the nested-stack fixture's nested stack is deployed as, in the tests that deploy it.
const nestedStackID = "arn:aws:cloudformation:us-east-1:123456789012:stack/Parent-NestedNestedStack-ABC123/0e3b2d40-0000-0000-0000-000000000000"

// nestedStackResource is the nested-stack fixture's nested stack resource.
const nestedStackResource = "NestedNestedStackNestedNestedStackResourceDEFDAA4D"

// deployNestedStack deploys the nested-stack fixture's Parent as synthesized, with its nested stack holding nested, or without it when nested is empty.
func (e *deployEnv) deployNestedStack(t *testing.T, nested string) {
	t.Helper()
	b, err := os.ReadFile(fixtureFile(t, "nested-stack", "Parent.template.json"))
	if err != nil {
		t.Fatal(err)
	}
	if nested == "" {
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Parent", TemplateBody: strings.Replace(string(b), nestedStackResource, "NotTheNestedStack", 1)})
		return
	}
	e.m.CreateStackSync(awsfake.StackSetup{Name: "Parent", TemplateBody: string(b), PhysicalIDs: map[string]string{nestedStackResource: nestedStackID}})
	e.m.CreateStackSync(awsfake.StackSetup{Name: "Parent-NestedNestedStack-ABC123", ID: nestedStackID, TemplateBody: nested})
}

func TestDiffNestedStacks(t *testing.T) {
	synthesized := func(t *testing.T) string {
		b, err := os.ReadFile(fixtureFile(t, "nested-stack", "ParentNested1E9B6DEA.nested.template.json"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	t.Run("not deployed", func(t *testing.T) {
		e := newDiffEnv(t)
		res := e.mustDiff(t, fixture("nested-stack"), DiffOptions{Method: &TemplateOnlyDiff{}})
		d := res.Stacks[0]
		if len(d.Nested) != 1 || d.Nested[0].LogicalID != nestedStackResource || d.Nested[0].PhysicalName != "" || d.NumStacksWithChanges != 2 {
			t.Fatalf("diff = %+v, want the nested stack's, undeployed, and 2 stacks changed", d)
		}
		resource(t, d.Nested[0].Diff, "Queue4A7E3555")
		if !strings.Contains(d.FormattedDiff.Diff, "Stack "+nestedStackResource+"\n") {
			t.Errorf("text:\n%s\nwant the nested stack named by its logical ID", d.FormattedDiff.Diff)
		}
	})
	t.Run("deployed as synthesized", func(t *testing.T) {
		e := newDiffEnv(t)
		e.deployNestedStack(t, synthesized(t))
		res := e.mustDiff(t, fixture("nested-stack"), DiffOptions{Method: &TemplateOnlyDiff{}})
		d := res.Stacks[0]
		if d.NumStacksWithChanges != 0 || len(d.Nested) != 1 || d.Nested[0].PhysicalName != "Parent-NestedNestedStack-ABC123" {
			t.Errorf("diff = %+v, want no changes, with the nested stack's physical name", d)
		}
		if !strings.Contains(d.FormattedDiff.Diff, "Stack Parent-NestedNestedStack-ABC123\nThere were no differences") {
			t.Errorf("text:\n%s\nwant the nested stack unchanged", d.FormattedDiff.Diff)
		}
	})
	t.Run("a nested template changed", func(t *testing.T) {
		e := newDiffEnv(t)
		e.deployNestedStack(t, strings.Replace(synthesized(t), `"DeletionPolicy": "Delete",`, `"DeletionPolicy": "Delete", "Properties": {"DelaySeconds": 5},`, 1))
		res := e.mustDiff(t, fixture("nested-stack"), DiffOptions{Method: &TemplateOnlyDiff{}})
		d := res.Stacks[0]
		if d.NumStacksWithChanges != 1 || !resource(t, d.Nested[0].Diff, "Queue4A7E3555").IsUpdate() {
			t.Errorf("diff = %+v, want the queue's update in the nested stack only", d)
		}
		if !strings.Contains(d.FormattedDiff.Diff, "DelaySeconds") {
			t.Errorf("text:\n%s\nwant DelaySeconds removed", d.FormattedDiff.Diff)
		}
	})
	t.Run("a nested stack not deployed in a deployed parent", func(t *testing.T) {
		e := newDiffEnv(t)
		e.deployNestedStack(t, "")
		res := e.mustDiff(t, fixture("nested-stack"), DiffOptions{Method: &TemplateOnlyDiff{}})
		d := res.Stacks[0]
		if len(d.Nested) != 1 || d.Nested[0].PhysicalName != "" || !strings.Contains(d.FormattedDiff.Diff, "Stack "+nestedStackResource+"\n") {
			t.Errorf("diff = %+v, want the nested stack undeployed, named by its logical ID", d)
		}
	})
}
