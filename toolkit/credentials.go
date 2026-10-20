// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
)

// Mode is what credentials are wanted for, which a [CredentialPlugin] is told: upstream's Mode.
type Mode int

const (
	// ForReading is for reading, such as looking up context or diffing.
	ForReading Mode = iota

	// ForWriting is for changing an account, such as deploying.
	ForWriting
)

// CredentialPlugin supplies credentials for accounts the default credentials aren't for: upstream's credential provider plugin, as a Go value rather than an npm module loaded by name (Epic D's D.5).
//
// For each account and mode, the toolkit uses the default credentials when they are for the account; otherwise it asks each plugin in [AWSOptions.CredentialPlugins], in order, and uses the first that is available and can provide credentials, keeping that answer, or that none could, for the toolkit's life.
// An error from Available or CanProvide is reported as CDK_TOOLKIT_W0100 and the plugin skipped; an error from Credentials, or a nil provider, fails the action.
// When no plugin can, the default credentials are used anyway, as for an account they aren't for, and the error that follows names the plugins.
//
// A user of an npm credential plugin can keep it by running it as a credential_process in their AWS profile, which the toolkit's default credential resolution honours.
type CredentialPlugin interface {
	// Name names the plugin in messages.
	Name() string

	// Available reports whether the plugin can be used at all, such as whether its own configuration is present.
	Available(ctx context.Context) (bool, error)

	// CanProvide reports whether the plugin has credentials for the account.
	CanProvide(ctx context.Context, account string) (bool, error)

	// Credentials returns the credentials for the account, for mode.
	// The toolkit caches them, and fetches them again shortly before they expire; static credentials are credentials.StaticCredentialsProvider.
	Credentials(ctx context.Context, account string, mode Mode) (aws.CredentialsProvider, error)
}

// pluginAdapter gives a [CredentialPlugin] to package awsauth.
type pluginAdapter struct{ CredentialPlugin }

func (a pluginAdapter) Credentials(ctx context.Context, account string, mode awsauth.Mode) (aws.CredentialsProvider, error) {
	m := ForReading
	if mode == awsauth.ForWriting {
		m = ForWriting
	}
	return a.CredentialPlugin.Credentials(ctx, account, m)
}

func adaptPlugins(plugins []CredentialPlugin) []awsauth.CredentialPlugin {
	var out []awsauth.CredentialPlugin
	for _, p := range plugins {
		out = append(out, pluginAdapter{p})
	}
	return out
}
