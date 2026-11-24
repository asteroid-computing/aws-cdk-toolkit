// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The tests of upstream's actions/drift.test.ts, on the corpus's stack-with-bucket, against L.1's CloudFormation model with its drift detection rather than a mock client, then tests of K.5's decisions.

type driftEnv struct {
	tk  *Toolkit
	rec *toolkittest.Recorder
	f   *awsfake.Server
	m   *awsfake.CloudFormation
}

// newDriftEnv returns a toolkit whose credentials are for account 123456789012 in us-east-1, the environment of stack-with-bucket and of writeStacks's stacks, and whose CloudFormation is L.1's model.
func newDriftEnv(t *testing.T) *driftEnv {
	t.Helper()
	f := awsfake.New(t)
	f.RegisterUser("123456789012", "AKIDEXAMPLE", "")
	cfg := f.ConfigFor("us-east-1")
	rec := &toolkittest.Recorder{}
	tk, err := New(Options{Host: rec, AWS: AWSOptions{Config: &cfg}})
	if err != nil {
		t.Fatal(err)
	}
	return &driftEnv{tk: tk, rec: rec, f: f, m: awsfake.NewCloudFormation(f, awsfake.CloudFormationOptions{})}
}

// deployed sets up a deployed stack named name, whose next drift detection finds drifts.
func (e *driftEnv) deployed(name string, drifts ...types.StackResourceDrift) {
	e.m.CreateStackSync(awsfake.StackSetup{Name: name, TemplateBody: `{"Resources":{"R":{"Type":"Test::Resource::Type"}}}`})
	e.m.EditStack(name, func(st *awsfake.FakeStack) { st.ResourceDrifts = drifts })
}

// drift checks src's stacks for drift in a synctest bubble.
func (e *driftEnv) drift(t *testing.T, src func(t *testing.T) Source, opts DriftOptions) (*DriftResult, error) {
	t.Helper()
	var res *DriftResult
	var err error
	synctest.Test(t, func(t *testing.T) {
		res, err = e.tk.Drift(t.Context(), src(t), opts)
	})
	return res, err
}

// messages returns the generic messages, those without a code, at level, whose text contains text.
func (e *driftEnv) messages(level iohost.Level, text string) []iohost.Message {
	var out []iohost.Message
	for _, m := range e.rec.Messages() {
		if m.Code == "" && m.Level == level && strings.Contains(m.Text, text) {
			out = append(out, m)
		}
	}
	return out
}

// anyMessage reports whether any message's text contains text.
func (e *driftEnv) anyMessage(text string) bool {
	for _, m := range e.rec.Messages() {
		if strings.Contains(m.Text, text) {
			return true
		}
	}
	return false
}

func bucketDrift(status types.StackResourceDriftStatus, diffs ...types.PropertyDifference) types.StackResourceDrift {
	return types.StackResourceDrift{StackResourceDriftStatus: status, LogicalResourceId: aws.String("MyBucketF68F3FF0"), PhysicalResourceId: aws.String("physical-id-1"), ResourceType: aws.String("AWS::S3::Bucket"), PropertyDifferences: diffs}
}

// noDriftResults makes DescribeStackResourceDrifts answer with no StackResourceDrifts member.
func (e *driftEnv) noDriftResults() {
	e.f.On("DescribeStackResourceDrifts", awsfake.QueryResponse("DescribeStackResourceDrifts", &cloudformation.DescribeStackResourceDriftsOutput{}))
}

func TestDriftUpstream(t *testing.T) {
	t.Run("if no drift is returned, warn user", func(t *testing.T) {
		e := newDriftEnv(t)
		e.deployed("Stack1")
		e.noDriftResults()
		res, err := e.drift(t, fixture("stack-with-bucket"), DriftOptions{Stacks: all()})
		if err != nil {
			t.Fatal(err)
		}
		if res.Stacks == nil || len(res.Stacks) != 0 {
			t.Errorf("result %+v, want no stacks", res)
		}
		w := oneMessage(t, e.rec, iohost.ToolkitW4591.ID)
		if d, ok := iohost.ToolkitW4591.Data(w); !ok || d.Stack == nil || d.Stack.StackName != "Stack1" || w.Text != "Stack1: No drift results available" || w.Level != iohost.LevelWarn {
			t.Errorf("CDK_TOOLKIT_W4591 = %+v, want Stack1's warning", w)
		}
		if len(e.messages(iohost.LevelWarn, "⚠️  Failed to check drift for 1 stack(s). Check log for more details.")) != 1 || len(e.rec.WithCode(iohost.ToolkitI4590.ID)) != 0 {
			t.Errorf("messages %+v, want the closing warning and no result", e.rec.Messages())
		}
	})
	t.Run("returns stack drift and ignores metadata resource", func(t *testing.T) {
		e := newDriftEnv(t)
		e.deployed("Stack1", bucketDrift(types.StackResourceDriftStatusModified, types.PropertyDifference{PropertyPath: aws.String("/BucketName"), ExpectedValue: aws.String("expected-name"), ActualValue: aws.String("actual-name"), DifferenceType: types.DifferenceTypeNotEqual}))
		res, err := e.drift(t, fixture("stack-with-bucket"), DriftOptions{Stacks: all()})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Stacks) != 1 || res.Stacks[0].DisplayName != "Stack1" || res.Stacks[0].NumResourcesWithDrift != 1 || res.Stacks[0].NumResourcesUnchecked != 0 {
			t.Fatalf("result %+v, want Stack1 with 1 drifted and 0 unchecked", res)
		}
		if len(e.messages(iohost.LevelInfo, "Modified Resources")) != 1 || len(e.messages(iohost.LevelInfo, "[~] AWS::S3::Bucket MyBucket MyBucketF68F3FF0")) != 1 {
			t.Errorf("messages %+v, want the modified bucket at info", e.rec.Messages())
		}
	})
	t.Run("can invoke drift action without options", func(t *testing.T) {
		e := newDriftEnv(t)
		e.deployed("Stack1")
		e.noDriftResults()
		res, err := e.drift(t, fixture("stack-with-bucket"), DriftOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Stacks) != 0 || !e.hasMessage(iohost.ToolkitW4591.ID, "No drift results available") {
			t.Errorf("result %+v, want none and the warning", res)
		}
	})
	t.Run("resources without a drift record are reported as unchecked in the summary", func(t *testing.T) {
		e := newDriftEnv(t)
		e.deployed("Stack1")
		res, err := e.drift(t, fixture("stack-with-bucket"), DriftOptions{Stacks: all()})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Stacks) != 1 || res.Stacks[0].NumResourcesWithDrift != 0 || res.Stacks[0].NumResourcesUnchecked != 1 {
			t.Fatalf("result %+v, want 0 drifted and 1 unchecked", res)
		}
		if end := oneMessage(t, e.rec, iohost.ToolkitI4592.ID); end.Text != "✨  Number of resources with drift: 0 (1 unchecked)" {
			t.Errorf("end = %q, want the unchecked count", end.Text)
		}
	})
	t.Run("summary has no unchecked suffix when all resources were checked", func(t *testing.T) {
		e := newDriftEnv(t)
		e.deployed("Stack1", bucketDrift(types.StackResourceDriftStatusInSync))
		res, err := e.drift(t, fixture("stack-with-bucket"), DriftOptions{Stacks: all()})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Stacks) != 1 || res.Stacks[0].NumResourcesWithDrift != 0 || res.Stacks[0].NumResourcesUnchecked != 0 {
			t.Fatalf("result %+v, want 0 drifted and 0 unchecked", res)
		}
		if !e.hasMessage(iohost.ToolkitI4592.ID, "Number of resources with drift: 0") || e.anyMessage("unchecked") {
			t.Errorf("messages %+v, want the count and no unchecked", e.rec.Messages())
		}
	})
	// Upstream's "reports drift from later pages instead of marking the resource unchecked", on the model's pages of 5 records (K.5-D1).
	t.Run("reports drift from later pages instead of marking the resource unchecked", func(t *testing.T) {
		e := newDriftEnv(t)
		var resources []string
		var drifts []types.StackResourceDrift
		for i := range 11 {
			id := fmt.Sprintf("Handle%d", i)
			resources = append(resources, fmt.Sprintf("%q: {\"Type\": \"AWS::CloudFormation::WaitConditionHandle\"}", id))
			status := types.StackResourceDriftStatusInSync
			if i == 10 {
				status = types.StackResourceDriftStatusModified
			}
			drifts = append(drifts, types.StackResourceDrift{LogicalResourceId: aws.String(id), ResourceType: aws.String("AWS::CloudFormation::WaitConditionHandle"), StackResourceDriftStatus: status})
		}
		e.deployed("Big", drifts...)
		dir := writeStacks(t, testStack{name: "Big", template: `{"Resources": {` + strings.Join(resources, ", ") + `}}`})
		res, err := e.drift(t, inDir(dir), DriftOptions{})
		if err != nil {
			t.Fatal(err)
		}
		// Reading the first page only, as upstream did before toolkit-lib 1.44.0, would report 0 drifted and 6 unchecked, the eleventh, which drifted, among them.
		if len(res.Stacks) != 1 || res.Stacks[0].NumResourcesWithDrift != 1 || res.Stacks[0].NumResourcesUnchecked != 0 || len(res.Stacks[0].ResourceDrifts) != 11 || len(e.f.CallsTo("DescribeStackResourceDrifts")) != 3 {
			t.Errorf("result %+v, want three pages read: 1 drifted and 0 unchecked", res)
		}
	})
}

// failingOn is a host that fails the messages with one code.
type failingOn struct {
	iohost.Host
	code string
	err  error
}

func (h failingOn) Notify(ctx context.Context, msg iohost.Message) error {
	if msg.Code == h.code {
		return h.err
	}
	return h.Host.Notify(ctx, msg)
}

// hasMessage reports whether a message with code contains text.
func (e *driftEnv) hasMessage(code, text string) bool {
	for _, m := range e.rec.WithCode(code) {
		if strings.Contains(m.Text, text) {
			return true
		}
	}
	return false
}

// Tests of K.5's decisions, and of what upstream's tests leave out.
func TestDriftDecisions(t *testing.T) {
	t.Run("the messages, their levels and the span", func(t *testing.T) {
		e := newDriftEnv(t)
		// The recorder in place of the text host, so that the texts are as the action sends them, before upstream's trimming of whitespace.
		e.tk.host = e.rec
		e.deployed("Stack1", bucketDrift(types.StackResourceDriftStatusDeleted))
		res, err := e.drift(t, fixture("stack-with-bucket"), DriftOptions{})
		if err != nil {
			t.Fatal(err)
		}
		start := oneMessage(t, e.rec, iohost.ToolkitI4000.ID)
		if d, ok := iohost.ToolkitI4000.Data(start); !ok || d.Stacks.Strategy != "all-stacks" || start.Action != iohost.ActionDrift {
			t.Errorf("CDK_TOOLKIT_I4000 = %+v, want the drift span's start, selecting every stack", start)
		}
		var texts []string
		for _, m := range e.rec.Messages() {
			if m.SpanID == start.SpanID && m.Level != iohost.LevelTrace {
				if m.Action != iohost.ActionDrift {
					t.Errorf("message %+v, want the drift action", m)
				}
				texts = append(texts, fmt.Sprintf("%s %s %q", m.Level, m.Code, m.Text))
			}
		}
		want := []string{
			`info  "Stack Stack1\n"`,
			`info  "Deleted Resources\n[-] AWS::S3::Bucket MyBucket MyBucketF68F3FF0\n\n"`,
			`result CDK_TOOLKIT_I4590 "\n1 resource has drifted from their expected configuration\n"`,
			`result CDK_TOOLKIT_I4592 "\n✨  Number of resources with drift: 1"`,
		}
		if strings.Join(texts, "\n") != strings.Join(want, "\n") {
			t.Errorf("the span's messages:\n%s\nwant\n%s", strings.Join(texts, "\n"), strings.Join(want, "\n"))
		}
		result, ok := iohost.ToolkitI4590.Data(oneMessage(t, e.rec, iohost.ToolkitI4590.ID))
		if !ok || result.Stack == nil || result.Stack.StackName != "Stack1" || result.Drift.NumResourcesWithDrift != 1 || result.Drift.Formatted != res.Stacks[0].Formatted || result.Drift.StackName != "Stack1" {
			t.Errorf("CDK_TOOLKIT_I4590 payload %+v, want Stack1's drift", result)
		}
	})
	t.Run("a stack without drift results is named by its display name, and the closing warning follows the span's end", func(t *testing.T) {
		e := newDriftEnv(t)
		e.tk.host = e.rec
		e.deployed("alpha")
		e.noDriftResults()
		res, err := e.drift(t, inDir(writeAssembly(t, handStack{id: "A", name: "alpha", resources: handles("R")})), DriftOptions{})
		if err != nil || len(res.Stacks) != 0 {
			t.Fatalf("Drift() = %+v, %v; want no stacks", res, err)
		}
		var texts []string
		for _, m := range e.rec.Messages() {
			if m.Level == iohost.LevelWarn || m.Code == iohost.ToolkitI4592.ID {
				texts = append(texts, fmt.Sprintf("%s %q", m.Code, m.Text))
			}
		}
		want := `CDK_TOOLKIT_W4591 "A (alpha): No drift results available"` + "\n" + `CDK_TOOLKIT_I4592 "\n✨  Number of resources with drift: 0"` + "\n" + ` "\n⚠️  Failed to check drift for 1 stack(s). Check log for more details."`
		if strings.Join(texts, "\n") != want {
			t.Errorf("messages:\n%s\nwant\n%s", strings.Join(texts, "\n"), want)
		}
	})
	t.Run("a host that fails the span's end fails the action, beside the stacks checked", func(t *testing.T) {
		e := newDriftEnv(t)
		e.deployed("Stack1")
		failure := errors.New("host failed")
		e.tk.host = failingOn{Host: e.rec, code: iohost.ToolkitI4592.ID, err: failure}
		res, err := e.drift(t, fixture("stack-with-bucket"), DriftOptions{})
		if !errors.Is(err, failure) || res == nil || len(res.Stacks) != 1 {
			t.Errorf("Drift() = %+v, %v; want Stack1 beside the host's error", res, err)
		}
	})
	t.Run("the in-sync and unchecked sections are sent at debug", func(t *testing.T) {
		e := newDriftEnv(t)
		e.deployed("Stack1", bucketDrift(types.StackResourceDriftStatusInSync), types.StackResourceDrift{LogicalResourceId: aws.String("Other"), ResourceType: aws.String("AWS::S3::Bucket"), StackResourceDriftStatus: types.StackResourceDriftStatusModified})
		res, err := e.drift(t, fixture("stack-with-bucket"), DriftOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(e.messages(iohost.LevelDebug, "Resources In Sync\n[ ] AWS::S3::Bucket MyBucket MyBucketF68F3FF0")) != 1 || len(e.messages(iohost.LevelInfo, "Modified Resources\n[~] AWS::S3::Bucket Other")) != 1 {
			t.Errorf("messages %+v, want the in-sync section at debug and the modified at info", e.rec.Messages())
		}
		if res.Stacks[0].Formatted.Unchanged == "" || res.Stacks[0].Formatted.Unchecked != "" {
			t.Errorf("result %+v, want the in-sync section and no unchecked one", res.Stacks[0])
		}
		e = newDriftEnv(t)
		e.deployed("Stack1", bucketDrift(types.StackResourceDriftStatusUnknown))
		if _, err := e.drift(t, fixture("stack-with-bucket"), DriftOptions{}); err != nil {
			t.Fatal(err)
		}
		if len(e.messages(iohost.LevelDebug, "Unchecked Resources\n[ ] AWS::S3::Bucket MyBucket MyBucketF68F3FF0")) != 1 || len(e.messages(iohost.LevelInfo, "Unchecked")) != 0 {
			t.Errorf("messages %+v, want the unchecked section at debug", e.rec.Messages())
		}
	})
	t.Run("the result is in selection order, with each stack's names and resolved environment (K.5-D2, K.5-D3)", func(t *testing.T) {
		e := newDriftEnv(t)
		for _, name := range []string{"zeta", "alpha", "mu"} {
			e.deployed(name, types.StackResourceDrift{LogicalResourceId: aws.String("R"), ResourceType: aws.String("Test::Resource::Type"), StackResourceDriftStatus: types.StackResourceDriftStatusInSync})
		}
		dir := writeAssembly(t, handStack{id: "C", name: "zeta", resources: handles("R")}, handStack{id: "A", name: "alpha", resources: handles("R")}, handStack{id: "B", name: "mu", resources: handles("R")})
		res, err := e.drift(t, inDir(dir), DriftOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, s := range res.Stacks {
			got = append(got, s.DisplayName+"="+s.StackName+"@"+s.Environment.Name)
			if len(s.ResourceDrifts) != 1 || aws.ToString(s.ResourceDrifts[0].LogicalResourceId) != "R" || aws.ToString(s.ResourceDrifts[0].StackId) == "" {
				t.Errorf("%s's records = %+v, want CloudFormation's", s.StackName, s.ResourceDrifts)
			}
		}
		want := "A (alpha)=alpha@aws://123456789012/us-east-1 B (mu)=mu@aws://123456789012/us-east-1 C (zeta)=zeta@aws://123456789012/us-east-1"
		if strings.Join(got, " ") != want {
			t.Errorf("result %v, want %s", got, want)
		}
	})
	t.Run("the sections carry no colour (K.5-D4)", func(t *testing.T) {
		e := newDriftEnv(t)
		e.deployed("Stack1", bucketDrift(types.StackResourceDriftStatusModified, types.PropertyDifference{PropertyPath: aws.String("/BucketName"), ExpectedValue: aws.String("a"), ActualValue: aws.String("b")}))
		res, err := e.drift(t, fixture("stack-with-bucket"), DriftOptions{})
		if err != nil {
			t.Fatal(err)
		}
		want := iohost.FormattedDrift{Modified: "Modified Resources\n[~] AWS::S3::Bucket MyBucket MyBucketF68F3FF0\n └─ [~] /BucketName\n     ├─ [-] a\n     └─ [+] b\n\n"}
		if res.Stacks[0].Formatted != want {
			t.Errorf("sections %#v, want %#v", res.Stacks[0].Formatted, want)
		}
	})
	t.Run("the stacks checked before a failure are returned beside it, and the span is ended, where upstream's is left open (K.5-D5, K.3-D10)", func(t *testing.T) {
		e := newDriftEnv(t)
		e.deployed("First")
		e.deployed("Third")
		dir := writeStacks(t, testStack{name: "First", template: `{"Resources": {"R": {"Type": "T"}}}`}, testStack{name: "Missing"}, testStack{name: "Third"})
		res, err := e.drift(t, inDir(dir), DriftOptions{})
		if err == nil || res == nil || len(res.Stacks) != 1 || res.Stacks[0].StackName != "First" {
			t.Errorf("Drift() = %+v, %v; want First beside Missing's error", res, err)
		}
		for _, c := range e.f.CallsTo("DetectStackDrift") {
			if c.Params.Get("StackName") == "Third" {
				t.Error("Third was checked after Missing failed")
			}
		}
		ends := e.rec.WithCode(iohost.ToolkitI4592.ID)
		if len(ends) != 1 || !strings.HasSuffix(ends[0].Text, "Number of resources with drift: 0 (1 unchecked)") {
			t.Errorf("span ends %+v, want one, with the count so far", ends)
		}
	})
	t.Run("a cancelled check's span is ended, with a context that isn't done (K.3-D10)", func(t *testing.T) {
		e := newDriftEnv(t)
		e.deployed("Stack1")
		var err error
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			e.f.Handle("DetectStackDrift", func(c awsfake.Call) awsfake.Response {
				cancel()
				return e.m.Serve(c)
			})
			tk, nerr := New(Options{Host: strictHost{e.rec}, AWS: e.tk.aws})
			if nerr != nil {
				t.Fatal(nerr)
			}
			_, err = tk.Drift(ctx, fixture("stack-with-bucket")(t), DriftOptions{})
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Drift() = %v, want the context's error", err)
		}
		if n := len(e.rec.WithCode(iohost.ToolkitI4592.ID)); n != 1 {
			t.Errorf("%d span ends, want 1", n)
		}
	})
	t.Run("a stack's error names the stack, where upstream's doesn't (K.5-D6)", func(t *testing.T) {
		e := newDriftEnv(t)
		dir := writeStacks(t, testStack{name: "Missing"})
		_, err := e.drift(t, inDir(dir), DriftOptions{})
		if err == nil || !strings.HasSuffix(err.Error(), "Stack with id Missing does not exist") || !strings.HasPrefix(err.Error(), "Missing: ") {
			t.Errorf("Drift() = %v, want CloudFormation's error after the stack's name", err)
		}
		if _, ok := errors.AsType[smithy.APIError](err); !ok {
			t.Errorf("Drift() = %v, want CloudFormation's error found by errors.As", err)
		}
		e = newDriftEnv(t)
		e.deployed("Failing")
		e.f.On("DescribeStackDriftDetectionStatus", awsfake.QueryResponse("DescribeStackDriftDetectionStatus", &cloudformation.DescribeStackDriftDetectionStatusOutput{DetectionStatus: types.StackDriftDetectionStatusDetectionFailed, DetectionStatusReason: aws.String("Boom")}))
		_, err = e.drift(t, inDir(writeStacks(t, testStack{name: "Failing"})), DriftOptions{})
		// K.5-D9: a failed detection fails the stack.
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Code != "DriftDetectionFailed" || err.Error() != "Failing: Drift detection failed: Boom" {
			t.Errorf("Drift() = %v, want DriftDetectionFailed after the stack's name", err)
		}
	})
	t.Run("validation findings aren't checked (K.5-D7)", func(t *testing.T) {
		e := newDriftEnv(t)
		e.deployed("Marked")
		dir := writeStacks(t, testStack{name: "Marked", metadata: `{"/Marked": [{"type": "aws:cdk:error", "data": "broken"}]}`})
		if _, err := e.tk.Synth(t.Context(), inDir(dir)(t), SynthOptions{}); errorCode(err) != "AssemblyError" {
			t.Fatalf("Synth() = %v, want the error annotation to fail it", err)
		}
		e.rec = &toolkittest.Recorder{}
		e.tk.host = textHost{host: e.rec}
		res, err := e.drift(t, inDir(dir), DriftOptions{})
		if err != nil || len(res.Stacks) != 1 || len(e.rec.WithCode(iohost.ToolkitE9600.ID)) != 0 {
			t.Errorf("Drift() = %+v, %v; want Marked checked, with no validation findings", res, err)
		}
	})
	t.Run("the base credentials, with no role (K.5-D8)", func(t *testing.T) {
		e := newDriftEnv(t)
		e.f.RegisterRole("123456789012", "arn:aws:iam::123456789012:role/cdk-hnb659fds-deploy-role-123456789012-us-east-1")
		e.f.RegisterRole("123456789012", "arn:aws:iam::123456789012:role/cdk-hnb659fds-lookup-role-123456789012-us-east-1")
		e.deployed("Stack1")
		if _, err := e.drift(t, fixture("stack-with-bucket"), DriftOptions{}); err != nil {
			t.Fatal(err)
		}
		if assumed := e.f.AssumedRoles(); len(assumed) != 0 {
			t.Errorf("assumed %+v, want no role", assumed)
		}
		tk, _, f := fakeToolkit(t)
		awsfake.NewCloudFormation(f, awsfake.CloudFormationOptions{})
		var err error
		synctest.Test(t, func(t *testing.T) {
			_, err = tk.Drift(t.Context(), fixtureSource(t, "stack-with-bucket", ""), DriftOptions{})
		})
		if errorCode(err) != "IncorrectDefaultCredentials" || len(f.CallsTo("DetectStackDrift")) != 0 {
			t.Errorf("Drift() with credentials for another account = %v, want IncorrectDefaultCredentials before any drift call", err)
		}
	})
	t.Run("a selection of no stacks still ends the span", func(t *testing.T) {
		e := newDriftEnv(t)
		dir := writeStacks(t, testStack{name: "A"})
		res, err := e.drift(t, inDir(dir), DriftOptions{Stacks: patterns("Nope")})
		if err != nil || res.Stacks == nil || len(res.Stacks) != 0 || !e.hasMessage(iohost.ToolkitI4592.ID, "Number of resources with drift: 0") {
			t.Errorf("Drift() = %+v, want an empty result and the span ended", res)
		}
	})
	t.Run("a failing host fails the action", func(t *testing.T) {
		e := newDriftEnv(t)
		e.deployed("Stack1")
		failure := errors.New("host failed")
		e.tk.host = textHost{host: &toolkittest.Recorder{Err: failure}}
		if _, err := e.drift(t, fixture("stack-with-bucket"), DriftOptions{}); !errors.Is(err, failure) {
			t.Errorf("Drift() = %v, want the host's error", err)
		}
	})
	t.Run("action disposes of assembly produced by source", func(t *testing.T) {
		e := newDriftEnv(t)
		e.deployed("Stack1")
		outdir := t.TempDir()
		synctest.Test(t, func(t *testing.T) {
			if _, err := e.tk.Drift(t.Context(), fixtureSource(t, "stack-with-bucket", outdir), DriftOptions{}); err != nil {
				t.Fatal(err)
			}
		})
		wantNoLocks(t, outdir)
	})
	t.Run("an AWS error reading the drift is returned", func(t *testing.T) {
		e := newDriftEnv(t)
		e.deployed("Stack1")
		e.f.OnError("DescribeStackResourceDrifts", http.StatusBadRequest, `<ErrorResponse><Error><Type>Sender</Type><Code>Throttling</Code><Message>Rate exceeded</Message></Error></ErrorResponse>`)
		if _, err := e.drift(t, fixture("stack-with-bucket"), DriftOptions{}); err == nil || !strings.Contains(err.Error(), "Rate exceeded") {
			t.Errorf("Drift() = %v, want the throttling error", err)
		}
	})
}
