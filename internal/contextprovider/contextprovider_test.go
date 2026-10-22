// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package contextprovider

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
	"github.com/aws/aws-sdk-go-v2/aws"
)

// providerFunc is a Provider written as a function.
type providerFunc func(ctx context.Context, q Query) (any, error)

func (f providerFunc) Value(ctx context.Context, q Query) (any, error) { return f(ctx, q) }

const testProvider cloudassembly.ContextProvider = "testprovider"

func provide(t *testing.T, opts Options, missing ...cloudassembly.MissingContext) map[string]jsontext.Value {
	t.Helper()
	updates, err := ProvideValues(t.Context(), iohelper.New(&toolkittest.Recorder{}, iohost.ActionSynth), missing, opts)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]jsontext.Value{}
	for _, u := range updates {
		out[u.Key] = u.Value
	}
	return out
}

func failing(err error) Registry {
	return Registry{testProvider: providerFunc(func(context.Context, Query) (any, error) { return nil, err })}
}

func errorFields(t *testing.T, v jsontext.Value) (string, bool) {
	t.Helper()
	var e struct {
		Error     string `json:"$providerError"`
		Transient bool   `json:"$dontSaveContext"`
	}
	if err := json.Unmarshal(v, &e); err != nil {
		t.Fatalf("value %s: %v", v, err)
	}
	return e.Error, e.Transient
}

// fakeAWS resolves environments as they are, and gives every account the partition "aws".
type fakeAWS struct{}

func (fakeAWS) ResolveEnvironment(_ context.Context, env cloudassembly.Environment) (cloudassembly.Environment, error) {
	return env, nil
}

func (fakeAWS) Partition(context.Context, cloudassembly.Environment) (string, error) {
	return "aws", nil
}

func (fakeAWS) Config(context.Context, cloudassembly.Environment, LookupRole) (aws.Config, error) {
	return aws.Config{}, nil
}

var query = cloudassembly.MissingContext{Key: "asdf", Provider: testProvider, Props: jsontext.Value(`{"account": "1234", "region": "us-east-1"}`)}

// The tests up to TestPluginWithoutEnvironment are ported from upstream's generic.test.ts.

func TestErrorsBecomeTransientValues(t *testing.T) {
	got := provide(t, Options{Providers: failing(errors.New("Something went wrong"))}, query)
	msg, transient := errorFields(t, got["asdf"])
	if msg != "Something went wrong" || !transient {
		t.Errorf("value = %s, want a transient provider error", got["asdf"])
	}
}

func TestLookupRoleARNIsResolved(t *testing.T) {
	p := providerFunc(func(_ context.Context, q Query) (any, error) {
		var props struct {
			LookupRoleArn string `json:"lookupRoleArn"`
		}
		json.Unmarshal(q.Props, &props)
		if props.LookupRoleArn == "" {
			return nil, errors.New("no lookupRoleArn")
		}
		if strings.Contains(props.LookupRoleArn, "${AWS::Partition}") {
			return nil, errors.New("partition not resolved")
		}
		return "some resolved value", nil
	})
	m := query
	m.Props = jsontext.Value(`{"account": "1234", "region": "us-east-1", "lookupRoleArn": "arn:${AWS::Partition}:iam::280619947791:role/cdk-hnb659fds-lookup-role-280619947791-us-east-1"}`)
	got := provide(t, Options{Providers: Registry{testProvider: p}, AWS: fakeAWS{}}, m)
	if string(got["asdf"]) != `"some resolved value"` {
		t.Errorf("value = %s", got["asdf"])
	}
}

func TestToolkitErrorCausesAreShown(t *testing.T) {
	err := &cdkerr.Error{Kind: cdkerr.KindContextProvider, Code: "ContextProviderFailed", Msg: "Something went wrong", Err: errors.New("And this is the reason")}
	got := provide(t, Options{Providers: failing(err)}, query)
	if msg, _ := errorFields(t, got["asdf"]); msg != "Something went wrong\nAnd this is the reason" {
		t.Errorf("message = %q", msg)
	}
}

func TestPlugin(t *testing.T) {
	called := false
	plugin := providerFunc(func(context.Context, Query) (any, error) { called = true; return "", nil })
	m := cloudassembly.MissingContext{Key: "asdf", Provider: cloudassembly.ContextProviderPlugin, Props: jsontext.Value(`{"account": "1234", "region": "us-east-1", "pluginName": "prov"}`)}
	provide(t, Options{Plugins: map[string]Provider{"prov": plugin}}, m)
	if !called {
		t.Error("the plugin was not called")
	}
}

func TestPluginWithoutEnvironment(t *testing.T) {
	var env cloudassembly.Environment
	plugin := providerFunc(func(_ context.Context, q Query) (any, error) { env = q.Environment; return "yay", nil })
	m := cloudassembly.MissingContext{Key: "asdf", Provider: cloudassembly.ContextProviderPlugin, Props: jsontext.Value(`{"banana": "yellow", "pluginName": "prov"}`)}
	got := provide(t, Options{Plugins: map[string]Provider{"prov": plugin}, AWS: fakeAWS{}}, m)
	if string(got["asdf"]) != `"yay"` {
		t.Errorf("value = %s", got["asdf"])
	}
	if env != (cloudassembly.Environment{Name: "?", Account: "?", Region: "?"}) {
		t.Errorf("environment = %+v, want all ?", env)
	}
}

func TestUnrecognizedProviders(t *testing.T) {
	io := iohelper.New(&toolkittest.Recorder{}, iohost.ActionSynth)
	_, err := ProvideValues(t.Context(), io, []cloudassembly.MissingContext{query}, Options{})
	var e *cdkerr.Error
	if !errors.As(err, &e) || e.Kind != cdkerr.KindContextProvider || e.Code != "UnrecognizedProvider" || !strings.Contains(e.Msg, "testprovider") {
		t.Errorf("unknown provider: error = %v", err)
	}
	m := cloudassembly.MissingContext{Key: "k", Provider: cloudassembly.ContextProviderPlugin, Props: jsontext.Value(`{"pluginName": "nope"}`)}
	_, err = ProvideValues(t.Context(), io, []cloudassembly.MissingContext{m}, Options{})
	if !errors.As(err, &e) || e.Code != "UnrecognizedPlugin" || !strings.Contains(e.Msg, "plugin:nope") {
		t.Errorf("unknown plugin: error = %v", err)
	}
}

func TestQueryAndMessages(t *testing.T) {
	rec := &toolkittest.Recorder{}
	var q Query
	p := providerFunc(func(ctx context.Context, got Query) (any, error) {
		q = got
		got.Messages.Info(ctx, "looking")
		got.Messages.Debug(ctx, "details")
		return map[string]any{"vpcId": "vpc-1"}, nil
	})
	updates, err := ProvideValues(t.Context(), iohelper.New(rec, iohost.ActionSynth), []cloudassembly.MissingContext{query, {Key: "second", Provider: testProvider, Props: jsontext.Value(`{}`)}}, Options{Providers: Registry{testProvider: p}})
	if err != nil {
		t.Fatal(err)
	}
	if len(updates) != 2 || updates[0].Key != "asdf" || updates[1].Key != "second" || string(updates[0].Value) != `{"vpcId":"vpc-1"}` {
		t.Errorf("updates = %+v", updates)
	}
	if q.Key != "second" {
		t.Errorf("last query key = %q", q.Key)
	}
	for _, code := range []iohost.Code[iohost.ContextProviderMessageSource]{iohost.AssemblyI0300, iohost.AssemblyI0301} {
		msgs := rec.WithCode(code.ID)
		if len(msgs) != 2 {
			t.Fatalf("%s messages = %+v", code.ID, msgs)
		}
		if src, ok := code.Data(msgs[0]); !ok || src.Provider != "testprovider" {
			t.Errorf("%s payload = %+v", code.ID, msgs[0].Data)
		}
	}

	// Without AWS, the environment is made from the query, and the role ARN passed on as it is.
	m := query
	m.Props = jsontext.Value(`{"account": "1234", "region": "us-east-1", "lookupRoleArn": "arn:${AWS::Partition}:iam::1234:role/x"}`)
	provide(t, Options{Providers: Registry{testProvider: p}}, m)
	if q.Environment != cloudassembly.MakeEnvironment("1234", "us-east-1") || !strings.Contains(string(q.Props), "${AWS::Partition}") {
		t.Errorf("query = %+v", q)
	}
}

func TestUnencodableValueIsAnError(t *testing.T) {
	p := providerFunc(func(context.Context, Query) (any, error) { return make(chan int), nil })
	got := provide(t, Options{Providers: Registry{testProvider: p}}, query)
	if msg, transient := errorFields(t, got["asdf"]); !transient || !strings.Contains(msg, "encoding the value") {
		t.Errorf("value = %s", got["asdf"])
	}
}

// A lookup cut short by cancellation stops the loop, rather than becoming a provider error, and the values found before it are returned (G.10).
func TestCancelledLookup(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var asked []string
	p := providerFunc(func(ctx context.Context, q Query) (any, error) {
		asked = append(asked, q.Key)
		if q.Key == "b" {
			cancel()
			return nil, ctx.Err()
		}
		return "value of " + q.Key, nil
	})
	missing := []cloudassembly.MissingContext{{Key: "a", Provider: testProvider, Props: jsontext.Value(`{}`)}, {Key: "b", Provider: testProvider, Props: jsontext.Value(`{}`)}, {Key: "c", Provider: testProvider, Props: jsontext.Value(`{}`)}}
	updates, err := ProvideValues(ctx, iohelper.New(&toolkittest.Recorder{}, iohost.ActionSynth), missing, Options{Providers: Registry{testProvider: p}})
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "looking up context b") {
		t.Errorf("ProvideValues() error = %v, want the context's, naming b", err)
	}
	if len(updates) != 1 || updates[0].Key != "a" {
		t.Errorf("updates = %v, want only a's", updates)
	}
	if strings.Join(asked, ",") != "a,b" {
		t.Errorf("asked for %v, want a and b, and nothing after the cancellation", asked)
	}
}
