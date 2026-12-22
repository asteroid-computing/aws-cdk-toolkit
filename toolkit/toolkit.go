// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"fmt"
	"sync"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/contextprovider"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/validation"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/watch"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost/console"
	"github.com/aws/aws-sdk-go-v2/aws"
)

// Toolkit runs AWS CDK actions on the cloud assemblies [Source] values produce: upstream's Toolkit.
// Make one with [New].
//
// A Toolkit holds nothing that needs releasing, so it has no Close.
// It is safe for concurrent use.
type Toolkit struct {
	host             iohost.Host
	aws              AWSOptions
	failAt           validation.FailAt
	toolkitStackName string
	notices          *Notices // nil records nothing

	contextPlugins map[string]contextprovider.Provider

	mu       sync.Mutex
	provider *awsauth.Provider // the AWS access, once an action has needed it

	startWatcher func(root string, m *watch.Matcher) (fileWatcher, error) // nil starts a [watch.Watcher]; tests replace it
}

// Options are the options for [New].
// The zero value is upstream's default.
type Options struct {
	// Host receives the toolkit's messages and answers its requests; nil means [console.Default].
	// The toolkit never closes or reconfigures it.
	Host iohost.Host

	// NoEmojis removes emojis from the text of every message and request: upstream's emojis false.
	NoEmojis bool

	// NoColor removes ANSI escape sequences from the text of every message and request, such as those in a CDK app's output: upstream's color false.
	// It doesn't stop a host colouring its output by level; console.NonInteractive has its own Color setting for that.
	NoColor bool

	// AWS says how the toolkit reaches AWS.
	AWS AWSOptions

	// ToolkitStackName is the name of the bootstrap stack in each environment; empty means CDKToolkit, the CDK CLI's.
	ToolkitStackName string

	// AssemblyFailureAt is the least severe finding in a cloud assembly's validation report, or among its stacks' annotations, that fails an action: upstream's assemblyFailureAt.
	// The zero value means [SeverityError].
	AssemblyFailureAt MinimumSeverity

	// Notices, when set, records the bootstrap version of every environment whose version the toolkit checks, for notices about bootstrap versions: upstream's Notices.get() (M.7-D2).
	// An outdated environment is recorded before its check fails.
	// Deploy, rollback, orphan, publish assets, validate and diff record into it, the actions whose checks read a bootstrap version.
	Notices *Notices

	// ContextProviderPlugins answer the context lookups an app makes with provider "plugin", by the plugin name the query gives; see [ContextProviderPlugin].
	// The toolkit keeps a copy of the map for its life.
	ContextProviderPlugins map[string]ContextProviderPlugin
}

// MinimumSeverity is the least severe finding that fails an action: upstream's MinimumSeverity.
type MinimumSeverity string

// The minimum severities.
const (
	// SeverityError fails on a validation report that concludes in failure, such as one with an error annotation.
	SeverityError MinimumSeverity = "error"

	// SeverityWarning also fails on any violation of severity warning, as the CDK CLI's --strict does.
	SeverityWarning MinimumSeverity = "warn"

	// SeverityNone never fails, as the CDK CLI's --ignore-errors does.
	SeverityNone MinimumSeverity = "none"
)

// AWSOptions say how the toolkit reaches AWS: upstream's SdkConfig.
// The zero value resolves credentials and region as the AWS CLI and the CDK CLI do.
//
// The toolkit makes no AWS call until an action needs one, such as to give a CDK app its default account or to look up context.
type AWSOptions struct {
	// Profile is the shared config profile to use, which beats credentials in the environment; empty means the default resolution, which honours AWS_PROFILE.
	Profile string

	// Region overrides the resolved region.
	// When no region is configured anywhere, the toolkit uses us-east-1, as the CDK CLI does.
	Region string

	// Config, when set, is used instead of the default resolution: upstream's BaseCredentials.custom.
	// The toolkit's own client settings still apply to a copy of it: its retries, its user agent, and the logging of SDK calls to the host.
	Config *aws.Config

	// HTTPClient is the client every AWS call goes through, for proxies, CA bundles and timeouts; nil means the SDK's default, which honours HTTPS_PROXY, NO_PROXY and AWS_CA_BUNDLE.
	HTTPClient aws.HTTPClient

	// Retry are the retry settings for AWS calls: upstream's SdkConfig.retry.
	Retry RetryOptions

	// AccountCacheFile, when set, caches the default account by access key ID, in the CDK CLI's format, so a short-lived process saves an STS call.
	// The CDK CLI uses ~/.cdk/cache/accounts_partitions.json; the toolkit uses no file unless it is named here.
	AccountCacheFile string

	// CredentialPlugins supply credentials for accounts the default credentials aren't for, asked in order; see [CredentialPlugin].
	CredentialPlugins []CredentialPlugin
}

// RetryOptions are the retry settings for AWS calls: upstream's SdkRetrySettings.
// The waits between attempts can't be set.
// The toolkit doesn't read the settings of the environment and the shared config, such as AWS_MAX_ATTEMPTS and retry_mode, as upstream's library doesn't, though the CDK CLI does; a caller that wants them passes them here.
type RetryOptions struct {
	// MaxAttempts is the number of attempts a call gets, the first included, so that 1 disables retries; 0 means the toolkit's default for the service.
	MaxAttempts int

	// Mode is aws.RetryModeStandard or aws.RetryModeAdaptive, which also slows a client's calls down once some are throttled; empty means standard.
	Mode aws.RetryMode
}

// New returns a toolkit with the given options.
// It does no I/O.
//
// It fails with a [cdkerr.Error] of Kind [cdkerr.KindToolkit] when an option has an unknown value, with Code "InvalidRetryConfiguration" for one of AWS.Retry's, and with Code "InvalidContextProvider" when a context-provider plugin is nil.
func New(opts Options) (*Toolkit, error) {
	host := opts.Host
	if host == nil {
		host = console.Default()
	}
	failAt := validation.FailAtError
	switch opts.AssemblyFailureAt {
	case "", SeverityError:
	case SeverityWarning:
		failAt = validation.FailAtWarning
	case SeverityNone:
		failAt = validation.FailAtNone
	default:
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("unknown AssemblyFailureAt %q", opts.AssemblyFailureAt)}
	}
	if err := awsauth.Retry(opts.AWS.Retry).Validate(); err != nil {
		return nil, err
	}
	plugins, err := adaptContextPlugins(opts.ContextProviderPlugins)
	if err != nil {
		return nil, err
	}
	return &Toolkit{
		host:             textHost{host: host, noEmojis: opts.NoEmojis, noColor: opts.NoColor},
		aws:              opts.AWS,
		failAt:           failAt,
		toolkitStackName: opts.ToolkitStackName,
		notices:          opts.Notices,
		contextPlugins:   plugins,
	}, nil
}

// services returns what a source needs to produce an assembly for an action.
func (t *Toolkit) services(action iohost.Action) services {
	return t.servicesOn(t.host, action)
}

// servicesOn returns the services of [Toolkit.services], whose messages and requests go to host.
func (t *Toolkit) servicesOn(host iohost.Host, action iohost.Action) services {
	io := iohelper.New(host, action)
	aws := func(ctx context.Context) (*awsauth.Provider, error) {
		return t.awsProvider(ctx, io)
	}
	return services{
		io:        io,
		providers: contextprovider.Options{Providers: contextprovider.Builtin(), Plugins: t.contextPlugins, AWS: lazyLookups(aws)},
		aws:       aws,
	}
}

// awsProvider returns the toolkit's AWS access, building it on the first call, as upstream's sdkProvider does.
// A failure isn't kept, so the next call tries again.
// The access sends its messages through io, the helper of the action that first needed it, as upstream's does.
func (t *Toolkit) awsProvider(ctx context.Context, io *iohelper.Helper) (*awsauth.Provider, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.provider != nil {
		return t.provider, nil
	}
	p, err := awsauth.NewProvider(ctx, io, awsauth.Options{
		Profile:           t.aws.Profile,
		Region:            t.aws.Region,
		Config:            t.aws.Config,
		HTTPClient:        t.aws.HTTPClient,
		Retry:             awsauth.Retry(t.aws.Retry),
		AccountCacheFile:  t.aws.AccountCacheFile,
		CredentialPlugins: adaptPlugins(t.aws.CredentialPlugins),
	})
	if err != nil {
		return nil, err
	}
	t.provider = p
	return p, nil
}

// lazyLookups is the AWS access context providers get, which builds the toolkit's AWS access only when a lookup needs it.
type lazyLookups func(ctx context.Context) (*awsauth.Provider, error)

func (l lazyLookups) ResolveEnvironment(ctx context.Context, env cloudassembly.Environment) (cloudassembly.Environment, error) {
	p, err := l(ctx)
	if err != nil {
		return cloudassembly.Environment{}, err
	}
	return p.Lookups().ResolveEnvironment(ctx, env)
}

func (l lazyLookups) Partition(ctx context.Context, env cloudassembly.Environment) (string, error) {
	p, err := l(ctx)
	if err != nil {
		return "", err
	}
	return p.Lookups().Partition(ctx, env)
}

func (l lazyLookups) Config(ctx context.Context, env cloudassembly.Environment, role contextprovider.LookupRole) (aws.Config, error) {
	p, err := l(ctx)
	if err != nil {
		return aws.Config{}, err
	}
	return p.Lookups().Config(ctx, env, role)
}
