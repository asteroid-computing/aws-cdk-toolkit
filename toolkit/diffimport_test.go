// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package toolkit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
)

// The diff of a migration: DiffOptions.MigrateFile, upstream's migrate.json in cfnDiff.

const migrationNote = "Parameters and rules created during migration do not affect resource configuration."

// diffMigrateEnv returns a diff env whose account has migrateStack's queue to import, and the path of a migrate file naming it with source.
func diffMigrateEnv(t *testing.T, source string) (*deployEnv, string) {
	t.Helper()
	e := newDiffEnv(t)
	e.m.AddImportable("AWS::SQS::Queue", map[string]string{"QueueUrl": migrateQueueURL})
	path := filepath.Join(t.TempDir(), "migrate.json")
	content := `{"Source": "` + source + `", "Resources": [{"ResourceType": "AWS::SQS::Queue", "LogicalResourceId": "Queue", "ResourceIdentifier": {"QueueUrl": "` + migrateQueueURL + `"}}]}`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return e, path
}

// wantImportDiff fails the test unless d is migrateStack's diff as its migration imports it: the queue an import, and no CDKMetadata or Outputs.
func wantImportDiff(t *testing.T, d *cfndiff.TemplateDiff) {
	t.Helper()
	if r := resource(t, d, "Queue"); !r.Import {
		t.Errorf("Queue = %+v, want an import", r)
	}
	if _, ok := d.Resources.Get("CDKMetadata"); ok {
		t.Error("the diff has CDKMetadata, which the import leaves out")
	}
	if d.Outputs.DifferenceCount() != 0 {
		t.Errorf("the diff has %d outputs, which the import leaves out", d.Outputs.DifferenceCount())
	}
}

func TestDiffMigrate(t *testing.T) {
	t.Run("a change set diff is an import change set of the stripped template, and keeps the file", func(t *testing.T) {
		e, path := diffMigrateEnv(t, "localfile")
		res := e.mustDiff(t, inDir(writeAssembly(t, migrateStack)), DiffOptions{MigrateFile: path})
		calls := e.f.CallsTo("CreateChangeSet")
		if len(calls) != 1 {
			t.Fatalf("%d change sets, want 1", len(calls))
		}
		awsfake.WantParams(t, calls[0], map[string]string{
			"ChangeSetType": "IMPORT",
			"ResourcesToImport.member.1.LogicalResourceId":                "Queue",
			"ResourcesToImport.member.1.ResourceType":                     "AWS::SQS::Queue",
			"ResourcesToImport.member.1.ResourceIdentifier.entry.1.key":   "QueueUrl",
			"ResourcesToImport.member.1.ResourceIdentifier.entry.1.value": migrateQueueURL,
		})
		if v := calls[0].Params.Get("IncludeNestedStacks"); v != "" {
			t.Errorf("IncludeNestedStacks = %q, want it left out of an import", v)
		}
		body := calls[0].Params.Get("TemplateBody")
		if strings.Contains(body, "CDKMetadata") || strings.Contains(body, "Outputs") || !strings.Contains(body, "Queue") {
			t.Errorf("change set's template = %s, want the queue without CDKMetadata and Outputs", body)
		}
		if e.hasText(fallbackInfo) {
			t.Error("the diff fell back to the templates")
		}
		wantImportDiff(t, res.Stacks[0].StackDiffs.Diff)
		if !e.hasText(migrationNote) {
			t.Errorf("no %q in the diff", migrationNote)
		}
		if !fileExists(t, path) {
			t.Error("the migrate file was deleted")
		}
		if len(e.f.CallsTo("DeleteChangeSet")) == 0 || len(e.f.CallsTo("DeleteStack")) == 0 {
			t.Error("the import change set and the stack it created weren't deleted")
		}
	})
	t.Run("a template-only diff marks the stripped template's resources as imports", func(t *testing.T) {
		e, path := diffMigrateEnv(t, "localfile")
		res := e.mustDiff(t, inDir(writeAssembly(t, migrateStack)), DiffOptions{MigrateFile: path, Method: &TemplateOnlyDiff{}})
		if n := len(e.f.CallsTo("CreateChangeSet")); n != 0 {
			t.Errorf("%d change sets, want none", n)
		}
		wantImportDiff(t, res.Stacks[0].StackDiffs.Diff)
	})
	t.Run("only the first selected stack is diffed as an import", func(t *testing.T) {
		e, path := diffMigrateEnv(t, "localfile")
		other := handStack{id: "Other", resources: map[string]any{"Queue": map[string]any{"Type": "AWS::SQS::Queue"}}}
		res := e.mustDiff(t, inDir(writeAssembly(t, migrateStack, other)), DiffOptions{MigrateFile: path, Method: &TemplateOnlyDiff{}})
		if len(res.Stacks) != 2 {
			t.Fatalf("%d stacks, want 2", len(res.Stacks))
		}
		first, second := res.Stacks[0].StackDiffs.Diff, res.Stacks[1].StackDiffs.Diff
		if !resource(t, first, "Queue").Import || resource(t, second, "Queue").Import {
			t.Errorf("imports = %v and %v, want the first stack's alone", resource(t, first, "Queue").Import, resource(t, second, "Queue").Import)
		}
	})
	t.Run("a Source in another environment diffs as usual", func(t *testing.T) {
		e, path := diffMigrateEnv(t, "arn:aws:cloudformation:eu-west-1:999999999999:stack/Source/1")
		res := e.mustDiff(t, inDir(writeAssembly(t, migrateStack)), DiffOptions{MigrateFile: path})
		if r := resource(t, res.Stacks[0].StackDiffs.Diff, "Queue"); r.Import {
			t.Errorf("Queue = %+v, want an addition, not an import", r)
		}
		awsfake.WantParams(t, e.f.CallsTo("CreateChangeSet")[0], map[string]string{"ChangeSetType": "CREATE"})
		if e.hasText(migrationNote) {
			t.Errorf("%q in a diff that imports nothing", migrationNote)
		}
	})
	t.Run("a missing file fails before any AWS call, naming it", func(t *testing.T) {
		e := newDiffEnv(t)
		path := filepath.Join(t.TempDir(), "migrate.json")
		_, err := e.diff(t, inDir(writeAssembly(t, migrateStack)), DiffOptions{MigrateFile: path})
		if !isKind(err, cdkerr.KindToolkit) || !strings.Contains(err.Error(), path) {
			t.Fatalf("Diff() = %v, want a toolkit error naming %s", err, path)
		}
		if n := len(e.f.Calls()); n != 0 {
			t.Errorf("%d AWS calls, want none", n)
		}
	})
	t.Run("a local file diff ignores it", func(t *testing.T) {
		e := newDiffEnv(t)
		dir := writeAssembly(t, migrateStack)
		res := e.mustDiff(t, inDir(dir), DiffOptions{MigrateFile: filepath.Join(t.TempDir(), "missing.json"), Method: &LocalFileDiff{Path: filepath.Join(dir, "Migrated.template.json")}})
		if res.Stacks[0].NumStacksWithChanges != 0 {
			t.Errorf("the stack differs from its own template: %+v", res.Stacks[0])
		}
	})
}
