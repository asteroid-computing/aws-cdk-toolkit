// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package awsauth

import (
	"context"
	"errors"
	"net/http"
	"os/user"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/contextprovider"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
)

// The tests in this file port upstream's sdk-provider tests, against the AWS fake's model of STS, and add tests of where this port differs.
// Upstream's plugin tests wait for credential plugins (D.5), and its MFA test for the MFA prompt (D.4).

// testFake is the fake stsFake started, whose HTTP client newProvider gives the provider.
var testFake *awsfake.Server

// stsFake starts the AWS fake, with config and credentials files holding config and credentials, for the providers newProvider makes.
func stsFake(t *testing.T, config, credentials string) *awsfake.Server {
	t.Helper()
	f := awsfake.New(t)
	isolate(t, config, credentials)
	testFake = f
	t.Cleanup(func() { testFake = nil })
	return f
}

func newProvider(t *testing.T, opts Options) (*Provider, *toolkittest.Recorder) {
	t.Helper()
	if testFake != nil && opts.Config == nil && opts.HTTPClient == nil {
		opts.HTTPClient = testFake.HTTPClient()
	}
	io, rec := newHelper()
	p, err := NewProvider(t.Context(), io, opts)
	if err != nil {
		t.Fatal(err)
	}
	return p, rec
}

// keyOf returns the access key ID of cfg's credentials.
func keyOf(t *testing.T, cfg aws.Config) string {
	t.Helper()
	c, err := cfg.Credentials.Retrieve(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return c.AccessKeyID
}

// accountOf returns the account cfg's credentials are for, as STS answers.
func accountOf(t *testing.T, cfg aws.Config) string {
	t.Helper()
	out, err := sts.NewFromConfig(cfg).GetCallerIdentity(t.Context(), &sts.GetCallerIdentityInput{})
	if err != nil {
		t.Fatal(err)
	}
	return aws.ToString(out.Account)
}

func forEnvironment(t *testing.T, p *Provider, env cloudassembly.Environment, role *Role) (aws.Config, bool) {
	t.Helper()
	cfg, assumed, err := p.ForEnvironment(t.Context(), env, ForReading, role)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, assumed
}

func wantAuthError(t *testing.T, err error, code, substring string) {
	t.Helper()
	e, ok := errors.AsType[*cdkerr.Error](err)
	if !ok || e.Kind != cdkerr.KindAuthentication || e.Code != code || !strings.Contains(e.Error(), substring) {
		t.Errorf("error = %v, want an authentication error %s containing %q", err, code, substring)
	}
}

// warnings returns the texts of the warnings rec received.
func warnings(rec *toolkittest.Recorder) []string {
	var out []string
	for _, m := range rec.Messages() {
		if m.Level == iohost.LevelWarn {
			out = append(out, m.Text)
		}
	}
	return out
}

func TestDefaultCredentials(t *testing.T) {
	f := stsFake(t, "[default]\nregion = eu-bla-5\n", "[default]\naws_access_key_id = access\naws_secret_access_key = secret\n")
	f.RegisterUser("11111", "access", "aws-here")
	p, _ := newProvider(t, Options{})

	if p.DefaultRegion() != "eu-bla-5" {
		t.Errorf("DefaultRegion() = %q, want eu-bla-5", p.DefaultRegion())
	}
	if a, ok, err := p.DefaultAccount(t.Context()); err != nil || !ok || a != (Account{ID: "11111", Partition: "aws-here"}) {
		t.Errorf("DefaultAccount() = %+v, %v, %v", a, ok, err)
	}
	// A different region.
	cfg, assumed := forEnvironment(t, p, cloudassembly.MakeEnvironment("11111", "rgn"), nil)
	if keyOf(t, cfg) != "access" || cfg.Region != "rgn" || assumed {
		t.Errorf("config has key %q, region %q, assumed %v", keyOf(t, cfg), cfg.Region, assumed)
	}
}

func TestNoCredentials(t *testing.T) {
	stsFake(t, "", "")
	p, _ := newProvider(t, Options{})
	_, _, err := p.ForEnvironment(t.Context(), cloudassembly.MakeEnvironment("11111", "rgn"), ForReading, nil)
	wantAuthError(t, err, "NoCredentials", "Need to perform AWS calls for account 11111, but no credentials have been configured")
}

func TestNoPartitionWhenTokenExpired(t *testing.T) {
	expired := aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{}, &smithy.GenericAPIError{Code: "ExpiredToken", Message: "Expired Token"}
	})
	p, rec := newProvider(t, Options{Config: &aws.Config{Region: "rgn", Credentials: expired}})
	if part, ok, err := p.BaseCredentialsPartition(t.Context(), cloudassembly.MakeEnvironment("11111", "rgn"), ForReading); err != nil || ok {
		t.Errorf("BaseCredentialsPartition() = %q, %v, %v, want none", part, ok, err)
	}
	if w := warnings(rec); len(w) != 1 || !strings.Contains(w[0], "There are expired AWS credentials in your environment") {
		t.Errorf("warnings = %q", w)
	}
}

func TestWrongAccountCredentials(t *testing.T) {
	f := stsFake(t, "[profile boo]\naws_access_key_id = access\naws_secret_access_key = secret\nregion = us-east-123\n", "")
	f.RegisterUser("11111", "access", "")
	p, _ := newProvider(t, Options{Profile: "boo"})
	_, _, err := p.ForEnvironment(t.Context(), cloudassembly.MakeEnvironment("some_account_#", "us-east-123"), ForReading, nil)
	wantAuthError(t, err, "IncorrectDefaultCredentials", "Need to perform AWS calls for account some_account_#, but the current credentials are for 11111")
}

func TestAgnosticEnvironment(t *testing.T) {
	f := stsFake(t, "[default]\nregion = eu-bla-5\n", "[default]\naws_access_key_id = access\naws_secret_access_key = secret\n")
	f.RegisterUser("11111", "access", "")
	p, _ := newProvider(t, Options{})
	cfg, _ := forEnvironment(t, p, cloudassembly.MakeEnvironment(cloudassembly.UnknownAccount, cloudassembly.UnknownRegion), nil)
	if keyOf(t, cfg) != "access" || accountOf(t, cfg) != "11111" || cfg.Region != "eu-bla-5" {
		t.Errorf("config has key %q, account %q, region %q", keyOf(t, cfg), accountOf(t, cfg), cfg.Region)
	}
}

func TestProfileBeatsEnvironmentCredentials(t *testing.T) {
	f := stsFake(t, "", "[foo]\naws_access_key_id = access\naws_secret_access_key = secret\n")
	f.RegisterUser("11111", "access", "")
	t.Setenv("AWS_ACCESS_KEY_ID", "fromenv")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	p, _ := newProvider(t, Options{Profile: "foo"})
	if a, ok, _ := p.DefaultAccount(t.Context()); !ok || a.ID != "11111" {
		t.Errorf("DefaultAccount() = %+v, %v, want the profile's", a, ok)
	}
}

func TestProfileSpreadOverFiles(t *testing.T) {
	f := stsFake(t, "[default]\nregion = eu-bla-5\n[profile foo]\nregion = eu-west-1\n", "[foo]\naws_access_key_id = fooccess\naws_secret_access_key = secret\n")
	f.RegisterUser("22222", "fooccess", "")
	p, _ := newProvider(t, Options{Profile: "foo"})
	if p.DefaultRegion() != "eu-west-1" {
		t.Errorf("DefaultRegion() = %q, want eu-west-1", p.DefaultRegion())
	}
	if a, ok, _ := p.DefaultAccount(t.Context()); !ok || a != (Account{ID: "22222", Partition: "aws"}) {
		t.Errorf("DefaultAccount() = %+v, %v", a, ok)
	}
	if cfg, _ := forEnvironment(t, p, cloudassembly.MakeEnvironment("22222", "eu-west-1"), nil); keyOf(t, cfg) != "fooccess" {
		t.Errorf("key = %q, want fooccess", keyOf(t, cfg))
	}
}

func TestProfileOnlyInConfig(t *testing.T) {
	f := stsFake(t, "[default]\nregion = eu-bla-5\n[profile foo]\naws_access_key_id = fooccess\naws_secret_access_key = secret\n", "")
	f.RegisterUser("22222", "fooccess", "")
	p, _ := newProvider(t, Options{Profile: "foo"})
	// Upstream falls back to [default]'s region; the Go SDK doesn't, and D.1 uses it as it is.
	if p.DefaultRegion() != DefaultRegion {
		t.Errorf("DefaultRegion() = %q, want %s", p.DefaultRegion(), DefaultRegion)
	}
	if a, ok, _ := p.DefaultAccount(t.Context()); !ok || a.ID != "22222" {
		t.Errorf("DefaultAccount() = %+v, %v", a, ok)
	}
}

func TestAssumeRoleInConfig(t *testing.T) {
	f := stsFake(t, "[default]\nregion = eu-bla-5\n[profile assumer]\nregion = us-east-2\n[profile assumable]\nrole_arn = arn:aws:iam::66666:role/Assumable\nsource_profile = assumer\n", "[assumer]\naws_access_key_id = assumer\naws_secret_access_key = secret\n")
	f.RegisterUser("11111", "assumer", "")
	f.RegisterRole("66666", "arn:aws:iam::66666:role/Assumable", "11111")
	p, _ := newProvider(t, Options{Profile: "assumable"})
	if cfg, _ := forEnvironment(t, p, cloudassembly.MakeEnvironment("66666", "eu-bla-5"), nil); accountOf(t, cfg) != "66666" {
		t.Errorf("account = %q, want 66666", accountOf(t, cfg))
	}
}

func TestAssumeRoleWithoutDefaultProfile(t *testing.T) {
	f := stsFake(t, "[profile assumable]\nregion = eu-bla-5\n", "[assumer]\naws_access_key_id = assumer\naws_secret_access_key = secret\n[assumable]\nrole_arn = arn:aws:iam::12356789012:role/Assumable\nsource_profile = assumer\n")
	f.RegisterUser("22222", "assumer", "")
	f.RegisterRole("22222", "arn:aws:iam::12356789012:role/Assumable")
	p, _ := newProvider(t, Options{Profile: "assumable"})
	if a, ok, _ := p.DefaultAccount(t.Context()); !ok || a.ID != "22222" {
		t.Errorf("DefaultAccount() = %+v, %v", a, ok)
	}
}

func TestCredentialSourceEnvironment(t *testing.T) {
	f := stsFake(t, "[profile env]\nrole_arn = arn:aws:iam::22222:role/Assumable\ncredential_source = Environment\nregion = eu-bla-5\n", "")
	f.RegisterUser("11111", "fromenv", "")
	f.RegisterRole("22222", "arn:aws:iam::22222:role/Assumable", "11111")
	t.Setenv("AWS_ACCESS_KEY_ID", "fromenv")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	p, _ := newProvider(t, Options{Profile: "env"})
	if a, ok, _ := p.DefaultAccount(t.Context()); !ok || a.ID != "22222" {
		t.Errorf("DefaultAccount() = %+v, %v, want the role's account", a, ok)
	}
}

func TestCredentialSourceUnsupported(t *testing.T) {
	stsFake(t, "[profile bad]\nrole_arn = arn:aws:iam::22222:role/Assumable\ncredential_source = unsupported\n", "")
	// Upstream finds no default account; the Go SDK refuses the profile when it loads.
	io, _ := newHelper()
	if _, err := NewProvider(t.Context(), io, Options{Profile: "bad"}); !errors.Is(err, cdkerr.ErrAuthentication) {
		t.Errorf("error = %v, want an authentication error", err)
	}
}

func TestDefaultAccountWhenSTSFails(t *testing.T) {
	stsFake(t, "", "[default]\naws_access_key_id = unknown\naws_secret_access_key = secret\n")
	p, rec := newProvider(t, Options{})
	if a, ok, err := p.DefaultAccount(t.Context()); err != nil || ok {
		t.Errorf("DefaultAccount() = %+v, %v, %v, want none", a, ok, err)
	}
	if len(rec.Messages()) == 0 || !strings.Contains(rec.Messages()[len(rec.Messages())-1].Text, "Unable to determine the default AWS account (Error): Unrecognized access key used: unknown") {
		t.Errorf("messages = %+v", rec.Messages())
	}
}

func TestDefaultAccountExpiredToken(t *testing.T) {
	stsFake(t, "", "[default]\naws_access_key_id = <FAIL:ExpiredToken>\naws_secret_access_key = secret\n")
	p, rec := newProvider(t, Options{})
	if a, ok, err := p.DefaultAccount(t.Context()); err != nil || ok {
		t.Errorf("DefaultAccount() = %+v, %v, %v, want none", a, ok, err)
	}
	if w := warnings(rec); len(w) != 1 || w[0] != "There are expired AWS credentials in your environment. The CDK app will synth without current account information." {
		t.Errorf("warnings = %q", w)
	}
}

func TestDefaultAccountFailureNotCached(t *testing.T) {
	f := stsFake(t, "", "[default]\naws_access_key_id = later\naws_secret_access_key = secret\n")
	p, _ := newProvider(t, Options{})
	if _, ok, _ := p.DefaultAccount(t.Context()); ok {
		t.Fatal("found an account for an unknown key")
	}
	f.RegisterUser("11111", "later", "")
	if a, ok, _ := p.DefaultAccount(t.Context()); !ok || a.ID != "11111" {
		t.Errorf("DefaultAccount() after the key works = %+v, %v", a, ok)
	}
	p.DefaultAccount(t.Context())
	if n := len(f.CallsTo("GetCallerIdentity")); n != 2 {
		t.Errorf("GetCallerIdentity called %d times, want 2: the success is cached", n)
	}
}

func TestDefaultAccountShared(t *testing.T) {
	f := stsFake(t, "", "[default]\naws_access_key_id = access\naws_secret_access_key = secret\n")
	f.RegisterUser("11111", "access", "")
	p, _ := newProvider(t, Options{})
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if a, ok, _ := p.DefaultAccount(t.Context()); !ok || a.ID != "11111" {
				t.Errorf("DefaultAccount() = %+v, %v", a, ok)
			}
		})
	}
	wg.Wait()
	if n := len(f.CallsTo("GetCallerIdentity")); n != 1 {
		t.Errorf("GetCallerIdentity called %d times, want 1", n)
	}
}

func TestAccountCacheFile(t *testing.T) {
	f := stsFake(t, "", "[default]\naws_access_key_id = access\naws_secret_access_key = secret\n")
	f.RegisterUser("11111", "access", "aws-cn")
	file := t.TempDir() + "/cache/accounts_partitions.json"
	p, _ := newProvider(t, Options{AccountCacheFile: file})
	p.DefaultAccount(t.Context())

	// A new provider, as a new process would make, reads the file instead of calling STS.
	p, rec := newProvider(t, Options{AccountCacheFile: file})
	if a, ok, _ := p.DefaultAccount(t.Context()); !ok || a != (Account{ID: "11111", Partition: "aws-cn"}) {
		t.Errorf("DefaultAccount() = %+v, %v", a, ok)
	}
	if n := len(f.CallsTo("GetCallerIdentity")); n != 1 {
		t.Errorf("GetCallerIdentity called %d times, want 1", n)
	}
	if m := rec.Messages(); len(m) == 0 || m[len(m)-1].Text != "Retrieved account ID 11111 from disk cache" {
		t.Errorf("messages = %+v", m)
	}
}

func TestResolveEnvironmentUnresolvedAccount(t *testing.T) {
	stsFake(t, "", "")
	p, _ := newProvider(t, Options{})
	_, err := p.ResolveEnvironment(t.Context(), cloudassembly.MakeEnvironment(cloudassembly.UnknownAccount, "eu-west-1"))
	wantAuthError(t, err, "UnresolvedAccount", "Unable to resolve AWS account to use")
}

// assumeRoleFake is the setup of upstream's "when CDK AssumeRoles" tests: arn:aws:role is a role in account 88888 that account 11111 may assume, and the default credentials are for account.
func assumeRoleFake(t *testing.T, account string) *awsfake.Server {
	t.Helper()
	f := stsFake(t, "[default]\naws_access_key_id = foo\naws_secret_access_key = secret\nregion = eu-west-1\n", "")
	f.RegisterUser(account, "foo", "")
	f.RegisterRole("88888", "arn:aws:role", "11111")
	return f
}

// withUser makes the OS user name, which the session name holds, name, or unknown when name is empty.
func withUser(t *testing.T, name string) {
	t.Helper()
	old := currentUser
	t.Cleanup(func() { currentUser = old })
	currentUser = func() (*user.User, error) {
		if name == "" {
			return nil, errors.New("SystemError on Linux: uv_os_get_passwd returned ENOENT")
		}
		return &user.User{Username: name}, nil
	}
}

func TestAssumeRoleErrorIsUseful(t *testing.T) {
	assumeRoleFake(t, "00000")
	p, _ := newProvider(t, Options{})
	_, _, err := p.ForEnvironment(t.Context(), cloudassembly.MakeEnvironment("88888", "eu-west-1"), ForReading, &Role{ARN: "doesnotexist.role.arn"})
	wantAuthError(t, err, "AssumeRoleFailed", "(re)-bootstrap the environment")
	wantAuthError(t, err, "AssumeRoleFailed", "No such role: doesnotexist.role.arn")
	wantAuthError(t, err, "AssumeRoleFailed", "using current credentials (which are for account 00000)")
}

// The client that assumes roles keeps the SDK's three attempts, whatever the caller's retry settings, as upstream's does.
func TestAssumeRoleIgnoresRetrySettings(t *testing.T) {
	f := assumeRoleFake(t, "00000")
	f.OnError("AssumeRole", http.StatusInternalServerError, `<ErrorResponse><Error><Code>InternalFailure</Code><Message>try again</Message></Error></ErrorResponse>`)
	p, _ := newProvider(t, Options{Retry: Retry{MaxAttempts: 1}})
	_, _, err := p.ForEnvironment(t.Context(), cloudassembly.MakeEnvironment("88888", "eu-west-1"), ForReading, &Role{ARN: "arn:aws:role"})
	wantAuthError(t, err, "AssumeRoleFailed", "try again")
	if n := len(f.CallsTo("AssumeRole")); n != 3 {
		t.Errorf("AssumeRole was tried %d times, want 3", n)
	}
}

// A throttled AssumeRole call is named in its error, and not the call it gets credentials for; upstream's error says only "Rate exceeded".
func TestThrottledAssumeRoleNamesItself(t *testing.T) {
	f := assumeRoleFake(t, "00000")
	f.OnError("AssumeRole", http.StatusBadRequest, `<ErrorResponse><Error><Code>Throttling</Code><Message>Rate exceeded</Message></Error></ErrorResponse>`)
	f.RegisterUser("00000", "AKIDEXAMPLE", "")
	cfg := f.ConfigFor("eu-west-1")
	p, _ := newProvider(t, Options{Config: &cfg})
	synctest.Test(t, func(t *testing.T) {
		_, _, err := p.ForEnvironment(t.Context(), cloudassembly.MakeEnvironment("88888", "eu-west-1"), ForReading, &Role{ARN: "arn:aws:role"})
		apiErr, ok := errors.AsType[smithy.APIError](err)
		if !ok || !strings.HasPrefix(apiErr.ErrorMessage(), "Rate exceeded (STS.AssumeRole, 3 attempts, ") {
			t.Errorf("error = %v, want the throttled AssumeRole call named", err)
		}
	})
}

func TestSessionNameSanitized(t *testing.T) {
	f := assumeRoleFake(t, "11111")
	withUser(t, "skål")
	p, _ := newProvider(t, Options{})
	forEnvironment(t, p, cloudassembly.MakeEnvironment("88888", "eu-west-1"), &Role{ARN: "arn:aws:role"})
	if r := f.AssumedRoles(); len(r) != 1 || r[0].RoleSessionName != "aws-cdk-sk@l" {
		t.Errorf("assumed roles = %+v", r)
	}
}

func TestSessionNameFromEnvironment(t *testing.T) {
	f := assumeRoleFake(t, "11111")
	t.Setenv("CDK_ROLE_SESSION_NAME", "custom-session-name")
	p, _ := newProvider(t, Options{})
	forEnvironment(t, p, cloudassembly.MakeEnvironment("88888", "eu-west-1"), &Role{ARN: "arn:aws:role"})
	if r := f.AssumedRoles(); len(r) != 1 || r[0].RoleSessionName != "custom-session-name" {
		t.Errorf("assumed roles = %+v", r)
	}
}

func TestSessionTags(t *testing.T) {
	f := assumeRoleFake(t, "11111")
	withUser(t, "skål")
	p, _ := newProvider(t, Options{})
	forEnvironment(t, p, cloudassembly.MakeEnvironment("88888", "eu-west-1"), &Role{ARN: "arn:aws:role", ExternalID: "bruh", AdditionalOptions: []byte(`{"Tags": [{"Key": "Department", "Value": "Engineering"}], "TransitiveTagKeys": ["Ignored"]}`)})
	r := f.AssumedRoles()
	if len(r) != 1 || r[0].RoleARN != "arn:aws:role" || r[0].ExternalID != "bruh" || r[0].RoleSessionName != "aws-cdk-sk@l" || r[0].Tags["Department"] != "Engineering" || len(r[0].Tags) != 1 || strings.Join(r[0].TransitiveTagKeys, ",") != "Department" {
		t.Errorf("assumed roles = %+v", r)
	}
}

func TestSessionNameWithoutUser(t *testing.T) {
	f := assumeRoleFake(t, "11111")
	withUser(t, "")
	p, _ := newProvider(t, Options{})
	forEnvironment(t, p, cloudassembly.MakeEnvironment("88888", "eu-west-1"), &Role{ARN: "arn:aws:role"})
	if r := f.AssumedRoles(); len(r) != 1 || r[0].RoleSessionName != "aws-cdk-noname" {
		t.Errorf("assumed roles = %+v", r)
	}
}

func TestAdditionalOptions(t *testing.T) {
	f := assumeRoleFake(t, "11111")
	p, _ := newProvider(t, Options{})
	forEnvironment(t, p, cloudassembly.MakeEnvironment("88888", "eu-west-1"), &Role{ARN: "arn:aws:role", AdditionalOptions: []byte(`{"RoleSessionName": "mine", "SerialNumber": "arn:aws:iam::11111:mfa/me", "TokenCode": "123456", "DurationSeconds": 900}`)})
	if r := f.AssumedRoles(); len(r) != 1 || r[0].RoleSessionName != "mine" || r[0].SerialNumber != "arn:aws:iam::11111:mfa/me" || r[0].TokenCode != "123456" {
		t.Errorf("assumed roles = %+v", r)
	}
	if c := f.CallsTo("AssumeRole"); len(c) != 1 || c[0].Params.Get("DurationSeconds") != "900" {
		t.Errorf("calls = %+v", c)
	}

	_, _, err := p.ForEnvironment(t.Context(), cloudassembly.MakeEnvironment("88888", "eu-west-1"), ForReading, &Role{ARN: "arn:aws:role", AdditionalOptions: []byte(`{"Bogus": 1}`)})
	if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Kind != cdkerr.KindAssembly || !strings.Contains(e.Msg, "invalid assumeRoleAdditionalOptions") {
		t.Errorf("unknown option: error = %v", err)
	}
}

func TestAssumeRoleWithWrongAccountCredentials(t *testing.T) {
	assumeRoleFake(t, "11111")
	p, _ := newProvider(t, Options{})
	cfg, assumed := forEnvironment(t, p, cloudassembly.MakeEnvironment("88888", "eu-west-1"), &Role{ARN: "arn:aws:role"})
	if accountOf(t, cfg) != "88888" || !assumed {
		t.Errorf("account = %q, assumed %v, want 88888 through the role", accountOf(t, cfg), assumed)
	}
}

func TestAssumeRoleFallback(t *testing.T) {
	// The role may only be assumed from account 11111, and the default credentials are for 88888 itself.
	assumeRoleFake(t, "88888")
	p, rec := newProvider(t, Options{})
	cfg, assumed := forEnvironment(t, p, cloudassembly.MakeEnvironment("88888", "eu-west-1"), &Role{ARN: "arn:aws:role"})
	if accountOf(t, cfg) != "88888" || assumed {
		t.Errorf("account = %q, assumed %v, want 88888 with the base credentials", accountOf(t, cfg), assumed)
	}
	if w := warnings(rec); len(w) != 1 || w[0] != "current credentials could not be used to assume 'arn:aws:role', but are for the right account. Proceeding anyway." {
		t.Errorf("warnings = %q", w)
	}
}

func TestAssumeRoleExpiredToken(t *testing.T) {
	assumeRoleFake(t, "88888")
	p, _ := newProvider(t, Options{})
	_, _, err := p.ForEnvironment(t.Context(), cloudassembly.MakeEnvironment("88888", "eu-west-1"), ForReading, &Role{ARN: "<FAIL:ExpiredToken>"})
	wantAuthError(t, err, "AssumeRoleExpiredToken", "ExpiredToken")
}

func TestLookups(t *testing.T) {
	f := assumeRoleFake(t, "11111")
	p, _ := newProvider(t, Options{})
	l := p.Lookups()
	env, err := l.ResolveEnvironment(t.Context(), cloudassembly.MakeEnvironment(cloudassembly.UnknownAccount, cloudassembly.UnknownRegion))
	if err != nil || env != cloudassembly.MakeEnvironment("11111", "eu-west-1") {
		t.Errorf("ResolveEnvironment() = %+v, %v", env, err)
	}
	if part, err := l.Partition(t.Context(), env); err != nil || part != "aws" {
		t.Errorf("Partition() = %q, %v", part, err)
	}
	cfg, err := l.Config(t.Context(), cloudassembly.MakeEnvironment("88888", "eu-west-1"), contextprovider.LookupRole{Arn: "arn:aws:role"})
	if err != nil || accountOf(t, cfg) != "88888" {
		t.Errorf("Config() through the lookup role: %v", err)
	}
	if len(f.AssumedRoles()) != 1 {
		t.Errorf("assumed roles = %+v", f.AssumedRoles())
	}
}

func TestLookupsPartitionWithoutCredentials(t *testing.T) {
	stsFake(t, "", "")
	p, _ := newProvider(t, Options{})
	if part, err := p.Lookups().Partition(t.Context(), cloudassembly.MakeEnvironment("11111", "eu-west-1")); err != nil || part != "aws" {
		t.Errorf("Partition() = %q, %v, want the guess aws", part, err)
	}
}

func TestAppEnv(t *testing.T) {
	f := stsFake(t, "[default]\nregion = eu-west-3\n", "[default]\naws_access_key_id = access\naws_secret_access_key = secret\n")
	f.RegisterUser("11111", "access", "")
	p, rec := newProvider(t, Options{})
	env, err := p.AppEnv(t.Context())
	if err != nil || len(env) != 2 || env["CDK_DEFAULT_REGION"] != "eu-west-3" || env["CDK_DEFAULT_ACCOUNT"] != "11111" {
		t.Errorf("AppEnv() = %v, %v", env, err)
	}
	if m := rec.WithCode("CDK_ASSEMBLY_I0010"); len(m) != 2 || m[1].Text != `Setting "CDK_DEFAULT_ACCOUNT" environment variable to 11111` {
		t.Errorf("messages = %+v", m)
	}

	// Without an account, only the region.
	stsFake(t, "", "")
	p, _ = newProvider(t, Options{})
	if env, err := p.AppEnv(t.Context()); err != nil || len(env) != 1 || env["CDK_DEFAULT_REGION"] != DefaultRegion {
		t.Errorf("AppEnv() without credentials = %v, %v", env, err)
	}
}
