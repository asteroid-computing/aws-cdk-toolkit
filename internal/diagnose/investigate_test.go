// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package diagnose

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// newInvestigator returns a fake of AWS, an investigator whose clients reach it in us-east-1, and the recorder of its messages.
// Every call a test doesn't script is answered with nothing, as upstream's mocks answer a command nobody set.
func newInvestigator(t *testing.T) (*awsfake.Server, investigator, *toolkittest.Recorder) {
	t.Helper()
	f := awsfake.New(t)
	empty := map[string]string{
		"DescribeServices":         `{"services": []}`,
		"ListTasks":                `{"taskArns": []}`,
		"DescribeTasks":            `{"tasks": []}`,
		"DescribeTaskDefinition":   `{}`,
		"FilterLogEvents":          `{"events": []}`,
		"GetFunctionConfiguration": `{}`,
		"GetTemplate":              awsfake.QueryResponse("GetTemplate", &cloudformation.GetTemplateOutput{}),
		"DescribeStackResources":   awsfake.QueryResponse("DescribeStackResources", &cloudformation.DescribeStackResourcesOutput{}),
	}
	for op, body := range empty {
		f.Handle(op, func(awsfake.Call) awsfake.Response { return awsfake.Response{Status: http.StatusOK, Body: body} })
	}
	rec := &toolkittest.Recorder{}
	io := iohelper.New(rec, iohost.ActionDiagnose)
	x := &explorer{exploration: func(context.Context) (aws.Config, error) { return f.ConfigFor("us-east-1"), nil }, io: io}
	c, err := x.get(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return f, investigator{c: c, io: io}, rec
}

// jsonBody encodes v as a JSON protocol's response.
func jsonBody(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// params decodes a JSON protocol call's parameters.
func params(t *testing.T, c awsfake.Call) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(c.Body), &m); err != nil {
		t.Fatalf("%s's body %q: %v", c.Op, c.Body, err)
	}
	return m
}

// wantJSONParams checks that c has the parameters in want, among others, compared as JSON.
func wantJSONParams(t *testing.T, c awsfake.Call, want map[string]any) {
	t.Helper()
	got := params(t, c)
	for k, v := range want {
		if jsonBody(got[k]) != jsonBody(v) {
			t.Errorf("%s: parameter %s = %s, want %s", c.Op, k, jsonBody(got[k]), jsonBody(v))
		}
	}
}

// logsHandler answers FilterLogEvents with answer, given the call's parameters.
func logsHandler(t *testing.T, f *awsfake.Server, answer func(p map[string]any) any) {
	f.Handle("FilterLogEvents", func(c awsfake.Call) awsfake.Response {
		return awsfake.Response{Status: http.StatusOK, Body: jsonBody(answer(params(t, c)))}
	})
}

// failSecondLogPage answers FilterLogEvents with first, and denies every call after it.
func failSecondLogPage(f *awsfake.Server, first map[string]any) {
	calls := 0
	f.Handle("FilterLogEvents", func(awsfake.Call) awsfake.Response {
		calls++
		if calls == 1 {
			return awsfake.Response{Status: http.StatusOK, Body: jsonBody(first)}
		}
		return awsfake.Response{Status: http.StatusBadRequest, Body: `{"__type": "AccessDeniedException", "message": "not allowed"}`}
	})
}

// events is a FilterLogEvents response with the messages, and the next token unless it is "".
func events(next string, msgs ...string) map[string]any {
	var evs []any
	for _, m := range msgs {
		evs = append(evs, map[string]any{"message": m})
	}
	out := map[string]any{"events": evs}
	if evs == nil {
		out["events"] = []any{}
	}
	if next != "" {
		out["nextToken"] = next
	}
	return out
}

// source returns the context from source, or nil.
func source(contexts []cdkerr.DiagnosticContext, src string) *cdkerr.DiagnosticContext {
	for i, c := range contexts {
		if c.Source == src {
			return &contexts[i]
		}
	}
	return nil
}

// sourcePrefix returns the first context whose source starts with prefix, or nil.
func sourcePrefix(contexts []cdkerr.DiagnosticContext, prefix string) *cdkerr.DiagnosticContext {
	for i, c := range contexts {
		if strings.HasPrefix(c.Source, prefix) {
			return &contexts[i]
		}
	}
	return nil
}

func wantMessages(t *testing.T, c *cdkerr.DiagnosticContext, want ...string) {
	t.Helper()
	if c == nil {
		t.Fatalf("no context, want one with %q", want)
	}
	if !slices.Equal(c.Messages, want) {
		t.Errorf("%s messages = %q, want %q", c.Source, c.Messages, want)
	}
}

// debugs returns the texts of the debug messages.
func debugs(rec *toolkittest.Recorder) []string {
	var out []string
	for _, m := range rec.Messages() {
		if m.Level == iohost.LevelDebug && m.Code == "" {
			out = append(out, m.Text)
		}
	}
	return out
}

func TestExplorerOnce(t *testing.T) {
	calls := 0
	rec := &toolkittest.Recorder{}
	x := &explorer{exploration: func(context.Context) (aws.Config, error) { calls++; return aws.Config{Region: "eu-west-1"}, nil }, io: iohelper.New(rec, iohost.ActionDiagnose)}
	for range 3 {
		c, err := x.get(t.Context())
		if err != nil || c == nil || c.region != "eu-west-1" {
			t.Fatalf("get = %+v, %v, want the clients in eu-west-1", c, err)
		}
	}
	if calls != 1 {
		t.Errorf("exploration called %d times, want once", calls)
	}
}

func TestExplorerFailure(t *testing.T) {
	calls := 0
	rec := &toolkittest.Recorder{}
	x := &explorer{exploration: func(context.Context) (aws.Config, error) {
		calls++
		return aws.Config{}, &cdkerr.Error{Msg: "no lookup role"}
	}, io: iohelper.New(rec, iohost.ActionDiagnose)}
	for range 2 {
		if c, err := x.get(t.Context()); err != nil || c != nil {
			t.Fatalf("get = %+v, %v, want no clients and no error", c, err)
		}
	}
	if calls != 1 {
		t.Errorf("exploration called %d times, want once", calls)
	}
	if got, want := debugs(rec), []string{"Additional exploration SDK provider failed: no lookup role"}; !slices.Equal(got, want) {
		t.Errorf("debug messages = %q, want %q", got, want)
	}
}

func TestExplorerCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	calls := 0
	rec := &toolkittest.Recorder{}
	x := &explorer{exploration: func(ctx context.Context) (aws.Config, error) { calls++; return aws.Config{}, ctx.Err() }, io: iohelper.New(rec, iohost.ActionDiagnose)}
	if _, err := x.get(ctx); err != context.Canceled {
		t.Errorf("get = %v, want the context's error", err)
	}
	// A cancelled call isn't remembered.
	if c, err := x.get(t.Context()); err != nil || c == nil || calls != 2 {
		t.Errorf("get after cancellation = %+v, %v after %d calls, want the exploration called again", c, err, calls)
	}
	if got := debugs(rec); len(got) != 0 {
		t.Errorf("debug messages = %q, want none for a cancellation", got)
	}
}

func TestNoExploration(t *testing.T) {
	var x *explorer
	if c, err := x.get(t.Context()); c != nil || err != nil {
		t.Errorf("get = %+v, %v, want nothing", c, err)
	}
	if c, err := (&explorer{}).get(t.Context()); c != nil || err != nil {
		t.Errorf("get without exploration = %+v, %v, want nothing", c, err)
	}
}
