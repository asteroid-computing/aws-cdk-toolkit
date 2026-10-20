// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit_test

import (
	"context"
	"os"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"

	"github.com/asteroid-computing/aws-cdk-toolkit/toolkit"
)

// vaultPlugin gives credentials for the accounts its environment names, as a credential plugin backed by a secrets store might.
type vaultPlugin struct {
	accounts map[string]string // access key IDs by account
}

func (vaultPlugin) Name() string { return "vault" }

func (vaultPlugin) Available(context.Context) (bool, error) {
	return os.Getenv("VAULT_ADDR") != "", nil
}

func (v vaultPlugin) CanProvide(_ context.Context, account string) (bool, error) {
	_, ok := v.accounts[account]
	return ok, nil
}

func (v vaultPlugin) Credentials(_ context.Context, account string, mode toolkit.Mode) (aws.CredentialsProvider, error) {
	// A real plugin would fetch short-lived credentials here, perhaps read-only ones for toolkit.ForReading.
	return credentials.NewStaticCredentialsProvider(v.accounts[account], "secret", ""), nil
}

// A credential plugin supplies credentials for accounts the default credentials aren't for.
// An npm credential plugin can instead be run as a credential_process in an AWS profile, which the toolkit's default resolution honours:
//
//	[profile deploy]
//	credential_process = /usr/local/bin/my-credential-helper --account 123456789012
func ExampleCredentialPlugin() {
	tk, err := toolkit.New(toolkit.Options{
		AWS: toolkit.AWSOptions{
			CredentialPlugins: []toolkit.CredentialPlugin{vaultPlugin{accounts: map[string]string{"123456789012": "AKIAEXAMPLE"}}},
		},
	})
	if err != nil {
		panic(err)
	}
	_ = tk
}
