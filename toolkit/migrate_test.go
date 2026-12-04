// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package toolkit

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

const migrateQueueURL = "https://sqs.us-east-1.amazonaws.com/123456789012/migrated"

// migrateStack is a stack whose queue a migrate file imports, with the CDKMetadata resource and the output a migration leaves to the deployment that follows.
var migrateStack = handStack{
	id: "Migrated",
	resources: map[string]any{
		"Queue":       map[string]any{"Type": "AWS::SQS::Queue", "DeletionPolicy": "Retain"},
		"CDKMetadata": map[string]any{"Type": "AWS::CDK::Metadata", "Properties": map[string]any{"Analytics": "v2"}},
	},
	outputs: map[string]any{"QueueUrl": map[string]any{"Value": map[string]any{"Ref": "Queue"}}},
}

// migrateEnv is a deployment env with the queue outside any stack and a migrate file naming it, from source.
func migrateEnv(t *testing.T, source string) (*deployEnv, string) {
	t.Helper()
	e := newDeployEnv(t)
	e.m.AddImportable("AWS::SQS::Queue", map[string]string{"QueueUrl": migrateQueueURL})
	path := filepath.Join(t.TempDir(), "migrate.json")
	content := `{"Source": "` + source + `", "Resources": [{"ResourceType": "AWS::SQS::Queue", "LogicalResourceId": "Queue", "ResourceIdentifier": {"QueueUrl": "` + migrateQueueURL + `"}}]}`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return e, path
}

func fileExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	return err == nil
}

func TestDeployMigrate(t *testing.T) {
	t.Run("imports the resources through an import change set, then deploys the stack's outputs and metadata", func(t *testing.T) {
		e, path := migrateEnv(t, "localfile")
		opts := DeployOptions{
			MigrateFile:           path,
			Tags:                  []Tag{{Key: "k", Value: "v"}},
			NotificationARNs:      []string{"arn:aws:sns:us-east-1:123456789012:topic"},
			RollbackConfiguration: &RollbackConfiguration{},
		}
		if _, err := e.deploy(t, inDir(writeAssembly(t, migrateStack)), opts); err != nil {
			t.Fatal(err)
		}
		calls := e.f.CallsTo("CreateChangeSet")
		if len(calls) != 2 {
			t.Fatalf("%d change sets, want the import's and the deployment's", len(calls))
		}
		imp := calls[0]
		awsfake.WantParams(t, imp, map[string]string{
			"ChangeSetType": "IMPORT",
			"ResourcesToImport.member.1.LogicalResourceId":                "Queue",
			"ResourcesToImport.member.1.ResourceType":                     "AWS::SQS::Queue",
			"ResourcesToImport.member.1.ResourceIdentifier.entry.1.key":   "QueueUrl",
			"ResourcesToImport.member.1.ResourceIdentifier.entry.1.value": migrateQueueURL,
		})
		body := imp.Params.Get("TemplateBody")
		if strings.Contains(body, "CDKMetadata") || strings.Contains(body, "Outputs") || !strings.Contains(body, "Queue") {
			t.Errorf("import's template = %s, want the queue without CDKMetadata and Outputs", body)
		}
		for k := range imp.Params {
			for _, p := range []string{"Tags", "NotificationARNs", "RollbackConfiguration", "DeploymentConfig.Mode", "IncludeNestedStacks"} {
				if strings.HasPrefix(k, p) && !(p == "DeploymentConfig.Mode" && imp.Params.Get(k) == "STANDARD") {
					t.Errorf("import sent %s=%q, want none", k, imp.Params.Get(k))
				}
			}
		}
		follow := calls[1]
		awsfake.WantParams(t, follow, map[string]string{"ChangeSetType": "UPDATE", "Tags.member.1.Key": "k", "NotificationARNs.member.1": "arn:aws:sns:us-east-1:123456789012:topic", "RollbackConfiguration.RollbackTriggers": ""})
		if body := follow.Params.Get("TemplateBody"); !strings.Contains(body, "CDKMetadata") || !strings.Contains(body, "Outputs") {
			t.Errorf("deployment's template = %s, want the synthesized one", body)
		}
		st, _ := e.m.Stack("Migrated")
		if st.Status != "UPDATE_COMPLETE" || st.PhysicalIDs["Queue"] != migrateQueueURL || len(st.Outputs) != 1 || aws.ToString(st.Outputs[0].OutputValue) != migrateQueueURL {
			t.Errorf("stack = %s %v %v, want the queue imported and its output deployed", st.Status, st.PhysicalIDs, st.Outputs)
		}
		if fileExists(t, path) {
			t.Error("the migrate file is still there, want it deleted")
		}
		for _, want := range []string{"Migrated: creating stack for resource migration...", "Migrated: importing resources into stack...", "✅  Migrated", "Migrated: applying CDKMetadata and Outputs to stack (if applicable)..."} {
			if !hasText(e, want) {
				t.Errorf("messages = %+v, want %q", e.rec.Messages(), want)
			}
		}
		i5002 := e.rec.WithCode(iohost.ToolkitI5002.ID)
		if len(i5002) != 1 || !strings.HasPrefix(i5002[0].Text, "✨  Resource migration time: ") || strings.Contains(i5002[0].Text, "'") {
			t.Errorf("CDK_TOOLKIT_I5002 = %+v, want the time without quotes", i5002)
		}
		if n := len(e.rec.WithCode(iohost.ToolkitI5060.ID)); n != 1 {
			t.Errorf("%d approval requests, want only the deployment's", n)
		}
	})
	t.Run("a Source in the stack's environment migrates", func(t *testing.T) {
		e, path := migrateEnv(t, "arn:aws:cloudformation:eu-west-3:11111:stack/Source/1")
		if _, err := e.deploy(t, inDir(writeAssembly(t, migrateStack)), DeployOptions{MigrateFile: path}); err != nil {
			t.Fatal(err)
		}
		awsfake.WantParams(t, e.f.CallsTo("CreateChangeSet")[0], map[string]string{"ChangeSetType": "IMPORT"})
	})
	t.Run("a Source in another environment deploys without migrating, and keeps the file", func(t *testing.T) {
		e, path := migrateEnv(t, "arn:aws:cloudformation:eu-west-3:210987654321:stack/Source/1")
		if _, err := e.deploy(t, inDir(writeAssembly(t, migrateStack)), DeployOptions{MigrateFile: path}); err != nil {
			t.Fatal(err)
		}
		awsfake.WantParams(t, e.f.CallsTo("CreateChangeSet")[0], map[string]string{"ChangeSetType": "CREATE"})
		if !fileExists(t, path) {
			t.Error("the migrate file was deleted")
		}
	})
	t.Run("a missing file fails before any AWS call, naming it", func(t *testing.T) {
		e := newDeployEnv(t)
		path := filepath.Join(t.TempDir(), "migrate.json")
		_, err := e.deploy(t, inDir(writeAssembly(t, migrateStack)), DeployOptions{MigrateFile: path})
		if !isKind(err, cdkerr.KindToolkit) || !strings.Contains(err.Error(), path) {
			t.Errorf("Deploy() = %v, want a toolkit error naming %s", err, path)
		}
		if n := len(e.f.Calls()); n != 0 {
			t.Errorf("%d AWS calls, want none", n)
		}
	})
	t.Run("the execute-change-set method doesn't read the file", func(t *testing.T) {
		e := newDeployEnv(t)
		_, err := e.deploy(t, inDir(writeAssembly(t, migrateStack)), DeployOptions{MigrateFile: filepath.Join(t.TempDir(), "missing.json"), Method: &ExecuteChangeSetDeployment{}})
		if err != nil && strings.Contains(err.Error(), "migrate file") {
			t.Errorf("Deploy() = %v, want the file left unread", err)
		}
	})
	for name, method := range map[string]DeploymentMethod{
		"a change set that isn't executed":   &ChangeSetDeployment{NoExecute: true},
		"a direct deployment":                &DirectDeployment{},
		"a hotswap without a fallback":       &HotswapDeployment{},
		"a hotswap whose fallback is direct": &HotswapDeployment{Fallback: &DirectDeployment{}},
	} {
		t.Run(name+" is refused before the stack is looked up", func(t *testing.T) {
			e, path := migrateEnv(t, "localfile")
			e.m.CreateStackSync(awsfake.StackSetup{Name: "Migrated", Status: "ROLLBACK_COMPLETE"})
			_, err := e.deploy(t, inDir(writeAssembly(t, migrateStack)), DeployOptions{MigrateFile: path, Method: method})
			ce, ok := errors.AsType[*cdkerr.Error](err)
			if !ok || ce.Kind != cdkerr.KindToolkit {
				t.Fatalf("Deploy() = %v, want a toolkit error", err)
			}
			if _, direct := method.(*DirectDeployment); direct || strings.Contains(name, "direct") {
				if ce.Code != "ImportRequiresChangeSet" || ce.Msg != "Importing resources requires a changeset deployment" {
					t.Errorf("Deploy() = %#v, want upstream's ImportRequiresChangeSet", ce)
				}
			} else if !strings.Contains(err.Error(), path) {
				t.Errorf("Deploy() = %v, want the file named", err)
			}
			for _, op := range []string{"DescribeStacks", "DeleteStack", "CreateChangeSet"} {
				if n := len(e.f.CallsTo(op)); n != 0 {
					t.Errorf("%d %s calls, want none", n, op)
				}
			}
			if len(e.rec.WithCode(iohost.ToolkitE3900.ID)) != 1 {
				t.Errorf("messages = %+v, want CDK_TOOLKIT_E3900", e.rec.Messages())
			}
			if !fileExists(t, path) {
				t.Error("the migrate file was deleted")
			}
		})
	}
	t.Run("a hotswap whose fallback is a change set imports through it", func(t *testing.T) {
		e, path := migrateEnv(t, "localfile")
		if _, err := e.deploy(t, inDir(writeAssembly(t, migrateStack)), DeployOptions{MigrateFile: path, Method: &HotswapDeployment{Fallback: &ChangeSetDeployment{}}}); err != nil {
			t.Fatal(err)
		}
		awsfake.WantParams(t, e.f.CallsTo("CreateChangeSet")[0], map[string]string{"ChangeSetType": "IMPORT"})
	})
	t.Run("an import into a stack that must be rolled back first removes its change set and fails with ImportNeedsRollback", func(t *testing.T) {
		e, path := migrateEnv(t, "localfile")
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Migrated", Status: "UPDATE_FAILED"})
		_, err := e.deploy(t, inDir(writeAssembly(t, migrateStack)), DeployOptions{MigrateFile: path})
		if errorCode(err) != "ImportNeedsRollback" || !strings.Contains(err.Error(), "UPDATE_FAILED") || !strings.Contains(err.Error(), "Toolkit.Rollback") {
			t.Fatalf("Deploy() = %v, want ImportNeedsRollback", err)
		}
		if st, _ := e.m.Stack("Migrated"); len(st.ChangeSets) != 0 || st.Status != "UPDATE_FAILED" {
			t.Errorf("stack = %s with %d change sets, want it as it was", st.Status, len(st.ChangeSets))
		}
		if len(e.rec.WithCode(iohost.ToolkitE3900.ID)) != 1 || !fileExists(t, path) {
			t.Errorf("want CDK_TOOLKIT_E3900 and the file kept")
		}
	})
	t.Run("a failed import sends CDK_TOOLKIT_E3900 and keeps the file", func(t *testing.T) {
		e := newDeployEnv(t)
		e.f.On("ListHookResults", awsfake.QueryResponse("ListHookResults", &cloudformation.ListHookResultsOutput{}))
		path := filepath.Join(t.TempDir(), "migrate.json")
		if err := os.WriteFile(path, []byte(`{"Source": "localfile", "Resources": [{"ResourceType": "AWS::SQS::Queue", "LogicalResourceId": "Queue", "ResourceIdentifier": {"QueueUrl": "nowhere"}}]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := e.deploy(t, inDir(writeAssembly(t, migrateStack)), DeployOptions{MigrateFile: path})
		if err == nil {
			t.Fatal("Deploy() succeeded, want the import's failure")
		}
		if msgs := e.rec.WithCode(iohost.ToolkitE3900.ID); len(msgs) != 1 || !strings.HasPrefix(msgs[0].Text, "❌  Migrated failed: ") {
			t.Errorf("CDK_TOOLKIT_E3900 = %+v", msgs)
		}
		if !fileExists(t, path) {
			t.Error("the migrate file was deleted")
		}
		if n := len(e.f.CallsTo("CreateChangeSet")); n != 1 {
			t.Errorf("%d change sets, want the import's only", n)
		}
	})
	t.Run("an import that would change nothing is skipped, and the file deleted", func(t *testing.T) {
		e, path := migrateEnv(t, "localfile")
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Migrated", TemplateBody: `{"Resources":{"Queue":{"DeletionPolicy":"Retain","Type":"AWS::SQS::Queue"}}}`})
		if _, err := e.deploy(t, inDir(writeAssembly(t, migrateStack)), DeployOptions{MigrateFile: path}); err != nil {
			t.Fatal(err)
		}
		if !hasText(e, "✅  Migrated (no changes)") || fileExists(t, path) {
			t.Errorf("messages = %+v, want the import skipped and the file deleted", e.rec.Messages())
		}
		awsfake.WantParams(t, e.f.CallsTo("CreateChangeSet")[0], map[string]string{"ChangeSetType": "UPDATE"})
	})
}

// hasText reports whether any message's text is text.
func hasText(e *deployEnv, text string) bool {
	for _, m := range e.rec.Messages() {
		if m.Text == text {
			return true
		}
	}
	return false
}
