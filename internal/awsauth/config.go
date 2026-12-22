// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package awsauth gives the toolkit its AWS access: the base configuration and the settings of every client made from it; the [Provider], which gives out configurations for environments, assuming the roles stack artifacts name; and the [Access] to stacks' environments built on it.
//
// The base configuration is the Go SDK's own default resolution, config.LoadDefaultConfig, as it is (Epic D's revised D.1).
// It doesn't re-create the CDK CLI's extras: the AMAZON_* aliases, the EC2 check before using instance metadata, and the CLI's region fallbacks.
// Its one addition is the CLI's last resort: when no region is found, the region is us-east-1.
//
// Resolving credentials reads the process's environment and the shared AWS files, as the SDK does; ADR 0001 names this as one of the two places the library reads process globals.
// A caller who wants none of it passes its own aws.Config.
//
// Every base configuration, a caller's included, gets the toolkit's client settings, as upstream applies them over custom credentials too:
//   - retries as upstream's: 7 attempts with capped, equal-jitter exponential backoff from 300 ms, or from 1 s for CloudFormation through [CloudFormationOptions], with the caller's number of attempts and mode, [Options.Retry], when it gives them, and never those of the environment or the shared config;
//   - the user agent asteroid-computing-aws-cdk-toolkit/<version>, which callers add to per call with awsmiddleware.AddUserAgentKey, as upstream adds to it for deployments;
//   - a CDK_SDK_I0100 trace of each API call, without its input, and of the SDK's warnings;
//   - the name of the call, and how often it was tried, in the message of its throttling error, as upstream's say since toolkit-lib 1.48.0, the AssumeRole call that gets another's credentials included.
//
// Upstream's method tracing, which logs every SDK and provider method with a global indent, is not ported (Epic D's D.3-D4).
//
// When a profile's role needs MFA, its mfa_serial, the token is asked of the host with a CDK_SDK_I1100 request, as upstream asks it (D.4); an empty answer, which a host that doesn't answer requests gives, goes on to STS, which refuses it with its own message.
//
// S3 clients take [S3Options], which uses path-style addressing when CDK_S3_FORCE_PATH_STYLE is set, or when AWS_ENDPOINT_URL_S3, or else AWS_ENDPOINT_URL, names a loopback host, as upstream's forceS3PathStyle decides (H.2-D7).
//
// Role sessions are named from CDK_ROLE_SESSION_NAME or the OS user name, as upstream names them; these and the S3 variables are the other process globals the package reads.
package awsauth

import (
	"context"
	"fmt"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
)

// DefaultRegion is the region used when no other is configured, as the CDK CLI defaults.
const DefaultRegion = "us-east-1"

// Options are the options for [BaseConfig].
type Options struct {
	// Profile is the shared config profile to use, which beats credentials in the environment; empty means the SDK's default resolution, which honours AWS_PROFILE.
	Profile string

	// Region overrides the resolved region.
	Region string

	// Config, when set, is used instead of the default resolution: upstream's BaseCredentials.custom.
	// The toolkit's client settings still apply, replacing its Retryer, RetryMaxAttempts, RetryMode and Logger.
	Config *aws.Config

	// Retry are the retry settings; its zero value gives each client its own.
	Retry Retry

	// HTTPClient is the client every AWS call goes through, for proxies, CA bundles and timeouts; nil means the SDK's default, which honours HTTPS_PROXY, NO_PROXY and AWS_CA_BUNDLE.
	HTTPClient aws.HTTPClient

	// AccountCacheFile, when set, caches the default account by access key ID, in upstream's format, so a short-lived process saves an STS call; the CDK CLI uses ~/.cdk/cache/accounts_partitions.json.
	// The toolkit reaches into no home directory on its own (Epic D's D.2-D3).
	AccountCacheFile string

	// CredentialPlugins supply credentials for accounts the default credentials aren't for, asked in order (Epic D's D.5).
	CredentialPlugins []CredentialPlugin
}

// BaseConfig returns the base AWS configuration: opts.Config, or the SDK's default resolution with opts applied, with the region defaulting to [DefaultRegion] and the toolkit's client settings applied.
//
// It fails with a [cdkerr.Error] of Kind [cdkerr.KindAuthentication] when the shared configuration cannot be loaded, such as when the profile does not exist or AWS_CA_BUNDLE names no file.
func BaseConfig(ctx context.Context, io *iohelper.Helper, opts Options) (aws.Config, error) {
	var cfg aws.Config
	defaulted := false
	if opts.Config != nil {
		cfg = opts.Config.Copy()
		if cfg.Region == "" {
			cfg.Region, defaulted = DefaultRegion, true
		}
	} else {
		// The default region is a load option, rather than set afterwards, so that the clients the SDK makes while loading, such as the STS client of a profile that assumes a role, have it too.
		load := []func(*config.LoadOptions) error{config.WithDefaultRegion(DefaultRegion), config.WithAssumeRoleCredentialOptions(mfaTokens(ctx, io))}
		if opts.Profile != "" {
			load = append(load, config.WithSharedConfigProfile(opts.Profile))
		}
		if opts.Region != "" {
			load = append(load, config.WithRegion(opts.Region))
		}
		if opts.HTTPClient != nil {
			load = append(load, config.WithHTTPClient(opts.HTTPClient))
		}
		var err error
		if cfg, err = config.LoadDefaultConfig(ctx, load...); err != nil {
			return aws.Config{}, &cdkerr.Error{Kind: cdkerr.KindAuthentication, Msg: "loading the AWS configuration", Err: err}
		}
		defaulted = opts.Region == "" && !regionConfigured(cfg.ConfigSources)
	}
	if defaulted {
		profile := ""
		if opts.Profile != "" {
			profile = fmt.Sprintf(" (profile: %q)", opts.Profile)
		}
		if err := io.Debugf(ctx, "Unable to determine AWS region from environment or AWS configuration%s, defaulting to '%s'", profile, DefaultRegion); err != nil {
			return aws.Config{}, err
		}
	}
	configure(&cfg, io, opts.Retry)
	return cfg, nil
}

// mfaTokens returns the assume-role option that asks the host for an MFA token, upstream's tokenCodeFn.
// The SDK asks for a token without a context, when credentials are next needed, inside some other call; the request is sent under ctx without its cancellation, since BaseConfig's caller may have finished by then.
func mfaTokens(ctx context.Context, io *iohelper.Helper) func(*stscreds.AssumeRoleOptions) {
	ctx = context.WithoutCancel(ctx)
	return func(o *stscreds.AssumeRoleOptions) {
		// The SDK's own option function, which runs first, has set the profile's mfa_serial.
		device := aws.ToString(o.SerialNumber)
		o.TokenProvider = func() (string, error) {
			if err := io.Debugf(ctx, "Require MFA token from MFA device with ARN %s", device); err != nil {
				return "", err
			}
			answer, err := io.Request(ctx, iohost.SDKI1100.Req("MFA token for "+device, iohost.MFATokenRequest{DeviceARN: device}, ""))
			if err != nil {
				// Upstream's debug message, best effort, since the error that follows says the same.
				_ = io.Debugf(ctx, "Failed to get MFA token %v", err)
				return "", &cdkerr.Error{Kind: cdkerr.KindAuthentication, Code: "MfaTokenError", Msg: fmt.Sprintf("Error fetching MFA token: %v", err), Err: err}
			}
			if err := io.Debugf(ctx, "Successfully got MFA token from user"); err != nil {
				return "", err
			}
			return answer.(string), nil
		}
	}
}

// regionConfigured reports whether the environment or the shared files the SDK loaded set a region.
func regionConfigured(sources []any) bool {
	for _, s := range sources {
		switch c := s.(type) {
		case config.EnvConfig:
			if c.Region != "" {
				return true
			}
		case config.SharedConfig:
			if c.Region != "" {
				return true
			}
		}
	}
	return false
}
