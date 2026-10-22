// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package awsauth

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
	"github.com/aws/aws-sdk-go-v2/aws"
)

// isolate clears the AWS environment the SDK reads and points it at a config file and a credentials file holding config and credentials, in a temporary directory.
// It also turns instance metadata off, so that no test waits on it.
func isolate(t *testing.T, config, credentials string) {
	t.Helper()
	for _, k := range []string{
		"AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_REGION", "AWS_DEFAULT_REGION",
		"AWS_ACCESS_KEY_ID", "AWS_ACCESS_KEY", "AWS_SECRET_ACCESS_KEY", "AWS_SECRET_KEY", "AWS_SESSION_TOKEN",
		"AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ROLE_ARN", "AWS_ROLE_SESSION_NAME", "AWS_CA_BUNDLE",
		"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_CONTAINER_AUTHORIZATION_TOKEN",
	} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	t.Setenv("AWS_CONFIG_FILE", write("config", config))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", write("credentials", credentials))
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
}

func newHelper() (*iohelper.Helper, *toolkittest.Recorder) {
	rec := &toolkittest.Recorder{}
	return iohelper.New(rec, iohost.ActionSynth), rec
}

func baseConfig(t *testing.T, opts Options) (aws.Config, *toolkittest.Recorder) {
	t.Helper()
	io, rec := newHelper()
	cfg, err := BaseConfig(t.Context(), io, opts)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, rec
}

// accessKey returns the access key ID of the credentials cfg resolves.
func accessKey(t *testing.T, cfg aws.Config) string {
	t.Helper()
	creds, err := cfg.Credentials.Retrieve(t.Context())
	if err != nil {
		t.Fatalf("retrieving credentials: %v", err)
	}
	return creds.AccessKeyID
}

const (
	configFile = `[default]
region = eu-west-1

[profile dev]
region = eu-central-1

[profile noregion]
`
	credentialsFile = `[default]
aws_access_key_id = AKIDDEFAULT
aws_secret_access_key = secret

[dev]
aws_access_key_id = AKIDDEV
aws_secret_access_key = secret

[noregion]
aws_access_key_id = AKIDNOREGION
aws_secret_access_key = secret
`
)

func TestBaseConfigDefaults(t *testing.T) {
	isolate(t, configFile, credentialsFile)
	cfg, _ := baseConfig(t, Options{})
	if cfg.Region != "eu-west-1" || accessKey(t, cfg) != "AKIDDEFAULT" {
		t.Errorf("region %q, key %q; want the default profile's", cfg.Region, accessKey(t, cfg))
	}
}

func TestBaseConfigProfile(t *testing.T) {
	isolate(t, configFile, credentialsFile)
	cfg, _ := baseConfig(t, Options{Profile: "dev"})
	if cfg.Region != "eu-central-1" || accessKey(t, cfg) != "AKIDDEV" {
		t.Errorf("region %q, key %q; want profile dev's", cfg.Region, accessKey(t, cfg))
	}

	// AWS_PROFILE picks the profile when none is given.
	t.Setenv("AWS_PROFILE", "dev")
	cfg, _ = baseConfig(t, Options{})
	if accessKey(t, cfg) != "AKIDDEV" {
		t.Errorf("AWS_PROFILE=dev: key %q", accessKey(t, cfg))
	}
}

// The precedence is the CDK CLI's: a given profile beats keys in the environment, which beat AWS_PROFILE.
func TestBaseConfigPrecedence(t *testing.T) {
	isolate(t, configFile, credentialsFile)
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDENV")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	t.Setenv("AWS_PROFILE", "dev")
	cfg, _ := baseConfig(t, Options{})
	if got := accessKey(t, cfg); got != "AKIDENV" {
		t.Errorf("environment keys and AWS_PROFILE: key %q, want the environment's", got)
	}
	cfg, _ = baseConfig(t, Options{Profile: "noregion"})
	if got := accessKey(t, cfg); got != "AKIDNOREGION" {
		t.Errorf("a given profile: key %q, want the profile's", got)
	}
}

func TestBaseConfigRegion(t *testing.T) {
	isolate(t, configFile, credentialsFile)
	t.Setenv("AWS_DEFAULT_REGION", "ap-south-1")
	if cfg, _ := baseConfig(t, Options{}); cfg.Region != "ap-south-1" {
		t.Errorf("AWS_DEFAULT_REGION: region %q", cfg.Region)
	}
	t.Setenv("AWS_REGION", "us-west-2")
	if cfg, _ := baseConfig(t, Options{}); cfg.Region != "us-west-2" {
		t.Errorf("AWS_REGION: region %q", cfg.Region)
	}
	if cfg, _ := baseConfig(t, Options{Region: "sa-east-1"}); cfg.Region != "sa-east-1" {
		t.Errorf("Options.Region: region %q, want it to win", cfg.Region)
	}
}

// The SDK reads a region from the credentials file, as the CDK CLI does.
func TestBaseConfigRegionFromCredentialsFile(t *testing.T) {
	isolate(t, "", "[default]\naws_access_key_id = AKID\naws_secret_access_key = secret\nregion = ca-central-1\n")
	if cfg, _ := baseConfig(t, Options{}); cfg.Region != "ca-central-1" {
		t.Errorf("region %q, want the credentials file's", cfg.Region)
	}
}

func TestBaseConfigRegionFallback(t *testing.T) {
	isolate(t, configFile, credentialsFile)
	cfg, rec := baseConfig(t, Options{Profile: "noregion"})
	if cfg.Region != DefaultRegion {
		t.Errorf("region %q, want %q", cfg.Region, DefaultRegion)
	}
	found := false
	for _, m := range rec.Messages() {
		found = found || strings.Contains(m.Text, `Unable to determine AWS region from environment or AWS configuration (profile: "noregion"), defaulting to 'us-east-1'`)
	}
	if !found {
		t.Errorf("no debug message for the default region: %+v", rec.Messages())
	}
}

func TestBaseConfigCallerConfig(t *testing.T) {
	isolate(t, configFile, credentialsFile)
	creds := aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: "AKIDCALLER", SecretAccessKey: "secret"}, nil
	})
	cfg, _ := baseConfig(t, Options{Config: &aws.Config{Region: "eu-north-1", Credentials: creds}, Profile: "dev", Region: "ignored"})
	if cfg.Region != "eu-north-1" || accessKey(t, cfg) != "AKIDCALLER" {
		t.Errorf("region %q, key %q; want the caller's config as it is", cfg.Region, accessKey(t, cfg))
	}
	if cfg, _ := baseConfig(t, Options{Config: &aws.Config{Credentials: creds}}); cfg.Region != DefaultRegion {
		t.Errorf("caller config without a region: region %q", cfg.Region)
	}
}

func TestBaseConfigHTTPClient(t *testing.T) {
	isolate(t, configFile, credentialsFile)
	client := &http.Client{}
	if cfg, _ := baseConfig(t, Options{HTTPClient: client}); cfg.HTTPClient != client {
		t.Errorf("HTTPClient = %v, want the given client", cfg.HTTPClient)
	}
}

func TestBaseConfigErrors(t *testing.T) {
	isolate(t, configFile, credentialsFile)
	io, _ := newHelper()
	if _, err := BaseConfig(t.Context(), io, Options{Profile: "nope"}); !errors.Is(err, cdkerr.ErrAuthentication) {
		t.Errorf("missing profile: error = %v", err)
	}
	t.Setenv("AWS_CA_BUNDLE", filepath.Join(t.TempDir(), "missing.pem"))
	if _, err := BaseConfig(t.Context(), io, Options{}); !errors.Is(err, cdkerr.ErrAuthentication) {
		t.Errorf("missing CA bundle: error = %v", err)
	}
}

func TestRegionFallbackReachesRoleProfile(t *testing.T) {
	// The SDK makes the STS client of a profile that assumes a role while it loads, so the fallback region must be in place by then.
	isolate(t, "[profile assumable]\nrole_arn = arn:aws:iam::66666:role/Assumable\nsource_profile = assumer\n", "[assumer]\naws_access_key_id = assumer\naws_secret_access_key = secret\n")
	var host string
	client := roundTripper(func(r *http.Request) (*http.Response, error) {
		host = r.URL.Host
		return nil, errors.New("not sent")
	})
	cfg, rec := baseConfig(t, Options{Profile: "assumable", HTTPClient: &http.Client{Transport: client}})
	cfg.Credentials.Retrieve(t.Context())
	if host != "sts.us-east-1.amazonaws.com" {
		t.Errorf("the role was assumed through %q, want sts.us-east-1.amazonaws.com", host)
	}
	if m := rec.Messages(); len(m) != 1 || !strings.Contains(m[0].Text, "defaulting to 'us-east-1'") {
		t.Errorf("messages = %+v", m)
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

const (
	mfaConfig      = "[profile mfa]\nregion = eu-west-1\nrole_arn = arn:aws:iam::66666:role/Protected\nsource_profile = assumer\nmfa_serial = arn:aws:iam::11111:mfa/me\n"
	mfaCredentials = "[assumer]\naws_access_key_id = AKIDASSUMER\naws_secret_access_key = secret\n"
)

// mfaFake starts the fake with a user who may assume the MFA-protected role, and returns a base configuration for the mfa profile whose host is rec.
func mfaFake(t *testing.T, rec iohost.Host) (aws.Config, *awsfake.Server) {
	t.Helper()
	f := awsfake.New(t)
	isolate(t, mfaConfig, mfaCredentials)
	f.RegisterUser("11111", "AKIDASSUMER", "")
	f.RegisterRole("66666", "arn:aws:iam::66666:role/Protected", "11111")
	cfg, err := BaseConfig(t.Context(), iohelper.New(rec, iohost.ActionSynth), Options{Profile: "mfa", HTTPClient: f.HTTPClient()})
	if err != nil {
		t.Fatal(err)
	}
	return cfg, f
}

func TestMFAToken(t *testing.T) {
	rec := &toolkittest.Recorder{Responses: map[string]any{iohost.SDKI1100.ID: "123456"}}
	cfg, f := mfaFake(t, rec)
	if _, err := cfg.Credentials.Retrieve(t.Context()); err != nil {
		t.Fatal(err)
	}
	reqs := rec.Requests()
	if len(reqs) != 1 {
		t.Fatalf("requests = %+v, want one", reqs)
	}
	want := iohost.SDKI1100.Req("MFA token for arn:aws:iam::11111:mfa/me", iohost.MFATokenRequest{DeviceARN: "arn:aws:iam::11111:mfa/me"}, "")
	if got := reqs[0]; got.Code != want.Code || got.Text != want.Text || got.Data != want.Data || got.Default != want.Default || got.Level != iohost.LevelInfo {
		t.Errorf("request = %+v, want %+v", got, want)
	}
	assumed := f.AssumedRoles()
	if len(assumed) != 1 || assumed[0].SerialNumber != "arn:aws:iam::11111:mfa/me" || assumed[0].TokenCode != "123456" {
		t.Errorf("AssumeRole calls = %+v, want one with the device and the token", assumed)
	}
	var debug []string
	for _, m := range rec.Messages() {
		if m.Level == iohost.LevelDebug {
			debug = append(debug, m.Text)
		}
	}
	if want := []string{"Require MFA token from MFA device with ARN arn:aws:iam::11111:mfa/me", "Successfully got MFA token from user"}; !slices.Equal(debug, want) {
		t.Errorf("debug messages = %q, want %q", debug, want)
	}
}

// A host that doesn't answer gives the empty default, which goes on to STS, as upstream sends it (D.4-D1).
func TestMFATokenUnanswered(t *testing.T) {
	cfg, f := mfaFake(t, &toolkittest.Recorder{})
	cfg.Credentials.Retrieve(t.Context())
	if assumed := f.AssumedRoles(); len(assumed) != 1 || assumed[0].TokenCode != "" || assumed[0].SerialNumber == "" {
		t.Errorf("AssumeRole calls = %+v, want one with the device and an empty token", assumed)
	}
}

// failingRequests is a host whose requests fail.
type failingRequests struct{ toolkittest.Recorder }

func (*failingRequests) Request(context.Context, iohost.Request) (any, error) {
	return nil, errors.New("no terminal")
}

func TestMFATokenHostError(t *testing.T) {
	cfg, f := mfaFake(t, &failingRequests{})
	_, err := cfg.Credentials.Retrieve(t.Context())
	e, ok := errors.AsType[*cdkerr.Error](err)
	if !ok || e.Kind != cdkerr.KindAuthentication || e.Code != "MfaTokenError" || e.Msg != "Error fetching MFA token: no terminal" {
		t.Errorf("Retrieve = %v, want upstream's MfaTokenError", err)
	}
	if assumed := f.AssumedRoles(); len(assumed) != 0 {
		t.Errorf("AssumeRole calls = %+v, want none", assumed)
	}
}

func TestMFATokenOnlyWhenNeeded(t *testing.T) {
	rec := &toolkittest.Recorder{}
	f := awsfake.New(t)
	isolate(t, "[profile plain]\nregion = eu-west-1\nrole_arn = arn:aws:iam::66666:role/Open\nsource_profile = assumer\n", mfaCredentials)
	f.RegisterUser("11111", "AKIDASSUMER", "")
	f.RegisterRole("66666", "arn:aws:iam::66666:role/Open", "11111")
	cfg, err := BaseConfig(t.Context(), iohelper.New(rec, iohost.ActionSynth), Options{Profile: "plain", HTTPClient: f.HTTPClient()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Credentials.Retrieve(t.Context()); err != nil {
		t.Fatal(err)
	}
	if reqs := rec.Requests(); len(reqs) != 0 {
		t.Errorf("requests = %+v, want none for a role without MFA", reqs)
	}
}

// contextHost answers MFA requests with a token, unless the request's context is done.
type contextHost struct{ toolkittest.Recorder }

func (h *contextHost) Request(ctx context.Context, req iohost.Request) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return "123456", nil
}

// The token is asked for when credentials are next needed, after the context BaseConfig was given may be done.
func TestMFATokenAfterCancel(t *testing.T) {
	f := awsfake.New(t)
	isolate(t, mfaConfig, mfaCredentials)
	f.RegisterUser("11111", "AKIDASSUMER", "")
	f.RegisterRole("66666", "arn:aws:iam::66666:role/Protected", "11111")
	ctx, cancel := context.WithCancel(t.Context())
	cfg, err := BaseConfig(ctx, iohelper.New(&contextHost{}, iohost.ActionSynth), Options{Profile: "mfa", HTTPClient: f.HTTPClient()})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := cfg.Credentials.Retrieve(t.Context()); err != nil {
		t.Fatalf("Retrieve after BaseConfig's context was cancelled = %v", err)
	}
	if assumed := f.AssumedRoles(); len(assumed) != 1 || assumed[0].TokenCode != "123456" {
		t.Errorf("AssumeRole calls = %+v, want one with the token", assumed)
	}
}
