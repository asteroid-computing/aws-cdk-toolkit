package awsauth

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/aws/aws-sdk-go-v2/aws"
	"golang.org/x/sync/singleflight"
)

// Target is the access to a stack's environment that [Access] gives: upstream's TargetEnvironment.
type Target struct {
	// Config is the configuration for working in the environment.
	Config aws.Config

	// Environment is the stack's environment, resolved.
	Environment cloudassembly.Environment

	// AssumedRole reports whether the stack's role was assumed.
	AssumedRole bool

	// FallbackCredentials reports that the stack names a role, assuming it failed, and the base credentials, which are for the right account, are used instead.
	FallbackCredentials bool
}

// BootstrapVersions reads the version of an environment's bootstrap stack from the SSM parameter that holds it, with a target's configuration.
// The deployment epics implement it; [Access.ForLookup] needs it to check that a lookup role can do what the stack needs.
type BootstrapVersions interface {
	VersionFromSSMParameter(ctx context.Context, t Target, parameter string) (int, error)
}

// Access gives access to stacks' environments, through the roles their artifacts name: upstream's EnvironmentAccess.
// It caches the access to each environment, role and mode, and concurrent requests for the same one share the work (Epic D's ED-4).
type Access struct {
	p        *Provider
	io       *iohelper.Helper
	versions BootstrapVersions

	group singleflight.Group
	mu    sync.Mutex
	cache map[string]access
}

type access struct {
	cfg     aws.Config
	assumed bool
}

// NewAccess returns the access p gives, which reads bootstrap stack versions with versions.
func NewAccess(p *Provider, io *iohelper.Helper, versions BootstrapVersions) *Access {
	return &Access{p: p, io: io, versions: versions, cache: map[string]access{}}
}

// ResolveStackEnvironment returns s's environment, resolved.
func (a *Access) ResolveStackEnvironment(ctx context.Context, s *cloudassembly.Stack) (cloudassembly.Environment, error) {
	return a.p.ResolveEnvironment(ctx, s.Environment)
}

// ForStack returns the access for deploying s, or reading it when mode is [ForReading], through its deploy role: upstream's accessStackForStackOperations.
func (a *Access) ForStack(ctx context.Context, s *cloudassembly.Stack, mode Mode) (Target, error) {
	return a.prepare(ctx, s.Environment, mode, s.AssumeRoleARN, s.AssumeRoleExternalID, s.AssumeRoleAdditionalOptions)
}

// ForLookup returns the access for looking things up in s's environment, through its lookup role: upstream's accessStackForLookup.
//
// When the lookup role was assumed, the environment's bootstrap stack must be at least the version the role needs.
// When it was not, because assuming it failed but the base credentials are for the right account, a warning says so.
// It fails with a [cdkerr.Error] of Kind [cdkerr.KindToolkit] and Code "InsufficientBootstrapStackVersion" when the bootstrap stack is too old.
func (a *Access) ForLookup(ctx context.Context, s *cloudassembly.Stack) (Target, error) {
	role := s.LookupRole
	if role == nil {
		role = &cloudassembly.BootstrapRole{}
	}
	t, err := a.prepare(ctx, s.Environment, ForReading, role.ARN, role.AssumeRoleExternalID, role.AssumeRoleAdditionalOptions)
	if err != nil {
		return Target{}, err
	}
	if t.AssumedRole && role.BootstrapStackVersionSSMParameter != "" && role.RequiresBootstrapStackVersion > 0 {
		version, err := a.versions.VersionFromSSMParameter(ctx, t, role.BootstrapStackVersionSSMParameter)
		if err != nil {
			return Target{}, err
		}
		if version < role.RequiresBootstrapStackVersion {
			return Target{}, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "InsufficientBootstrapStackVersion", Msg: fmt.Sprintf("Bootstrap stack version '%d' is required, found version '%d'. To get rid of this error, please upgrade to bootstrap version >= %d", role.RequiresBootstrapStackVersion, version, role.RequiresBootstrapStackVersion)}
		}
	}
	if t.FallbackCredentials {
		arn, err := cloudassembly.ResolvePlaceholders(ctx, role.ARN, placeholders{p: a.p, env: t.Environment})
		if err != nil {
			return Target{}, err
		}
		if err := a.io.Warnf(ctx, "Lookup role %s was not assumed. Proceeding with default credentials.", arn); err != nil {
			return Target{}, err
		}
	}
	return t, nil
}

// prepare returns the access to env, resolved, through the role roleARN names, with its placeholders resolved: upstream's prepareSdk.
func (a *Access) prepare(ctx context.Context, env cloudassembly.Environment, mode Mode, roleARN, externalID string, additional map[string]any) (Target, error) {
	env, err := a.p.ResolveEnvironment(ctx, env)
	if err != nil {
		return Target{}, err
	}
	arn, err := cloudassembly.ResolvePlaceholders(ctx, roleARN, placeholders{p: a.p, env: env})
	if err != nil {
		return Target{}, err
	}
	var role *Role
	if arn != "" {
		role = &Role{ARN: arn, ExternalID: externalID}
		if additional != nil {
			if role.AdditionalOptions, err = json.Marshal(additional, json.Deterministic(true)); err != nil {
				return Target{}, err
			}
		}
	}
	acc, err := a.cached(ctx, env, mode, role)
	if err != nil {
		return Target{}, err
	}
	return Target{Config: acc.cfg, Environment: env, AssumedRole: acc.assumed, FallbackCredentials: !acc.assumed && arn != ""}, nil
}

// cached returns the access to env through role, from the cache or the provider; failures are not cached.
func (a *Access) cached(ctx context.Context, env cloudassembly.Environment, mode Mode, role *Role) (access, error) {
	key := []string{env.Account, env.Region, strconv.Itoa(int(mode)), "", ""}
	if role != nil {
		key[3], key[4] = role.ARN, role.ExternalID
		if role.AdditionalOptions != nil {
			key = append(key, string(role.AdditionalOptions))
		}
	}
	k := strings.Join(key, ":")
	a.mu.Lock()
	acc, ok := a.cache[k]
	a.mu.Unlock()
	if ok {
		return acc, nil
	}
	v, err, _ := a.group.Do(k, func() (any, error) {
		cfg, assumed, err := a.p.ForEnvironment(ctx, env, mode, role)
		if err != nil {
			return nil, err
		}
		acc := access{cfg: cfg, assumed: assumed}
		a.mu.Lock()
		a.cache[k] = acc
		a.mu.Unlock()
		return acc, nil
	})
	if err != nil {
		return access{}, err
	}
	return v.(access), nil
}

// placeholders resolves ${AWS::AccountId} and ${AWS::Region} from an environment, and ${AWS::Partition} from its base credentials, as upstream's replaceEnvPlaceholders does.
type placeholders struct {
	p   *Provider
	env cloudassembly.Environment
}

func (r placeholders) Region(context.Context) (string, error)    { return r.env.Region, nil }
func (r placeholders) AccountID(context.Context) (string, error) { return r.env.Account, nil }
func (r placeholders) Partition(ctx context.Context) (string, error) {
	return r.p.partition(ctx, r.env)
}
