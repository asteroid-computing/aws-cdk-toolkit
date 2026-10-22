// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package awsauth

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// testPlugin is upstream's test plugin: available, with credentials for one account.
type testPlugin struct {
	name       string
	account    string // the account it has credentials for
	key        string // the access key it gives
	available  error  // returned by Available, which then reports false
	canProvide error  // returned by CanProvide, which then reports false
	fail       error  // returned by Credentials

	mu      sync.Mutex
	queried int // calls to Credentials
	modes   []Mode
	delay   time.Duration
}

func (p *testPlugin) Name() string { return p.name }

func (p *testPlugin) Available(context.Context) (bool, error) { return p.available == nil, p.available }

func (p *testPlugin) CanProvide(_ context.Context, account string) (bool, error) {
	if p.canProvide != nil {
		return false, p.canProvide
	}
	return account == p.account, nil
}

func (p *testPlugin) Credentials(_ context.Context, _ string, mode Mode) (aws.CredentialsProvider, error) {
	time.Sleep(p.delay)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queried++
	p.modes = append(p.modes, mode)
	if p.fail != nil {
		return nil, p.fail
	}
	return credentials.NewStaticCredentialsProvider(p.key, "plugin_secret", "plugin_token"), nil
}

func newPlugin() *testPlugin {
	return &testPlugin{name: "test plugin", account: "99999", key: "plugin_key"}
}

// pluginFake starts the fake with default credentials for 11111 and the plugin's key known as 99999's.
func pluginFake(t *testing.T) {
	t.Helper()
	f := stsFake(t, "[default]\nregion = eu-bla-5\n", "[default]\naws_access_key_id = access\naws_secret_access_key = secret\n")
	f.RegisterUser("11111", "access", "")
	f.RegisterUser("99999", "plugin_key", "aws-plugin")
	f.RegisterRole("99999", "arn:aws:iam::99999:role/Assumable")
}

func debugs(rec interface{ Messages() []iohost.Message }) []string {
	var out []string
	for _, m := range rec.Messages() {
		if m.Level == iohost.LevelDebug {
			out = append(out, m.Text)
		}
	}
	return out
}

// The tests of upstream's sdk-provider.test.ts "Plugins" block, and its "throws if no credentials could be found".

func TestPluginsNotUsedForDefaultAccount(t *testing.T) {
	pluginFake(t)
	plugin := newPlugin()
	p, _ := newProvider(t, Options{CredentialPlugins: []CredentialPlugin{plugin}})
	forEnvironment(t, p, cloudassembly.MakeEnvironment("11111", "rgn"), nil)
	if plugin.queried != 0 {
		t.Errorf("plugin queried %d times, want none for the default credentials' account", plugin.queried)
	}
}

func TestPluginUsed(t *testing.T) {
	pluginFake(t)
	plugin := newPlugin()
	p, rec := newProvider(t, Options{CredentialPlugins: []CredentialPlugin{plugin}})
	cfg, assumed := forEnvironment(t, p, cloudassembly.MakeEnvironment("99999", "rgn"), nil)
	if keyOf(t, cfg) != "plugin_key" || cfg.Region != "rgn" || assumed || plugin.queried != 1 {
		t.Errorf("config has key %q, region %q, assumed %v, plugin queried %d times", keyOf(t, cfg), cfg.Region, assumed, plugin.queried)
	}
	if !slices.Contains(debugs(rec), "Using test plugin credentials for account 99999") {
		t.Errorf("debug messages = %q", debugs(rec))
	}
	if part, ok, err := p.BaseCredentialsPartition(t.Context(), cloudassembly.MakeEnvironment("99999", "rgn"), ForReading); err != nil || !ok || part != "aws-plugin" {
		t.Errorf("BaseCredentialsPartition() = %q, %v, %v, want the plugin credentials' partition", part, ok, err)
	}
}

func TestPluginAssumeRole(t *testing.T) {
	pluginFake(t)
	plugin := newPlugin()
	p, _ := newProvider(t, Options{CredentialPlugins: []CredentialPlugin{plugin}})
	cfg, assumed := forEnvironment(t, p, cloudassembly.MakeEnvironment("99999", "rgn"), &Role{ARN: "arn:aws:iam::99999:role/Assumable"})
	if !assumed || accountOf(t, cfg) != "99999" || plugin.queried != 1 {
		t.Errorf("assumed %v, account %q, plugin queried %d times", assumed, accountOf(t, cfg), plugin.queried)
	}
	if roles := testFake.AssumedRoles(); len(roles) != 1 || roles[0].RoleARN != "arn:aws:iam::99999:role/Assumable" || roles[0].RoleSessionName == "" {
		t.Errorf("AssumeRole calls = %+v", roles)
	}
}

func TestPluginAssumeRoleFallback(t *testing.T) {
	pluginFake(t)
	p, rec := newProvider(t, Options{CredentialPlugins: []CredentialPlugin{newPlugin()}})
	cfg, assumed := forEnvironment(t, p, cloudassembly.MakeEnvironment("99999", "rgn"), &Role{ARN: "arn:aws:iam::99999:role/DoesNotExist"})
	if assumed || accountOf(t, cfg) != "99999" {
		t.Errorf("assumed %v, account %q, want the plugin's credentials", assumed, accountOf(t, cfg))
	}
	if w := warnings(rec); len(w) != 1 || w[0] != "credentials returned by plugin 'test plugin' could not be used to assume 'arn:aws:iam::99999:role/DoesNotExist', but are for the right account. Proceeding anyway." {
		t.Errorf("warnings = %q", w)
	}
}

func TestPluginWithExpiredDefaultCredentials(t *testing.T) {
	stsFake(t, "[default]\nregion = eu-bla-5\n", "")
	testFake.RegisterUser("99999", "plugin_key", "")
	expired := aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{}, errors.New("ExpiredToken: expired")
	})
	plugin := newPlugin()
	p, _ := newProvider(t, Options{Config: &aws.Config{Region: "eu-bla-5", Credentials: expired, HTTPClient: testFake.HTTPClient()}, CredentialPlugins: []CredentialPlugin{plugin}})
	cfg, _ := forEnvironment(t, p, cloudassembly.MakeEnvironment("99999", "rgn"), nil)
	if keyOf(t, cfg) != "plugin_key" || plugin.queried != 1 {
		t.Errorf("key %q, plugin queried %d times, want the plugin asked despite the expired default credentials", keyOf(t, cfg), plugin.queried)
	}
}

func TestNoCredentialsNamesPlugins(t *testing.T) {
	stsFake(t, "", "")
	other := &testPlugin{name: "other", account: "22222"}
	p, _ := newProvider(t, Options{CredentialPlugins: []CredentialPlugin{newPlugin(), other}})
	_, _, err := p.ForEnvironment(t.Context(), cloudassembly.MakeEnvironment("11111", "rgn"), ForReading, nil)
	wantAuthError(t, err, "NoCredentials", "Need to perform AWS calls for account 11111, but no credentials have been configured, and none of these plugins found any: test plugin, other")
}

func TestWrongAccountNamesPlugins(t *testing.T) {
	pluginFake(t)
	p, _ := newProvider(t, Options{CredentialPlugins: []CredentialPlugin{newPlugin()}})
	_, _, err := p.ForEnvironment(t.Context(), cloudassembly.MakeEnvironment("33333", "rgn"), ForReading, nil)
	wantAuthError(t, err, "IncorrectDefaultCredentials", "Need to perform AWS calls for account 33333, but the current credentials are for 11111, and none of these plugins found any: test plugin")

	// Assuming a role with them names the plugins in its message.
	_, _, err = p.ForEnvironment(t.Context(), cloudassembly.MakeEnvironment("33333", "rgn"), ForReading, &Role{ARN: "arn:aws:iam::33333:role/Nope"})
	wantAuthError(t, err, "AssumeRoleFailed", "using current credentials (which are for account 11111, and none of the following plugins provided credentials: test plugin)")
}

func TestPluginOrderAndWarnings(t *testing.T) {
	pluginFake(t)
	broken := &testPlugin{name: "broken", account: "99999", key: "broken", available: errors.New("boom")}
	throwing := &testPlugin{name: "throwing", account: "99999", key: "throwing", canProvide: errors.New("bang")}
	elsewhere := &testPlugin{name: "elsewhere", account: "22222", key: "elsewhere"}
	plugin := newPlugin()
	second := &testPlugin{name: "second", account: "99999", key: "second"}
	p, rec := newProvider(t, Options{CredentialPlugins: []CredentialPlugin{broken, throwing, elsewhere, plugin, second}})
	cfg, _ := forEnvironment(t, p, cloudassembly.MakeEnvironment("99999", "rgn"), nil)
	if keyOf(t, cfg) != "plugin_key" || second.queried != 0 || broken.queried != 0 || throwing.queried != 0 {
		t.Errorf("key %q; queried: second %d, broken %d, throwing %d; want the first plugin that can", keyOf(t, cfg), second.queried, broken.queried, throwing.queried)
	}
	var w0100 []string
	for _, m := range rec.WithCode(iohost.ToolkitW0100.ID) {
		w0100 = append(w0100, m.Text)
	}
	if want := []string{"Uncaught exception in broken: boom", "Uncaught exception in throwing: bang"}; !slices.Equal(w0100, want) {
		t.Errorf("CDK_TOOLKIT_W0100 = %q, want %q", w0100, want)
	}
	if !slices.Contains(debugs(rec), "Credentials source broken is not available, ignoring it.") {
		t.Errorf("debug messages = %q", debugs(rec))
	}
}

func TestPluginCache(t *testing.T) {
	pluginFake(t)
	plugin := newPlugin()
	none := &testPlugin{name: "none", account: "22222"}
	p, _ := newProvider(t, Options{CredentialPlugins: []CredentialPlugin{plugin, none}})
	env := cloudassembly.MakeEnvironment("99999", "rgn")
	forEnvironment(t, p, env, nil)
	forEnvironment(t, p, cloudassembly.MakeEnvironment("99999", "other"), nil)
	if _, _, err := p.ForEnvironment(t.Context(), env, ForWriting, nil); err != nil {
		t.Fatal(err)
	}
	if plugin.queried != 2 || !slices.Equal(plugin.modes, []Mode{ForReading, ForWriting}) {
		t.Errorf("plugin queried %d times with modes %v, want once per mode", plugin.queried, plugin.modes)
	}
	// That no plugin can is kept too.
	for range 2 {
		p.ForEnvironment(t.Context(), cloudassembly.MakeEnvironment("33333", "rgn"), ForReading, nil)
	}
	if none.queried != 0 || len(p.pluginCache) != 3 || p.pluginCache[pluginKey{"33333", ForReading}] != nil {
		t.Errorf("cache = %v", p.pluginCache)
	}
}

func TestPluginFailure(t *testing.T) {
	pluginFake(t)
	plugin := newPlugin()
	plugin.fail = errors.New("no session")
	p, _ := newProvider(t, Options{CredentialPlugins: []CredentialPlugin{plugin}})
	env := cloudassembly.MakeEnvironment("99999", "rgn")
	if _, _, err := p.ForEnvironment(t.Context(), env, ForReading, nil); err == nil || err.Error() != "no session" {
		t.Errorf("ForEnvironment = %v, want the plugin's error", err)
	}
	// A failure isn't kept.
	plugin.fail = nil
	forEnvironment(t, p, env, nil)
	if plugin.queried != 2 {
		t.Errorf("plugin queried %d times, want again after the failure", plugin.queried)
	}
}

func TestPluginLookupShared(t *testing.T) {
	pluginFake(t)
	plugin := newPlugin()
	plugin.delay = time.Second
	// The provider, and its HTTP connections, are made outside the bubble, and the default account found, so that the lookups below make no calls.
	p, _ := newProvider(t, Options{CredentialPlugins: []CredentialPlugin{plugin}})
	p.DefaultAccount(t.Context())
	synctest.Test(t, func(t *testing.T) {
		var wg sync.WaitGroup
		for range 5 {
			wg.Go(func() {
				if _, err := p.pluginCredentialsFor(t.Context(), "99999", ForReading); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
	})
	if plugin.queried != 1 {
		t.Errorf("plugin queried %d times, want concurrent lookups to share one", plugin.queried)
	}
}

func TestPluginCredentialsCached(t *testing.T) {
	pluginFake(t)
	calls := 0
	plugin := &funcPlugin{creds: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		calls++
		return aws.Credentials{AccessKeyID: "plugin_key", SecretAccessKey: "s", CanExpire: true, Expires: time.Now().Add(time.Hour)}, nil
	})}
	p, _ := newProvider(t, Options{CredentialPlugins: []CredentialPlugin{plugin}})
	cfg, _ := forEnvironment(t, p, cloudassembly.MakeEnvironment("99999", "rgn"), nil)
	keyOf(t, cfg)
	keyOf(t, cfg)
	if calls > 1 {
		t.Errorf("the plugin's provider was asked %d times, want its credentials cached until they expire", calls)
	}
}

// A plugin that returns no provider fails, as upstream fails a value that isn't credentials.
func TestPluginNilProvider(t *testing.T) {
	pluginFake(t)
	p, _ := newProvider(t, Options{CredentialPlugins: []CredentialPlugin{&funcPlugin{}}})
	_, _, err := p.ForEnvironment(t.Context(), cloudassembly.MakeEnvironment("99999", "rgn"), ForReading, nil)
	wantAuthError(t, err, "InvalidPluginCredentials", "Plugin func plugin returned no credentials provider")
}

// funcPlugin gives a provider of its own for any account.
type funcPlugin struct{ creds aws.CredentialsProvider }

func (*funcPlugin) Name() string                                     { return "func plugin" }
func (*funcPlugin) Available(context.Context) (bool, error)          { return true, nil }
func (*funcPlugin) CanProvide(context.Context, string) (bool, error) { return true, nil }
func (f *funcPlugin) Credentials(context.Context, string, Mode) (aws.CredentialsProvider, error) {
	return f.creds, nil
}
