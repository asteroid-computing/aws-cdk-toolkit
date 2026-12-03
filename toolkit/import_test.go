// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The tests of upstream's import.test.ts that ask and import, through Toolkit.Import on the AWS fake; its discovery tests and issue 1575's are internal/resourceimport's, and its migrate test is migrate_test.go's.

// importEnv is a deployment env whose stack name is deployed with no resources, with GetTemplateSummary answering upstream's identifiers, and responses for the host's requests.
func importEnv(t *testing.T, name string, responses map[string]any) *deployEnv {
	t.Helper()
	e := newDeployEnv(t)
	e.rec.Responses = responses
	e.m.CreateStackSync(awsfake.StackSetup{Name: name, Status: "UPDATE_COMPLETE", TemplateBody: `{"Resources":{}}`})
	e.f.On("GetTemplateSummary", awsfake.QueryResponse("GetTemplateSummary", &cloudformation.GetTemplateSummaryOutput{ResourceIdentifierSummaries: []types.ResourceIdentifierSummary{
		{ResourceType: aws.String("AWS::SQS::Queue"), ResourceIdentifiers: []string{"QueueName"}},
		{ResourceType: aws.String("AWS::DynamoDB::GlobalTable"), ResourceIdentifiers: []string{"TableName", "TableArn", "TableStreamArn"}},
		{ResourceType: aws.String("AWS::Route53::KeySigningKey"), ResourceIdentifiers: []string{"HostedZoneId,Name"}},
	}}))
	return e
}

// importStack is an assembly of one stack, name, holding id of type typ with props.
func importStack(t *testing.T, name, id, typ string, props map[string]any) func(t *testing.T) Source {
	return inDir(writeAssembly(t, handStack{id: name, resources: map[string]any{id: map[string]any{"Type": typ, "Properties": props}}}))
}

func (e *deployEnv) importInto(t *testing.T, src func(t *testing.T) Source, opts ImportOptions) (*ImportResult, error) {
	t.Helper()
	var res *ImportResult
	var err error
	synctest.Test(t, func(t *testing.T) {
		res, err = e.tk.Import(t.Context(), src(t), opts)
	})
	return res, err
}

// wantImported checks the import's change set imported id of typ with identifier.
func (e *deployEnv) wantImported(t *testing.T, id, typ string, identifier map[string]string) {
	t.Helper()
	calls := e.f.CallsTo("CreateChangeSet")
	if len(calls) != 1 {
		t.Fatalf("%d change sets, want the import's", len(calls))
	}
	want := map[string]string{"ChangeSetType": "IMPORT", "ResourcesToImport.member.1.LogicalResourceId": id, "ResourcesToImport.member.1.ResourceType": typ}
	for i, k := range slices.Sorted(maps.Keys(identifier)) {
		want["ResourcesToImport.member.1.ResourceIdentifier.entry."+strconv.Itoa(i+1)+".key"] = k
		want["ResourcesToImport.member.1.ResourceIdentifier.entry."+strconv.Itoa(i+1)+".value"] = identifier[k]
	}
	awsfake.WantParams(t, calls[0], want)
}

func TestImport(t *testing.T) {
	queue := func(props map[string]any) func(t *testing.T) Source {
		return importStack(t, "StackWithQueue", "MyQueue", "AWS::SQS::Queue", props)
	}
	table := func(props map[string]any) func(t *testing.T) Source {
		return importStack(t, "StackWithTable", "MyTable", "AWS::DynamoDB::GlobalTable", props)
	}
	ksk := func(props map[string]any) func(t *testing.T) Source {
		return importStack(t, "StackWithKSK", "MyKSK", "AWS::Route53::KeySigningKey", props)
	}

	t.Run("asks human for resource identifiers", func(t *testing.T) {
		e := importEnv(t, "StackWithQueue", map[string]any{iohost.ToolkitI3110.ID: "TheQueueName"})
		e.m.AddImportable("AWS::SQS::Queue", map[string]string{"QueueName": "TheQueueName"})
		res, err := e.importInto(t, queue(map[string]any{}), ImportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Mapping["MyQueue"]["QueueName"]; got != "TheQueueName" || res.StackARN == "" {
			t.Errorf("Import() = %+v, want MyQueue imported by the name given", res)
		}
		reqs := e.rec.Requests()
		if len(reqs) != 1 || reqs[0].Text != "MyQueue (AWS::SQS::Queue): enter QueueName" || reqs[0].Default != "" {
			t.Errorf("requests = %+v, want one CDK_TOOLKIT_I3110 for QueueName", reqs)
		}
		if p, _ := iohost.ToolkitI3110.Data(reqs[0].Message); p.Resource != (iohost.ResourceToIdentify{Name: "MyQueue", Type: "AWS::SQS::Queue", IDProp: "QueueName"}) || p.ResponseDescription != "empty to skip" {
			t.Errorf("payload = %+v", p)
		}
		e.wantImported(t, "MyQueue", "AWS::SQS::Queue", map[string]string{"QueueName": "TheQueueName"})
		if st, _ := e.m.Stack("StackWithQueue"); st.Status != "IMPORT_COMPLETE" {
			t.Errorf("stack is %s, want IMPORT_COMPLETE", st.Status)
		}
	})
	t.Run("asks human to confirm automatic import if identifier is in template", func(t *testing.T) {
		e := importEnv(t, "StackWithQueue", map[string]any{iohost.ToolkitI3100.ID: true})
		e.m.AddImportable("AWS::SQS::Queue", map[string]string{"QueueName": "TheQueueName"})
		res, err := e.importInto(t, queue(map[string]any{"QueueName": "TheQueueName"}), ImportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		reqs := e.rec.Requests()
		if len(reqs) != 1 || reqs[0].Text != "MyQueue (AWS::SQS::Queue): import with QueueName=TheQueueName" || reqs[0].Default != true {
			t.Fatalf("requests = %+v, want one CDK_TOOLKIT_I3100", reqs)
		}
		if p, _ := iohost.ToolkitI3100.Data(reqs[0].Message); p.Resource.Type != "AWS::SQS::Queue" || p.Resource.Props["QueueName"] != "TheQueueName" || p.Resource.StringifiedProps != "QueueName=TheQueueName" {
			t.Errorf("payload = %+v", p)
		}
		if res.Mapping["MyQueue"]["QueueName"] != "TheQueueName" {
			t.Errorf("Import() = %+v", res)
		}
	})
	t.Run("imports the resources a mapping names", func(t *testing.T) {
		e := importEnv(t, "StackWithQueue", nil)
		e.m.AddImportable("AWS::SQS::Queue", map[string]string{"QueueName": "TheQueueName"})
		if _, err := e.importInto(t, queue(map[string]any{}), ImportOptions{Mapping: map[string]map[string]string{"MyQueue": {"QueueName": "TheQueueName"}}}); err != nil {
			t.Fatal(err)
		}
		e.wantImported(t, "MyQueue", "AWS::SQS::Queue", map[string]string{"QueueName": "TheQueueName"})
		if len(e.rec.Requests()) != 0 || !hasText(e, "MyQueue: importing using QueueName=TheQueueName") || len(e.f.CallsTo("GetTemplateSummary")) != 0 {
			t.Errorf("messages = %+v, want the mapping used without asking", e.rec.Messages())
		}
	})
	t.Run("notification arns are passed to the import deployment", func(t *testing.T) {
		e := importEnv(t, "StackWithQueue", nil)
		e.m.AddImportable("AWS::SQS::Queue", map[string]string{"QueueName": "TheQueueName"})
		const topic = "arn:aws:sns:bermuda-triangle-1337:123456789012:MyTopic"
		if _, err := e.importInto(t, queue(map[string]any{}), ImportOptions{Mapping: map[string]map[string]string{"MyQueue": {"QueueName": "TheQueueName"}}, NotificationARNs: []string{topic}}); err != nil {
			t.Fatal(err)
		}
		awsfake.WantParams(t, e.f.CallsTo("CreateChangeSet")[0], map[string]string{"NotificationARNs.member.1": topic})
	})
	t.Run("only use one identifier if multiple are in template", func(t *testing.T) {
		e := importEnv(t, "StackWithTable", map[string]any{iohost.ToolkitI3100.ID: true})
		e.m.AddImportable("AWS::DynamoDB::GlobalTable", map[string]string{"TableName": "TheTableName"})
		if _, err := e.importInto(t, table(map[string]any{"TableName": "TheTableName", "TableArn": "ThisFieldDoesntExistInReality", "TableStreamArn": "NorDoesThisOne"}), ImportOptions{}); err != nil {
			t.Fatal(err)
		}
		e.wantImported(t, "MyTable", "AWS::DynamoDB::GlobalTable", map[string]string{"TableName": "TheTableName"})
	})
	t.Run("only ask user for one identifier if multiple possible ones are possible", func(t *testing.T) {
		e := importEnv(t, "StackWithTable", map[string]any{iohost.ToolkitI3110.ID: "Banana"})
		e.m.AddImportable("AWS::DynamoDB::GlobalTable", map[string]string{"TableName": "Banana"})
		res, err := e.importInto(t, table(map[string]any{}), ImportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if n := len(e.rec.Requests()); n != 1 || res.Mapping["MyTable"]["TableName"] != "Banana" || len(res.Mapping["MyTable"]) != 1 {
			t.Errorf("%d requests, mapping %v; want one, for TableName", n, res.Mapping)
		}
		if !hasText(e, "MyTable (AWS::DynamoDB::GlobalTable): enter one of TableName, TableArn, TableStreamArn to import (leave all empty to skip)") {
			t.Errorf("messages = %+v, want the preamble", e.rec.Messages())
		}
	})
	t.Run("ask identifier if the value in the template is a CFN intrinsic", func(t *testing.T) {
		e := importEnv(t, "StackWithQueue", map[string]any{iohost.ToolkitI3110.ID: "Banana"})
		e.m.AddImportable("AWS::SQS::Queue", map[string]string{"QueueName": "Banana"})
		res, err := e.importInto(t, queue(map[string]any{"QueueName": map[string]any{"Ref": "SomeParam"}}), ImportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if res.Mapping["MyQueue"]["QueueName"] != "Banana" {
			t.Errorf("mapping = %v", res.Mapping)
		}
	})
	t.Run("take compound identifiers from the template if found", func(t *testing.T) {
		e := importEnv(t, "StackWithKSK", map[string]any{iohost.ToolkitI3100.ID: true})
		e.m.AddImportable("AWS::Route53::KeySigningKey", map[string]string{"HostedZoneId": "z-123", "Name": "KeyName"})
		if _, err := e.importInto(t, ksk(map[string]any{"HostedZoneId": "z-123", "Name": "KeyName"}), ImportOptions{}); err != nil {
			t.Fatal(err)
		}
		e.wantImported(t, "MyKSK", "AWS::Route53::KeySigningKey", map[string]string{"HostedZoneId": "z-123", "Name": "KeyName"})
	})
	t.Run("ask user for compound identifiers if not found", func(t *testing.T) {
		e := importEnv(t, "StackWithKSK", map[string]any{iohost.ToolkitI3110.ID: "Banana"})
		e.m.AddImportable("AWS::Route53::KeySigningKey", map[string]string{"HostedZoneId": "Banana", "Name": "Banana"})
		if _, err := e.importInto(t, ksk(map[string]any{}), ImportOptions{}); err != nil {
			t.Fatal(err)
		}
		e.wantImported(t, "MyKSK", "AWS::Route53::KeySigningKey", map[string]string{"HostedZoneId": "Banana", "Name": "Banana"})
	})
	t.Run("do not ask for second part of compound identifier if the user skips the first", func(t *testing.T) {
		e := importEnv(t, "StackWithKSK", map[string]any{iohost.ToolkitI3110.ID: ""})
		res, err := e.importInto(t, ksk(map[string]any{}), ImportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Mapping) != 0 || len(e.rec.Requests()) != 1 || len(e.f.CallsTo("CreateChangeSet")) != 0 || !hasText(e, "No resources selected for import.") {
			t.Errorf("Import() = %+v, requests %d; want nothing imported after one question", res, len(e.rec.Requests()))
		}
	})

	// Tests of the action, beyond upstream's importer.
	t.Run("declining every identifier in the template skips the resource", func(t *testing.T) {
		e := importEnv(t, "StackWithQueue", map[string]any{iohost.ToolkitI3100.ID: false})
		res, err := e.importInto(t, queue(map[string]any{"QueueName": "TheQueueName"}), ImportOptions{})
		if err != nil || len(res.Mapping) != 0 || len(res.Skipped) != 1 || !hasText(e, "Skipping import of MyQueue") {
			t.Errorf("Import() = %+v, %v; want MyQueue skipped", res, err)
		}
	})
	t.Run("a type GetTemplateSummary doesn't list is skipped with a warning", func(t *testing.T) {
		e := importEnv(t, "StackWithBucket", nil)
		res, err := e.importInto(t, importStack(t, "StackWithBucket", "B", "AWS::S3::Bucket", map[string]any{}), ImportOptions{})
		if err != nil || len(res.Skipped) != 1 || !hasText(e, "B: unsupported resource type AWS::S3::Bucket, skipping import.") {
			t.Errorf("Import() = %+v, %v", res, err)
		}
	})
	t.Run("a selection of more than one stack is ambiguous", func(t *testing.T) {
		e := newDeployEnv(t)
		src := inDir(writeAssembly(t, handStack{id: "A", resources: handles("H")}, handStack{id: "B", resources: handles("H")}))
		_, err := e.importInto(t, src, ImportOptions{})
		if errorCode(err) != "AmbiguousStackSelection" || !strings.Contains(err.Error(), "[A, B]") {
			t.Errorf("Import() = %v, want AmbiguousStackSelection", err)
		}
	})
	t.Run("RecordOnly returns the mapping and imports nothing", func(t *testing.T) {
		e := importEnv(t, "StackWithQueue", nil)
		res, err := e.importInto(t, queue(map[string]any{}), ImportOptions{RecordOnly: true, Mapping: map[string]map[string]string{"MyQueue": {"QueueName": "Q"}, "Unknown": {"X": "y"}}})
		if err != nil || res.Mapping["MyQueue"]["QueueName"] != "Q" || res.StackARN != "" || len(e.f.CallsTo("CreateChangeSet")) != 0 {
			t.Errorf("Import() = %+v, %v; want the mapping and no change set", res, err)
		}
		if !hasText(e, "Unrecognized resource identifiers in mapping file: Unknown") {
			t.Errorf("messages = %+v, want the unrecognized identifier warned about", e.rec.Messages())
		}
	})
	t.Run("nothing added warns and imports nothing", func(t *testing.T) {
		e := newDeployEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "StackWithQueue", TemplateBody: `{"Resources":{"MyQueue":{"Properties":{},"Type":"AWS::SQS::Queue"}}}`})
		res, err := e.importInto(t, queue(map[string]any{}), ImportOptions{})
		if err != nil || len(res.Mapping) != 0 || !hasText(e, "StackWithQueue: no new resources compared to the currently deployed stack, skipping import.") {
			t.Errorf("Import() = %+v, %v", res, err)
		}
	})
	pending := func(t *testing.T, responses map[string]any) *deployEnv {
		e := newDeployEnv(t)
		e.rec.Responses = responses
		e.m.CreateStackSync(awsfake.StackSetup{Name: "StackWithQueue", Status: "UPDATE_COMPLETE", TemplateBody: `{"Resources":{"Gone":{"Type":"AWS::S3::Bucket"}}}`})
		e.m.AddImportable("AWS::SQS::Queue", map[string]string{"QueueName": "Q"})
		return e
	}
	mapping := map[string]map[string]string{"MyQueue": {"QueueName": "Q"}}
	t.Run("other changes ask to import, and a decline aborts", func(t *testing.T) {
		e := pending(t, map[string]any{iohost.ToolkitI7010.ID: false})
		_, err := e.importInto(t, queue(map[string]any{}), ImportOptions{Mapping: mapping})
		ce, ok := errors.AsType[*cdkerr.Error](err)
		if !ok || ce.Kind != cdkerr.KindAborted || ce.Code != "ImportAborted" || ce.Msg != "Import cancelled" {
			t.Fatalf("Import() = %v, want ImportAborted", err)
		}
		reqs := e.rec.Requests()
		if len(reqs) != 1 || reqs[0].Code != iohost.ToolkitI7010.ID || reqs[0].Text != "Perform import?" {
			t.Errorf("requests = %+v, want CDK_TOOLKIT_I7010", reqs)
		}
		if p, _ := iohost.ToolkitI7010.Data(reqs[0].Message); p.Motivation != "Confirm import with pending drift" {
			t.Errorf("payload = %+v", p)
		}
		if !hasText(e, "The following resources have pending updates that will be reconciled with a cdk deploy after import:") || len(e.f.CallsTo("CreateChangeSet")) != 0 {
			t.Errorf("messages = %+v, want the pending changes shown and nothing imported", e.rec.Messages())
		}
	})
	t.Run("other changes, accepted, import and report them", func(t *testing.T) {
		e := pending(t, map[string]any{iohost.ToolkitI7010.ID: true})
		res, err := e.importInto(t, queue(map[string]any{}), ImportOptions{Mapping: mapping})
		if err != nil || len(res.NonAdditions) != 1 || res.NonAdditions[0] != "Gone" || !hasText(e, "Import complete. Run cdk deploy to update the stack to match your CDK app.") {
			t.Errorf("Import() = %+v, %v", res, err)
		}
	})
	t.Run("Force imports without asking, with a warning", func(t *testing.T) {
		e := pending(t, nil)
		if _, err := e.importInto(t, queue(map[string]any{}), ImportOptions{Mapping: mapping, Force: true}); err != nil {
			t.Fatal(err)
		}
		if len(e.rec.Requests()) != 0 || !hasText(e, "Ignoring updated/deleted resources (--force): Gone") {
			t.Errorf("messages = %+v", e.rec.Messages())
		}
	})
	t.Run("the direct method is refused before the stack is looked up", func(t *testing.T) {
		e := importEnv(t, "StackWithQueue", nil)
		_, err := e.importInto(t, queue(map[string]any{}), ImportOptions{Mapping: map[string]map[string]string{"MyQueue": {"QueueName": "Q"}}, Method: &DirectDeployment{}})
		if errorCode(err) != "ImportRequiresChangeSet" || len(e.rec.WithCode(iohost.ToolkitE3900.ID)) != 1 {
			t.Errorf("Import() = %v, want ImportRequiresChangeSet with CDK_TOOLKIT_E3900", err)
		}
		if n := len(e.f.CallsTo("CreateChangeSet")); n != 0 {
			t.Errorf("%d change sets, want none", n)
		}
	})
	t.Run("an invalid notification ARN is refused", func(t *testing.T) {
		e := importEnv(t, "StackWithQueue", nil)
		_, err := e.importInto(t, queue(map[string]any{}), ImportOptions{Mapping: mapping, NotificationARNs: []string{"arn:aws:sqs:us-east-1:1:q"}})
		if errorCode(err) != "InvalidSnsTopicArn" {
			t.Errorf("Import() = %v, want InvalidSnsTopicArn", err)
		}
	})
	t.Run("a complete import recommends a drift detection", func(t *testing.T) {
		e := importEnv(t, "StackWithQueue", nil)
		e.m.AddImportable("AWS::SQS::Queue", map[string]string{"QueueName": "Q"})
		if _, err := e.importInto(t, queue(map[string]any{}), ImportOptions{Mapping: mapping}); err != nil {
			t.Fatal(err)
		}
		if !hasText(e, "Import operation complete. We recommend you run a drift detection operation to confirm your CDK app resource definitions are up-to-date. Read more here: https://docs.aws.amazon.com/AWSCloudFormation/latest/UserGuide/detect-drift-stack.html") {
			t.Errorf("messages = %+v", e.rec.Messages())
		}
	})
}
