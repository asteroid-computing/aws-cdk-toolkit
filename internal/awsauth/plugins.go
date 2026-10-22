// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package awsauth

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// CredentialPlugin supplies credentials for accounts the default credentials aren't for: upstream's CredentialProviderSource (Epic D's D.5).
// The toolkit's own interface, toolkit.CredentialPlugin, is adapted to it.
type CredentialPlugin interface {
	// Name names the plugin in messages.
	Name() string

	// Available reports whether the plugin can be used at all.
	Available(ctx context.Context) (bool, error)

	// CanProvide reports whether the plugin has credentials for the account.
	CanProvide(ctx context.Context, account string) (bool, error)

	// Credentials returns the credentials for the account, for mode; they are cached until they expire.
	Credentials(ctx context.Context, account string, mode Mode) (aws.CredentialsProvider, error)
}

// pluginCredentials are the credentials a plugin gave for an account and mode.
type pluginCredentials struct {
	creds aws.CredentialsProvider
	name  string
}

// pluginKey is a plugin lookup's cache key.
type pluginKey struct {
	account string
	mode    Mode
}

// pluginCredentialsFor returns the credentials the first plugin that is available and can provide them gives for account and mode, or nil when none does: upstream's fetchCredentialsFor.
// The result, none included, is kept for the provider's life, as upstream's is; a failure isn't, and concurrent lookups of one key share one.
func (p *Provider) pluginCredentialsFor(ctx context.Context, account string, mode Mode) (*pluginCredentials, error) {
	if len(p.plugins) == 0 {
		return nil, nil
	}
	key := pluginKey{account, mode}
	p.mu.Lock()
	found, ok := p.pluginCache[key]
	p.mu.Unlock()
	if ok {
		return found, nil
	}
	v, err, _ := p.group.Do(fmt.Sprintf("plugin\x00%s\x00%d", account, mode), func() (any, error) {
		found, err := p.lookupPlugins(ctx, account, mode)
		if err != nil {
			return nil, err
		}
		p.mu.Lock()
		p.pluginCache[key] = found
		p.mu.Unlock()
		return found, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*pluginCredentials), nil
}

// lookupPlugins asks each plugin in turn, as upstream's lookupCredentials does: an error from Available or CanProvide is reported as CDK_TOOLKIT_W0100 and the plugin skipped.
func (p *Provider) lookupPlugins(ctx context.Context, account string, mode Mode) (*pluginCredentials, error) {
	for _, plugin := range p.plugins {
		available, err := plugin.Available(ctx)
		if err != nil {
			if err := p.io.Notify(ctx, iohost.ToolkitW0100.Msg(fmt.Sprintf("Uncaught exception in %s: %v", plugin.Name(), err), nil)); err != nil {
				return nil, err
			}
			available = false
		}
		if !available {
			if err := p.io.Debugf(ctx, "Credentials source %s is not available, ignoring it.", plugin.Name()); err != nil {
				return nil, err
			}
			continue
		}
		can, err := plugin.CanProvide(ctx, account)
		if err != nil {
			if err := p.io.Notify(ctx, iohost.ToolkitW0100.Msg(fmt.Sprintf("Uncaught exception in %s: %v", plugin.Name(), err), nil)); err != nil {
				return nil, err
			}
			can = false
		}
		if !can {
			continue
		}
		if err := p.io.Debugf(ctx, "Using %s credentials for account %s", plugin.Name(), account); err != nil {
			return nil, err
		}
		creds, err := plugin.Credentials(ctx, account, mode)
		if err != nil {
			return nil, err
		}
		if creds == nil {
			return nil, &cdkerr.Error{Kind: cdkerr.KindAuthentication, Code: "InvalidPluginCredentials", Msg: fmt.Sprintf("Plugin %s returned no credentials provider", plugin.Name())}
		}
		if _, ok := creds.(*aws.CredentialsCache); !ok {
			creds = aws.NewCredentialsCache(creds)
		}
		return &pluginCredentials{creds: creds, name: plugin.Name()}, nil
	}
	return nil, nil
}

// pluginNames returns the plugins' names, which messages list when none of them gave credentials.
func (p *Provider) pluginNames() []string {
	names := make([]string, len(p.plugins))
	for i, plugin := range p.plugins {
		names[i] = plugin.Name()
	}
	return names
}
