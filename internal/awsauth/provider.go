// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package awsauth

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/user"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	ststypes "github.com/aws/aws-sdk-go-v2/service/sts/types"
	"github.com/aws/smithy-go"
	"golang.org/x/sync/singleflight"
)

// Mode is what credentials are wanted for, which credential plugins are told: upstream's Mode.
type Mode int

const (
	ForReading Mode = iota
	ForWriting
)

// Account is an AWS account, and the partition it is in, such as "aws" or "aws-cn".
type Account struct {
	ID        string `json:"accountId"`
	Partition string `json:"partition"`
}

// Role is a role to assume in an environment, as a stack artifact describes its deploy or lookup role.
type Role struct {
	ARN        string
	ExternalID string

	// AdditionalOptions are further STS AssumeRole parameters, as a JSON object with upstream's names, such as {"Tags": [{"Key": "k", "Value": "v"}]}.
	AdditionalOptions jsontext.Value
}

// Provider gives out AWS configurations for environments: upstream's SdkProvider.
//
// It picks base credentials for an environment's account: the default credentials, when they are for that account, or the default credentials anyway, noting they may be for another.
// Credential plugins come between the two: the first that is available and can provide credentials for the account gives them (Epic D's D.5).
// It then assumes the role the caller names, if any, and falls back to the base credentials when that fails but they are for the right account, with a warning, as upstream does for setups that predate bootstrap roles.
//
// It is safe for concurrent use; concurrent requests for the default account share one STS call.
type Provider struct {
	io    *iohelper.Helper
	base  aws.Config
	cache accountCache

	group       singleflight.Group
	mu          sync.Mutex
	account     *Account // the default account, once found
	plugins     []CredentialPlugin
	pluginCache map[pluginKey]*pluginCredentials // by account and mode, nil for none
}

// NewProvider returns a provider with the default credentials and region of [BaseConfig].
// When opts.AccountCacheFile is set, the default account is cached in that file by access key ID.
func NewProvider(ctx context.Context, io *iohelper.Helper, opts Options) (*Provider, error) {
	base, err := BaseConfig(ctx, io, opts)
	if err != nil {
		return nil, err
	}
	return &Provider{io: io, base: base, cache: accountCache{file: opts.AccountCacheFile}, plugins: opts.CredentialPlugins, pluginCache: map[pluginKey]*pluginCredentials{}}, nil
}

// DefaultRegion returns the region of the default configuration.
func (p *Provider) DefaultRegion() string {
	return p.base.Region
}

// DefaultAccount returns the account of the default credentials, found with STS, and false when there are none or they don't work.
//
// Expired credentials give a warning; any other failure gives a debug message.
// Unlike upstream, a failure is not remembered, so a long-lived toolkit picks up credentials the user refreshes (Epic D's ED-4).
func (p *Provider) DefaultAccount(ctx context.Context) (Account, bool, error) {
	p.mu.Lock()
	known := p.account
	p.mu.Unlock()
	if known != nil {
		return *known, true, nil
	}
	v, err, _ := p.group.Do("", func() (any, error) {
		a, err := p.currentAccount(ctx, p.base)
		if err != nil {
			return nil, err
		}
		p.mu.Lock()
		p.account = &a
		p.mu.Unlock()
		return a, nil
	})
	if err == nil {
		return v.(Account), true, nil
	}
	if errorCode(err) == "ExpiredToken" {
		return Account{}, false, p.io.Warnf(ctx, "There are expired AWS credentials in your environment. The CDK app will synth without current account information.")
	}
	return Account{}, false, p.io.Debugf(ctx, "Unable to determine the default AWS account (%s): %s", errorName(err), errorMessage(err))
}

// CurrentAccount returns the account cfg's credentials are for, such as a configuration [Access] gave out: upstream's SDK.currentAccount.
// It reads the account cache first, when there is one, and asks STS otherwise.
func (p *Provider) CurrentAccount(ctx context.Context, cfg aws.Config) (Account, error) {
	return p.currentAccount(ctx, cfg)
}

// currentAccount returns the account cfg's credentials are for, from the account cache or STS: upstream's SDK.currentAccount.
func (p *Provider) currentAccount(ctx context.Context, cfg aws.Config) (Account, error) {
	if cfg.Credentials == nil {
		return Account{}, &cdkerr.Error{Kind: cdkerr.KindAuthentication, Code: "NoCredentials", Msg: "no AWS credentials are configured"}
	}
	creds, err := cfg.Credentials.Retrieve(ctx)
	if err != nil {
		return Account{}, err
	}
	if a, ok := p.cache.get(creds.AccessKeyID); ok {
		return a, p.io.Debugf(ctx, "Retrieved account ID %s from disk cache", a.ID)
	}
	if err := p.io.Debugf(ctx, "Looking up default account ID from STS"); err != nil {
		return Account{}, err
	}
	out, err := sts.NewFromConfig(cfg, stsOptions).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return Account{}, err
	}
	if aws.ToString(out.Account) == "" {
		return Account{}, &cdkerr.Error{Kind: cdkerr.KindAuthentication, Code: "NoAccountId", Msg: "STS didn't return an account ID"}
	}
	a := Account{ID: *out.Account, Partition: arnPartition(aws.ToString(out.Arn))}
	if err := p.io.Debugf(ctx, "Default account ID: %s", a.ID); err != nil {
		return Account{}, err
	}
	p.cache.put(creds.AccessKeyID, a)
	return a, nil
}

// arnPartition returns the partition an ARN names, its second field.
func arnPartition(arn string) string {
	if parts := strings.SplitN(arn, ":", 3); len(parts) >= 2 {
		return parts[1]
	}
	return ""
}

// ResolveEnvironment replaces the unknown account or region of an environment-agnostic stack with the default account or region.
// It fails with a [cdkerr.Error] of Kind [cdkerr.KindAuthentication] and Code "UnresolvedAccount" when the account is unknown and there is no default account.
func (p *Provider) ResolveEnvironment(ctx context.Context, env cloudassembly.Environment) (cloudassembly.Environment, error) {
	region := env.Region
	if region == cloudassembly.UnknownRegion {
		region = p.base.Region
	}
	account := env.Account
	if account == cloudassembly.UnknownAccount {
		a, ok, err := p.DefaultAccount(ctx)
		if err != nil {
			return cloudassembly.Environment{}, err
		}
		if !ok {
			return cloudassembly.Environment{}, &cdkerr.Error{Kind: cdkerr.KindAuthentication, Code: "UnresolvedAccount", Msg: "Unable to resolve AWS account to use. It must be either configured when you define your CDK Stack, or through the environment"}
		}
		account = a.ID
	}
	return cloudassembly.MakeEnvironment(account, region), nil
}

// credentialSource is where base credentials came from.
type credentialSource int

const (
	sourceNone             credentialSource = iota
	sourceCorrectDefault                    // the default credentials, for the target account
	sourcePlugin                            // a credential plugin's
	sourceIncorrectDefault                  // the default credentials, for another account
)

type baseCredentials struct {
	source        credentialSource
	creds         aws.CredentialsProvider // nil for sourceNone
	account       string                  // the default credentials' account, for sourceIncorrectDefault
	plugin        string                  // the plugin's name, for sourcePlugin
	unusedPlugins []string                // the plugins that gave none, for sourceIncorrectDefault and sourceNone
}

// baseCredentials picks the credentials for account: the default credentials when they are for it, else a plugin's, else the default credentials anyway: upstream's obtainBaseCredentials.
func (p *Provider) baseCredentials(ctx context.Context, account string, mode Mode) (baseCredentials, error) {
	def, ok, err := p.DefaultAccount(ctx)
	if err != nil {
		return baseCredentials{}, err
	}
	if ok && def.ID == account {
		return baseCredentials{source: sourceCorrectDefault, creds: p.base.Credentials}, nil
	}
	plugin, err := p.pluginCredentialsFor(ctx, account, mode)
	if err != nil {
		return baseCredentials{}, err
	}
	if plugin != nil {
		return baseCredentials{source: sourcePlugin, creds: plugin.creds, plugin: plugin.name}, nil
	}
	if ok {
		return baseCredentials{source: sourceIncorrectDefault, creds: p.base.Credentials, account: def.ID, unusedPlugins: p.pluginNames()}, nil
	}
	return baseCredentials{source: sourceNone, unusedPlugins: p.pluginNames()}, nil
}

// describe returns where b came from, as upstream's fmtObtainedCredentials does.
func (b baseCredentials) describe() string {
	switch b.source {
	case sourcePlugin:
		return fmt.Sprintf("credentials returned by plugin '%s'", b.plugin)
	case sourceIncorrectDefault:
		msg := "current credentials (which are for account " + b.account
		if len(b.unusedPlugins) > 0 {
			msg += ", and none of the following plugins provided credentials: " + strings.Join(b.unusedPlugins, ", ")
		}
		return msg + ")"
	}
	return "current credentials"
}

// obtainError returns the error for needing account but having no credentials for it, as upstream's fmtObtainCredentialsError does.
func obtainError(code, account string, b baseCredentials) error {
	msg := "Need to perform AWS calls for account " + account
	if b.source == sourceIncorrectDefault {
		msg += ", but the current credentials are for " + b.account
	} else {
		msg += ", but no credentials have been configured"
	}
	if len(b.unusedPlugins) > 0 {
		msg += ", and none of these plugins found any: " + strings.Join(b.unusedPlugins, ", ")
	}
	return &cdkerr.Error{Kind: cdkerr.KindAuthentication, Code: code, Msg: msg}
}

// ForEnvironment returns the configuration for working in env, resolved, through role when it is not nil, and whether the role was assumed: upstream's forEnvironment.
//
// Without a role, the base credentials must be for env's account, and are checked with STS before they are used.
// When assuming the role fails, the base credentials are used instead if they are for env's account, with a warning, and the result reports that no role was assumed.
//
// It fails with a [cdkerr.Error] of Kind [cdkerr.KindAuthentication] and Code "NoCredentials", "IncorrectDefaultCredentials", "AssumeRoleFailed" or "AssumeRoleExpiredToken".
func (p *Provider) ForEnvironment(ctx context.Context, env cloudassembly.Environment, mode Mode, role *Role) (aws.Config, bool, error) {
	env, err := p.ResolveEnvironment(ctx, env)
	if err != nil {
		return aws.Config{}, false, err
	}
	base, err := p.baseCredentials(ctx, env.Account, mode)
	if err != nil {
		return aws.Config{}, false, err
	}
	if base.source == sourceNone {
		return aws.Config{}, false, obtainError("NoCredentials", env.Account, base)
	}
	cfg := p.configFor(base.creds, env.Region)

	if role == nil || role.ARN == "" {
		if base.source == sourceIncorrectDefault {
			return aws.Config{}, false, obtainError("IncorrectDefaultCredentials", env.Account, base)
		}
		// Expired credentials would otherwise surface only after long retries of the calls that follow.
		if _, err := sts.NewFromConfig(cfg, stsOptions).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{}); err != nil {
			return aws.Config{}, false, &cdkerr.Error{Kind: cdkerr.KindAuthentication, Msg: "validating the AWS credentials", Err: err}
		}
		return cfg, false, nil
	}

	assumed, err := p.assumeRole(ctx, cfg, base, *role)
	if err == nil {
		return assumed, true, nil
	}
	if errorCode(err) == "ExpiredToken" {
		return aws.Config{}, false, &cdkerr.Error{Kind: cdkerr.KindAuthentication, Code: "AssumeRoleExpiredToken", Msg: "Assuming role failed: ExpiredToken", Err: err}
	}
	failed, ok := errors.AsType[*cdkerr.Error](err)
	// The base credentials are used when they are for the right account, or a plugin gave them, as upstream does for setups that feed credentials sufficient by themselves.
	if !ok || failed.Code != "AssumeRoleFailed" || (base.source != sourceCorrectDefault && base.source != sourcePlugin) {
		return aws.Config{}, false, err
	}
	if err := p.io.Debugf(ctx, "%s", failed.Msg); err != nil {
		return aws.Config{}, false, err
	}
	if err := p.io.Warnf(ctx, "%s could not be used to assume '%s', but are for the right account. Proceeding anyway.", base.describe(), role.ARN); err != nil {
		return aws.Config{}, false, err
	}
	return cfg, false, nil
}

// configFor returns the base configuration with creds and region.
func (p *Provider) configFor(creds aws.CredentialsProvider, region string) aws.Config {
	cfg := p.base.Copy()
	cfg.Credentials = creds
	cfg.Region = region
	return cfg
}

// assumeRole returns the configuration for role, assumed with source's credentials, which base describes: upstream's withAssumedRole.
// The credentials are fetched once here, so that a failure shows now, and cached until 5 seconds before they expire.
func (p *Provider) assumeRole(ctx context.Context, source aws.Config, base baseCredentials, role Role) (aws.Config, error) {
	if err := p.io.Debugf(ctx, "Assuming role '%s'.", role.ARN); err != nil {
		return aws.Config{}, err
	}
	input, err := assumeRoleInput(role)
	if err != nil {
		return aws.Config{}, err
	}
	// Upstream's credential client gets the JavaScript SDK's default retries: three attempts and its retry quota, as here, and its own backoff, whose base is 100 ms, or 500 ms after throttling, where the Go SDK's default backoff, kept here, starts at 50 ms, or 1 s.
	// As in upstream, the caller's retry settings aren't for this client.
	client := sts.NewFromConfig(source, func(o *sts.Options) { o.Retryer, o.RetryMaxAttempts = retry.NewStandard(jsQuota), 0 })
	creds := aws.NewCredentialsCache(assumeRoleProvider{client: client, input: input}, func(o *aws.CredentialsCacheOptions) {
		o.ExpiryWindow = 5 * time.Second
	})
	if _, err := creds.Retrieve(ctx); err != nil {
		if errorCode(err) == "ExpiredToken" {
			return aws.Config{}, err
		}
		if err := p.io.Debugf(ctx, "Assuming role failed: %s", errorMessage(err)); err != nil {
			return aws.Config{}, err
		}
		msg := fmt.Sprintf("Could not assume role in target account using %s %s . Please make sure that this role exists in the account. If it doesn't exist, (re)-bootstrap the environment with the right '--trust', using the latest version of the CDK CLI.", base.describe(), errorMessage(err))
		return aws.Config{}, &cdkerr.Error{Kind: cdkerr.KindAuthentication, Code: "AssumeRoleFailed", Msg: msg, Err: err}
	}
	return p.configFor(creds, source.Region), nil
}

// additionalOptions are the AssumeRole parameters a role's AdditionalOptions may hold, by the names of upstream's AssumeRoleCommandInput, less RoleArn and ExternalId.
type additionalOptions struct {
	RoleSessionName   *string  `json:"RoleSessionName"`
	DurationSeconds   *int32   `json:"DurationSeconds"`
	Policy            *string  `json:"Policy"`
	PolicyArns        []policy `json:"PolicyArns"`
	Tags              []tag    `json:"Tags"`
	TransitiveTagKeys []string `json:"TransitiveTagKeys"`
	SerialNumber      *string  `json:"SerialNumber"`
	TokenCode         *string  `json:"TokenCode"`
	SourceIdentity    *string  `json:"SourceIdentity"`
	ProvidedContexts  []struct {
		ProviderArn      *string `json:"ProviderArn"`
		ContextAssertion *string `json:"ContextAssertion"`
	} `json:"ProvidedContexts"`
}

type policy struct {
	Arn *string `json:"arn"`
}

type tag struct {
	Key   *string `json:"Key"`
	Value *string `json:"Value"`
}

// assumeRoleInput returns the AssumeRole call for role, as upstream makes it: the session name, then the additional options over it, with TransitiveTagKeys always the keys of the Tags.
// An additional option this port doesn't know is an error, rather than silently dropped.
func assumeRoleInput(role Role) (sts.AssumeRoleInput, error) {
	in := sts.AssumeRoleInput{RoleArn: aws.String(role.ARN), RoleSessionName: aws.String(sessionName())}
	if role.ExternalID != "" {
		in.ExternalId = aws.String(role.ExternalID)
	}
	if len(role.AdditionalOptions) == 0 {
		return in, nil
	}
	var o additionalOptions
	if err := json.Unmarshal(role.AdditionalOptions, &o, json.RejectUnknownMembers(true)); err != nil {
		return sts.AssumeRoleInput{}, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: fmt.Sprintf("invalid assumeRoleAdditionalOptions for role %s", role.ARN), Err: err}
	}
	if o.RoleSessionName != nil {
		in.RoleSessionName = o.RoleSessionName
	}
	in.DurationSeconds = o.DurationSeconds
	in.Policy = o.Policy
	for _, p := range o.PolicyArns {
		in.PolicyArns = append(in.PolicyArns, ststypes.PolicyDescriptorType{Arn: p.Arn})
	}
	for _, t := range o.Tags {
		in.Tags = append(in.Tags, ststypes.Tag{Key: t.Key, Value: t.Value})
		in.TransitiveTagKeys = append(in.TransitiveTagKeys, aws.ToString(t.Key))
	}
	in.SerialNumber = o.SerialNumber
	in.TokenCode = o.TokenCode
	in.SourceIdentity = o.SourceIdentity
	for _, c := range o.ProvidedContexts {
		in.ProvidedContexts = append(in.ProvidedContexts, ststypes.ProvidedContext{ProviderArn: c.ProviderArn, ContextAssertion: c.ContextAssertion})
	}
	return in, nil
}

// assumeRoleProvider fetches credentials with an AssumeRole call.
// It is used rather than stscreds' provider, which can't send every parameter upstream's additional options allow, such as ProvidedContexts.
type assumeRoleProvider struct {
	client *sts.Client
	input  sts.AssumeRoleInput
}

func (a assumeRoleProvider) Retrieve(ctx context.Context) (aws.Credentials, error) {
	in := a.input
	out, err := a.client.AssumeRole(ctx, &in)
	if err != nil {
		return aws.Credentials{}, err
	}
	c := out.Credentials
	if c == nil {
		return aws.Credentials{}, errors.New("AssumeRole returned no credentials")
	}
	return aws.Credentials{
		AccessKeyID:     aws.ToString(c.AccessKeyId),
		SecretAccessKey: aws.ToString(c.SecretAccessKey),
		SessionToken:    aws.ToString(c.SessionToken),
		Source:          "AssumeRoleProvider",
		CanExpire:       c.Expiration != nil,
		Expires:         aws.ToTime(c.Expiration),
	}, nil
}

// currentUser is user.Current, which tests replace.
var currentUser = user.Current

var unsafeSessionChars = regexp.MustCompile(`[^\w+=,.@-]`)

// sessionName returns the role session name: CDK_ROLE_SESSION_NAME, or aws-cdk- and the user's name with the characters a session name can't hold replaced by @, or aws-cdk-noname when the user is unknown.
func sessionName() string {
	if s := os.Getenv("CDK_ROLE_SESSION_NAME"); s != "" {
		return s
	}
	name := "noname"
	if u, err := currentUser(); err == nil {
		name = unsafeSessionChars.ReplaceAllString(u.Username, "@")
	}
	return "aws-cdk-" + name
}

// BaseCredentialsPartition returns the partition of the base credentials for env, and false when there are none: upstream's baseCredentialsPartition.
func (p *Provider) BaseCredentialsPartition(ctx context.Context, env cloudassembly.Environment, mode Mode) (string, bool, error) {
	env, err := p.ResolveEnvironment(ctx, env)
	if err != nil {
		return "", false, err
	}
	base, err := p.baseCredentials(ctx, env.Account, mode)
	if err != nil || base.source == sourceNone {
		return "", false, err
	}
	if base.source == sourcePlugin {
		a, err := p.currentAccount(ctx, p.configFor(base.creds, env.Region))
		if err != nil {
			return "", false, err
		}
		return a.Partition, true, nil
	}
	a, ok, err := p.DefaultAccount(ctx)
	return a.Partition, ok, err
}

// partition returns the partition for env's placeholders: the base credentials', or "aws" when there are none, as upstream's replaceEnvPlaceholders guesses.
func (p *Provider) partition(ctx context.Context, env cloudassembly.Environment) (string, error) {
	part, ok, err := p.BaseCredentialsPartition(ctx, env, ForReading)
	if err != nil || !ok {
		return "aws", err
	}
	return part, nil
}

// errorCode returns the AWS error code of err, or "" when it isn't an AWS error.
func errorCode(err error) string {
	if e, ok := errors.AsType[smithy.APIError](err); ok {
		return e.ErrorCode()
	}
	return ""
}

// errorName returns the name upstream prints for err: its AWS error code, its toolkit error code, or "Error".
func errorName(err error) string {
	if c := errorCode(err); c != "" {
		return c
	}
	if e, ok := errors.AsType[*cdkerr.Error](err); ok && e.Code != "" {
		return e.Code
	}
	return "Error"
}

// errorMessage returns err's message as the JavaScript SDK's errors carry it: an AWS error's message without its code and request details, and Go's message otherwise.
func errorMessage(err error) string {
	if e, ok := errors.AsType[smithy.APIError](err); ok && e.ErrorMessage() != "" {
		return e.ErrorMessage()
	}
	return err.Error()
}
