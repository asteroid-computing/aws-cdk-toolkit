// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package bootstrap

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

const param = "/cdk-bootstrap/hnb659fds/version"

var env = cloudassembly.Environment{Name: "aws://123456789012/eu-west-2", Account: "123456789012", Region: "eu-west-2"}

type fixture struct {
	f   *awsfake.Server
	rec *toolkittest.Recorder
	r   *Registry
}

func newFixture(t *testing.T, stackName string) *fixture {
	f := awsfake.New(t)
	rec := &toolkittest.Recorder{}
	return &fixture{f: f, rec: rec, r: NewRegistry(stackName, iohelper.New(rec, iohost.ActionDeploy))}
}

func (x *fixture) env() *Environment {
	return x.r.For(env, x.f.ConfigFor(env.Region))
}

// toolkitStack answers DescribeStacks with the toolkit stack, in status, with outputs and parameters given as key and value pairs.
func (x *fixture) toolkitStack(status string, outputs, parameters []string) {
	var b strings.Builder
	b.WriteString(`<DescribeStacksResponse><DescribeStacksResult><Stacks><member><StackName>CDKToolkit</StackName><StackId>arn:aws:cloudformation:eu-west-2:123456789012:stack/CDKToolkit/guid</StackId><StackStatus>` + status + `</StackStatus><CreationTime>2024-01-01T00:00:00Z</CreationTime><Outputs>`)
	for i := 0; i+1 < len(outputs); i += 2 {
		b.WriteString(`<member><OutputKey>` + outputs[i] + `</OutputKey><OutputValue>` + outputs[i+1] + `</OutputValue></member>`)
	}
	b.WriteString(`</Outputs><Parameters>`)
	for i := 0; i+1 < len(parameters); i += 2 {
		b.WriteString(`<member><ParameterKey>` + parameters[i] + `</ParameterKey><ParameterValue>` + parameters[i+1] + `</ParameterValue></member>`)
	}
	b.WriteString(`</Parameters></member></Stacks></DescribeStacksResult></DescribeStacksResponse>`)
	x.f.On("DescribeStacks", b.String())
}

func (x *fixture) noToolkitStack() {
	x.f.OnError("DescribeStacks", http.StatusBadRequest, queryError("ValidationError", "Stack with id CDKToolkit does not exist"))
}

func (x *fixture) ssmValue(value string) {
	x.f.On("GetParameter", `{"Parameter": {"Name": "`+param+`", "Type": "String", "Value": "`+value+`"}}`)
}

func (x *fixture) ssmError(code string) {
	x.f.OnError("GetParameter", http.StatusBadRequest, `{"__type": "`+code+`", "message": "the message"}`)
}

func queryError(code, msg string) string {
	return `<ErrorResponse><Error><Type>Sender</Type><Code>` + code + `</Code><Message>` + msg + `</Message></Error><RequestId>1</RequestId></ErrorResponse>`
}

func ptr(v int) *int { return &v }

// wantError checks that err is a cdkerr.Error with code, and kind, and the environment for a bootstrap error.
func wantError(t *testing.T, err error, kind cdkerr.Kind, code, msg string) *cdkerr.Error {
	t.Helper()
	e, ok := errors.AsType[*cdkerr.Error](err)
	if !ok || e.Kind != kind || e.Code != code {
		t.Fatalf("error = %#v; want a %s error with code %s", err, kind, code)
	}
	if msg != "" && e.Msg != msg {
		t.Errorf("message = %q\nwant      %q", e.Msg, msg)
	}
	if kind == cdkerr.KindBootstrap && (e.Environment == nil || *e.Environment != (cdkerr.Environment{Account: env.Account, Region: env.Region})) {
		t.Errorf("Environment = %v; want %s", e.Environment, env.Name)
	}
	return e
}

func TestValidateVersionNothingExpected(t *testing.T) {
	x := newFixture(t, "")
	if err := x.env().ValidateVersion(t.Context(), nil, param); err != nil {
		t.Error(err)
	}
}

func TestValidateVersionFromSSM(t *testing.T) {
	x := newFixture(t, "")
	x.ssmValue("21")
	e := x.env()
	if err := e.ValidateVersion(t.Context(), ptr(21), param); err != nil {
		t.Errorf("at version 21: %v", err)
	}
	err := e.ValidateVersion(t.Context(), ptr(22), param)
	wantError(t, err, cdkerr.KindBootstrap, "OutdatedBootstrapStack", "This CDK deployment requires bootstrap stack version '22', found '21' in aws://123456789012/eu-west-2. Please run 'cdk bootstrap'.")
	calls := x.f.CallsTo("GetParameter")
	if len(calls) != 1 {
		t.Fatalf("GetParameter called %d times, want once", len(calls))
	}
	if body := calls[0].Body; !strings.Contains(body, `"WithDecryption":true`) || !strings.Contains(body, param) {
		t.Errorf("GetParameter body = %s", body)
	}
}

func TestVersionFromSSMParameterParsing(t *testing.T) {
	for value, want := range map[string]int{" 21": 21, "21abc": 21, "+7": 7, "021": 21} {
		x := newFixture(t, "")
		x.ssmValue(value)
		if got, err := x.env().VersionFromSSMParameter(t.Context(), param); err != nil || got != want {
			t.Errorf("value %q: VersionFromSSMParameter = %d, %v; want %d", value, got, err, want)
		}
	}
	x := newFixture(t, "")
	x.ssmValue("abc")
	_, err := x.env().VersionFromSSMParameter(t.Context(), param)
	wantError(t, err, cdkerr.KindToolkit, "SsmParameterNotANumber", "SSM parameter "+param+" not a number: abc")

	x = newFixture(t, "")
	x.f.On("GetParameter", `{"Parameter": {"Name": "`+param+`"}}`)
	_, err = x.env().VersionFromSSMParameter(t.Context(), param)
	wantError(t, err, cdkerr.KindToolkit, "SsmParameterNotANumber", "SSM parameter "+param+" not a number: undefined")
}

func TestVersionFromSSMParameterNotFound(t *testing.T) {
	x := newFixture(t, "")
	x.ssmError("ParameterNotFound")
	_, err := x.env().VersionFromSSMParameter(t.Context(), param)
	e := wantError(t, err, cdkerr.KindBootstrap, "SsmParameterNotFound", "SSM parameter "+param+" not found in aws://123456789012/eu-west-2. Has the environment been bootstrapped? Please run 'cdk bootstrap' (see https://docs.aws.amazon.com/cdk/latest/guide/bootstrapping.html)")
	if e.Err == nil {
		t.Error("the SDK's error isn't kept as the cause")
	}
}

// Reading the parameter is denied: the output is believed only below version 5 (E.1-D1).
func TestValidateVersionAccessDeniedFallback(t *testing.T) {
	t.Run("below 5", func(t *testing.T) {
		x := newFixture(t, "")
		x.ssmError("AccessDeniedException")
		x.toolkitStack("UPDATE_COMPLETE", []string{"BootstrapVersion", "4"}, nil)
		e := x.env()
		if err := e.ValidateVersion(t.Context(), ptr(4), param); err != nil {
			t.Fatal(err)
		}
		warnings := 0
		for _, m := range x.rec.Messages() {
			if m.Level == iohost.LevelWarn {
				warnings++
				if m.Text != "Could not read SSM parameter "+param+": the message, falling back to version from CDKToolkit" {
					t.Errorf("warning = %q", m.Text)
				}
			}
		}
		if warnings != 1 {
			t.Errorf("%d warnings, want 1", warnings)
		}
		err := e.ValidateVersion(t.Context(), ptr(5), param)
		wantError(t, err, cdkerr.KindBootstrap, "OutdatedBootstrapStack", "This CDK deployment requires bootstrap stack version '5', found '4' in aws://123456789012/eu-west-2. Please run 'cdk bootstrap'.")
	})
	t.Run("at 5", func(t *testing.T) {
		x := newFixture(t, "")
		x.ssmError("AccessDenied")
		x.toolkitStack("UPDATE_COMPLETE", []string{"BootstrapVersion", "5"}, nil)
		err := x.env().ValidateVersion(t.Context(), ptr(6), param)
		e := wantError(t, err, cdkerr.KindToolkit, "BootstrapVersionSsmConfirmationFailed", "This CDK deployment requires bootstrap stack version '6', but during the confirmation via SSM parameter "+param+" the following error occurred: AccessDenied: the message")
		if e.Err == nil {
			t.Error("the SDK's error isn't kept as the cause")
		}
	})
	t.Run("no toolkit stack", func(t *testing.T) {
		x := newFixture(t, "")
		x.ssmError("AccessDeniedException")
		x.noToolkitStack()
		err := x.env().ValidateVersion(t.Context(), ptr(6), param)
		wantError(t, err, cdkerr.KindToolkit, "BootstrapVersionSsmConfirmationFailed", "")
	})
	t.Run("another error", func(t *testing.T) {
		x := newFixture(t, "")
		x.ssmError("InternalServerError")
		if err := x.env().ValidateVersion(t.Context(), ptr(6), param); err == nil || x.f.CallsTo("DescribeStacks") != nil {
			t.Errorf("ValidateVersion = %v; want GetParameter's error, without looking the toolkit stack up", err)
		}
	})
}

func TestValidateVersionFromToolkitStack(t *testing.T) {
	x := newFixture(t, "")
	x.toolkitStack("UPDATE_COMPLETE", []string{"BootstrapVersion", "23"}, nil)
	e := x.env()
	if err := e.ValidateVersion(t.Context(), ptr(23), ""); err != nil {
		t.Errorf("at version 23: %v", err)
	}
	err := e.ValidateVersion(t.Context(), ptr(24), "")
	wantError(t, err, cdkerr.KindBootstrap, "OutdatedBootstrapStack", "This CDK deployment requires bootstrap stack version '24', found '23' in aws://123456789012/eu-west-2. Please run 'cdk bootstrap'.")

	// a stack with no BootstrapVersion output is at version 0
	x = newFixture(t, "")
	x.toolkitStack("CREATE_COMPLETE", nil, nil)
	wantError(t, x.env().ValidateVersion(t.Context(), ptr(1), ""), cdkerr.KindBootstrap, "OutdatedBootstrapStack", "")

	// an output that isn't a number is NaN upstream, which passes
	x = newFixture(t, "")
	x.toolkitStack("CREATE_COMPLETE", []string{"BootstrapVersion", "abc"}, nil)
	if err := x.env().ValidateVersion(t.Context(), ptr(30), ""); err != nil {
		t.Errorf("with a non-numeric output: %v", err)
	}
}

// recorded is a version a registry's recorder was called with.
type recorded struct {
	env     cloudassembly.Environment
	version int
	ok      bool
}

// recording gives the fixture a registry with a recorder, and returns the versions the recorder has been called with.
func (x *fixture) recording() *[]recorded {
	var got []recorded
	x.r = NewRegistry("", iohelper.New(x.rec, iohost.ActionDeploy), WithVersionRecorder(func(env cloudassembly.Environment, version int, ok bool) {
		got = append(got, recorded{env, version, ok})
	}))
	return &got
}

// A check records the version it read before it can fail, for each way of reading one, and a check with nothing expected reads and records none.
func TestValidateVersionRecords(t *testing.T) {
	for _, tc := range []struct {
		name     string
		setup    func(x *fixture)
		expected *int
		param    string
		wantErr  string // the error's code, empty when the check passes
		want     []recorded
	}{
		{"SSM parameter", func(x *fixture) { x.ssmValue("21") }, ptr(21), param, "", []recorded{{env, 21, true}}},
		{"outdated SSM parameter", func(x *fixture) { x.ssmValue("21") }, ptr(22), param, "OutdatedBootstrapStack", []recorded{{env, 21, true}}},
		{"toolkit stack output", func(x *fixture) { x.toolkitStack("UPDATE_COMPLETE", []string{"BootstrapVersion", "23"}, nil) }, ptr(23), "", "", []recorded{{env, 23, true}}},
		{"outdated toolkit stack output", func(x *fixture) { x.toolkitStack("UPDATE_COMPLETE", []string{"BootstrapVersion", "23"}, nil) }, ptr(24), "", "OutdatedBootstrapStack", []recorded{{env, 23, true}}},
		{"no output", func(x *fixture) { x.toolkitStack("CREATE_COMPLETE", nil, nil) }, ptr(1), "", "OutdatedBootstrapStack", []recorded{{env, 0, true}}},
		{"output that isn't a number", func(x *fixture) { x.toolkitStack("CREATE_COMPLETE", []string{"BootstrapVersion", "abc"}, nil) }, ptr(30), "", "", []recorded{{env, 0, false}}},
		{"output after access denied", func(x *fixture) {
			x.ssmError("AccessDeniedException")
			x.toolkitStack("UPDATE_COMPLETE", []string{"BootstrapVersion", "4"}, nil)
		}, ptr(4), param, "", []recorded{{env, 4, true}}},
		{"output of 5 after access denied", func(x *fixture) {
			x.ssmError("AccessDeniedException")
			x.toolkitStack("UPDATE_COMPLETE", []string{"BootstrapVersion", "5"}, nil)
		}, ptr(6), param, "BootstrapVersionSsmConfirmationFailed", nil},
		{"SSM parameter that isn't there", func(x *fixture) { x.ssmError("ParameterNotFound") }, ptr(6), param, "SsmParameterNotFound", nil},
		{"nothing expected", func(x *fixture) {}, nil, param, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newFixture(t, "")
			got := x.recording()
			tc.setup(x)
			err := x.env().ValidateVersion(t.Context(), tc.expected, tc.param)
			if tc.wantErr == "" {
				if err != nil {
					t.Errorf("ValidateVersion = %v, want nil", err)
				}
			} else if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Code != tc.wantErr {
				t.Errorf("ValidateVersion = %v, want code %s", err, tc.wantErr)
			}
			if !slices.Equal(*got, tc.want) {
				t.Errorf("recorded %+v, want %+v", *got, tc.want)
			}
		})
	}
}

func TestToolkitNotFound(t *testing.T) {
	const notFoundMsg = "This deployment requires a bootstrap stack with a known name; pass '--toolkit-stack-name' or switch to using the 'DefaultStackSynthesizer' (see https://docs.aws.amazon.com/cdk/latest/guide/bootstrapping.html)"
	t.Run("missing", func(t *testing.T) {
		x := newFixture(t, "")
		x.noToolkitStack()
		err := x.env().ValidateVersion(t.Context(), ptr(6), "")
		wantError(t, err, cdkerr.KindToolkit, "BootstrapStackNotFound", notFoundMsg)
		var debug []string
		for _, m := range x.rec.Messages() {
			debug = append(debug, m.Text)
		}
		if !strings.Contains(strings.Join(debug, "\n"), `The environment aws://123456789012/eu-west-2 doesn't have the CDK toolkit stack (CDKToolkit) installed. Use cdk bootstrap "aws://123456789012/eu-west-2" to setup your environment for use with the toolkit.`) {
			t.Errorf("messages = %q", debug)
		}
	})
	t.Run("creation failed", func(t *testing.T) {
		x := newFixture(t, "")
		x.toolkitStack("ROLLBACK_COMPLETE", []string{"BootstrapVersion", "30"}, nil)
		info, err := x.env().Toolkit(t.Context())
		if err != nil || info.Found() {
			t.Fatalf("Toolkit = %+v, %v; want not found", info, err)
		}
		_, err = info.BucketName()
		wantError(t, err, cdkerr.KindToolkit, "BootstrapStackNotFound", notFoundMsg)
	})
	t.Run("lookup error kept until used", func(t *testing.T) {
		x := newFixture(t, "")
		x.f.OnError("DescribeStacks", http.StatusBadRequest, queryError("AccessDenied", "not allowed"))
		info, err := x.env().Toolkit(t.Context())
		if err != nil || info.Found() {
			t.Fatalf("Toolkit = %+v, %v; want not found, without an error (E.1-D3)", info, err)
		}
		_, err = info.Version()
		e := wantError(t, err, cdkerr.KindToolkit, "BootstrapStackNotFound", "")
		if !strings.Contains(e.Msg, "during its lookup the following error occurred") || !strings.Contains(e.Msg, "not allowed") {
			t.Errorf("message = %q; want it to carry the lookup error", e.Msg)
		}
	})
}

func TestToolkitInfo(t *testing.T) {
	x := newFixture(t, "MyToolkit")
	x.toolkitStack("UPDATE_COMPLETE", []string{"BucketName", "cdk-bucket", "BucketDomainName", "cdk-bucket.s3.eu-west-2.amazonaws.com", "BootstrapVersion", "30"}, []string{"BootstrapVariant", "Custom"})
	info, err := x.env().Toolkit(t.Context())
	if err != nil || !info.Found() || info.StackName != "MyToolkit" {
		t.Fatalf("Toolkit = %+v, %v", info, err)
	}
	awsfake.WantParams(t, x.f.CallsTo("DescribeStacks")[0], map[string]string{"StackName": "MyToolkit"})
	if v, err := info.BucketName(); err != nil || v != "cdk-bucket" {
		t.Errorf("BucketName = %q, %v", v, err)
	}
	if v, err := info.BucketURL(); err != nil || v != "https://cdk-bucket.s3.eu-west-2.amazonaws.com" {
		t.Errorf("BucketURL = %q, %v", v, err)
	}
	if v, err := info.Version(); err != nil || v != 30 {
		t.Errorf("Version = %d, %v", v, err)
	}
	if v, err := info.Variant(); err != nil || v != "Custom" {
		t.Errorf("Variant = %q, %v", v, err)
	}
	if s, err := info.Stack(); err != nil || s.Name() != "MyToolkit" {
		t.Errorf("Stack = %v, %v", s, err)
	}
	_, err = info.RepositoryName()
	wantError(t, err, cdkerr.KindToolkit, "MissingBootstrapStackOutput", "The CDK toolkit stack (MyToolkit) does not have an output named ImageRepositoryName. Use 'cdk bootstrap' to correct this.")

	x = newFixture(t, "")
	x.toolkitStack("UPDATE_COMPLETE", []string{"BootstrapVersion", "x"}, nil)
	info, _ = x.env().Toolkit(t.Context())
	if v, err := info.Variant(); err != nil || v != DefaultVariant {
		t.Errorf("Variant without the parameter = %q, %v", v, err)
	}
	_, err = info.Version()
	wantError(t, err, cdkerr.KindToolkit, "InvalidBootstrapVersion", "")
}

// Each environment's toolkit stack and parameters are read once per registry, whichever Environment asks.
func TestRegistryCaches(t *testing.T) {
	x := newFixture(t, "")
	x.toolkitStack("UPDATE_COMPLETE", []string{"BootstrapVersion", "30"}, nil)
	x.ssmValue("30")
	for range 3 {
		e := x.env()
		if err := e.ValidateVersion(t.Context(), ptr(6), param); err != nil {
			t.Fatal(err)
		}
		if err := e.ValidateVersion(t.Context(), ptr(6), ""); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(x.f.CallsTo("GetParameter")); n != 1 {
		t.Errorf("GetParameter called %d times, want once", n)
	}
	if n := len(x.f.CallsTo("DescribeStacks")); n != 1 {
		t.Errorf("DescribeStacks called %d times, want once", n)
	}

	// another region is another environment
	other := cloudassembly.Environment{Name: "aws://123456789012/us-east-1", Account: "123456789012", Region: "us-east-1"}
	if _, err := x.r.For(other, x.f.ConfigFor(other.Region)).VersionFromSSMParameter(t.Context(), param); err != nil {
		t.Fatal(err)
	}
	if n := len(x.f.CallsTo("GetParameter")); n != 2 {
		t.Errorf("GetParameter called %d times across two environments, want twice", n)
	}
}

// The registry is what awsauth.Access reads lookup roles' bootstrap versions with.
func TestRegistryAsBootstrapVersions(t *testing.T) {
	x := newFixture(t, "")
	x.ssmValue("8")
	var versions awsauth.BootstrapVersions = x.r
	v, err := versions.VersionFromSSMParameter(t.Context(), awsauth.Target{Config: x.f.ConfigFor(env.Region), Environment: env}, param)
	if err != nil || v != 8 {
		t.Errorf("VersionFromSSMParameter = %d, %v; want 8", v, err)
	}
}

func TestValidateStackVersion(t *testing.T) {
	x := newFixture(t, "")
	x.ssmValue("22")
	e := x.env()
	err := e.ValidateStackVersion(t.Context(), "Stack1", ptr(RollbackVersion), param)
	outer := wantError(t, err, cdkerr.KindToolkit, "BootstrapVersionValidation", "Stack1: This CDK deployment requires bootstrap stack version '23', found '22' in aws://123456789012/eu-west-2. Please run 'cdk bootstrap'.")
	if !errors.Is(outer, &cdkerr.Error{Kind: cdkerr.KindBootstrap, Code: "OutdatedBootstrapStack"}) {
		t.Error("the bootstrap error, which carries the environment, isn't the cause")
	}

	x = newFixture(t, "")
	x.ssmValue("23")
	if err := x.env().ValidateStackVersion(t.Context(), "Stack1", ptr(RollbackVersion), param); err != nil {
		t.Errorf("the rollback gate at version 23: %v", err)
	}
}

// The cross-account check, which fails open (E.1-D4).
func TestAllowCrossAccountAssetPublishing(t *testing.T) {
	tests := []struct {
		name    string
		outputs []string
		want    bool
	}{
		{"version 21", []string{"BucketName", "cdk-bucket", "BootstrapVersion", "21"}, true},
		{"version 20 with a bucket", []string{"BucketName", "cdk-bucket", "BootstrapVersion", "20"}, false},
		{"version 20 without a bucket output", []string{"BootstrapVersion", "20"}, true},
		{"version 20 with a dummy bucket", []string{"BucketName", "-", "BootstrapVersion", "20"}, true},
		{"version 20 with a masked bucket", []string{"BucketName", "***", "BootstrapVersion", "20"}, true},
		{"no version output", []string{"BucketName", "cdk-bucket"}, true},
		{"a version that isn't a number", []string{"BucketName", "cdk-bucket", "BootstrapVersion", "x"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x := newFixture(t, "")
			x.toolkitStack("UPDATE_COMPLETE", tt.outputs, nil)
			if got, err := x.env().AllowCrossAccountAssetPublishing(t.Context()); err != nil || got != tt.want {
				t.Errorf("AllowCrossAccountAssetPublishing = %t, %v; want %t", got, err, tt.want)
			}
		})
	}

	x := newFixture(t, "")
	x.noToolkitStack()
	if got, err := x.env().AllowCrossAccountAssetPublishing(t.Context()); err != nil || !got {
		t.Errorf("without a toolkit stack: %t, %v; want true", got, err)
	}
	var texts []string
	for _, m := range x.rec.Messages() {
		texts = append(texts, m.Text)
	}
	want := []string{"Error determining cross account asset publishing: Error retrieving toolkit stack info: ValidationError: Stack with id CDKToolkit does not exist", "Defaulting to allowing cross account asset publishing"}
	if strings.Join(texts, "\n") != strings.Join(want, "\n") {
		t.Errorf("messages = %q\nwant %q", texts, want)
	}
}

func TestParseInt(t *testing.T) {
	tests := []struct {
		in   string
		want int
		ok   bool
	}{
		{"21", 21, true}, {" 21", 21, true}, {"\t\n 21", 21, true}, {"\u00a021", 21, true}, {"\ufeff21", 21, true},
		{"21abc", 21, true}, {"21.9", 21, true}, {"-3", -3, true}, {"+3", 3, true}, {"007", 7, true},
		{"", 0, false}, {"abc", 0, false}, {"-", 0, false}, {" ", 0, false}, {"0x10", 0, true}, {"undefined", 0, false},
	}
	for _, tt := range tests {
		if got, ok := parseInt(tt.in); got != tt.want || ok != tt.ok {
			t.Errorf("parseInt(%q) = %d, %t; want %d, %t", tt.in, got, ok, tt.want, tt.ok)
		}
	}
}
