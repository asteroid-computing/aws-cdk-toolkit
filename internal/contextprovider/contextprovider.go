// Package contextprovider looks up the context values a CDK app reports missing: the registry of context providers, and the dispatch that routes each missing value to one, a port of upstream's context-providers/index.ts.
//
// A provider that fails does not fail the synthesis: its error becomes the value, as {"$providerError": "...", "$dontSaveContext": true}, which the app reports, and which is never saved.
// A provider name nobody registered does fail it, because that is a setup mistake rather than a failed lookup.
package contextprovider

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// ProviderErrorKey holds the error message in the value a failed lookup leaves, as aws-cdk-lib's cx-api names it.
const ProviderErrorKey = "$providerError"

// Provider looks up one kind of context value: upstream's ContextProviderPlugin.
type Provider interface {
	// Value returns the value for q, which is encoded as JSON for the app.
	Value(ctx context.Context, q Query) (any, error)
}

// Query is one missing context value, as a provider receives it.
type Query struct {
	// Key is the context key the value goes under.
	Key string

	// Props is the provider's query, from the manifest, with ${AWS::Partition} and the like replaced in its lookupRoleArn.
	Props jsontext.Value

	// Environment is the account and region of the query, resolved, or "?" for each when the query names none.
	Environment cloudassembly.Environment

	// Messages sends the provider's messages to the host.
	Messages Messages
}

// Messages sends a provider's messages to the host, naming the provider: upstream's IContextProviderMessages.
type Messages struct {
	io       *iohelper.Helper
	provider string
}

// Info sends a message the user sees normally (CDK_ASSEMBLY_I0300); use it sparingly, such as before a lookup that takes long.
func (m Messages) Info(ctx context.Context, text string) error {
	return m.io.Notify(ctx, iohost.AssemblyI0300.Msg(text, iohost.ContextProviderMessageSource{Provider: m.provider}))
}

// Debug sends a message for debugging the provider (CDK_ASSEMBLY_I0301).
func (m Messages) Debug(ctx context.Context, text string) error {
	return m.io.Notify(ctx, iohost.AssemblyI0301.Msg(text, iohost.ContextProviderMessageSource{Provider: m.provider}))
}

// Registry maps provider names to the providers that look them up.
type Registry map[cloudassembly.ContextProvider]Provider

// AWS is what the dispatch needs from AWS access to prepare a query: Epic D's environment access implements it.
type AWS interface {
	// ResolveEnvironment fills in an environment's unknown account or region from the default credentials.
	ResolveEnvironment(ctx context.Context, env cloudassembly.Environment) (cloudassembly.Environment, error)

	// Partition returns the partition, such as "aws", of the credentials for env.
	Partition(ctx context.Context, env cloudassembly.Environment) (string, error)
}

// Update is one value the lookups found.
type Update struct {
	Key   string
	Value jsontext.Value
}

// Options are the options for [ProvideValues].
type Options struct {
	// Providers are the built-in providers, by name.
	Providers Registry

	// Plugins are the plugin providers, by the plugin name a query of provider "plugin" names.
	Plugins map[string]Provider

	// AWS resolves query environments and the placeholders in lookup role ARNs; when nil, they are passed on as they are.
	AWS AWS
}

// ProvideValues looks up a value for each missing entry, in order, and returns them in that order: upstream's provideContextValues.
// A lookup that fails gives a transient value holding its error.
// It fails with a [cdkerr.Error] of Kind [cdkerr.KindContextProvider] and Code "UnrecognizedProvider" or "UnrecognizedPlugin" when no provider has an entry's name.
func ProvideValues(ctx context.Context, io *iohelper.Helper, missing []cloudassembly.MissingContext, opts Options) ([]Update, error) {
	var updates []Update
	for _, m := range missing {
		name, p, err := provider(m, opts)
		if err != nil {
			return nil, err
		}
		v, err := lookup(ctx, io, m, name, p, opts.AWS)
		if err != nil {
			v = errorValue(err)
		}
		updates = append(updates, Update{Key: m.Key, Value: v})
		if err := io.Debugf(ctx, "Setting %q context to %s", m.Key, v); err != nil {
			return nil, err
		}
	}
	return updates, nil
}

// provider returns the name and provider for m.
func provider(m cloudassembly.MissingContext, opts Options) (string, Provider, error) {
	if m.Provider == cloudassembly.ContextProviderPlugin {
		var props struct {
			PluginName string `json:"pluginName"`
		}
		json.Unmarshal(m.Props, &props) // a missing name finds no plugin
		name := "plugin:" + props.PluginName
		p, ok := opts.Plugins[props.PluginName]
		if !ok {
			return "", nil, &cdkerr.Error{Kind: cdkerr.KindContextProvider, Code: "UnrecognizedPlugin", Msg: fmt.Sprintf("unrecognized plugin context provider name: %s", name)}
		}
		return name, p, nil
	}
	p, ok := opts.Providers[m.Provider]
	if !ok {
		return "", nil, &cdkerr.Error{Kind: cdkerr.KindContextProvider, Code: "UnrecognizedProvider", Msg: fmt.Sprintf("unrecognized context provider name: %s. You might need to update the toolkit to match the version of the construct library", m.Provider)}
	}
	return string(m.Provider), p, nil
}

// lookup prepares the query for m and asks p for its value.
func lookup(ctx context.Context, io *iohelper.Helper, m cloudassembly.MissingContext, name string, p Provider, aws AWS) (jsontext.Value, error) {
	var props map[string]jsontext.Value
	if err := json.Unmarshal(m.Props, &props); err != nil {
		return nil, fmt.Errorf("decoding the query: %w", err)
	}
	var account, region string
	json.Unmarshal(props["account"], &account)
	json.Unmarshal(props["region"], &region)

	env := cloudassembly.Environment{Name: "?", Account: "?", Region: "?"}
	if account != "" && region != "" {
		env = cloudassembly.MakeEnvironment(account, region)
		if aws != nil {
			var err error
			if env, err = aws.ResolveEnvironment(ctx, env); err != nil {
				return nil, err
			}
		}
	}
	var arn string
	if json.Unmarshal(props["lookupRoleArn"], &arn) == nil && arn != "" && aws != nil {
		resolved, err := cloudassembly.ResolvePlaceholders(ctx, arn, placeholders{aws: aws, env: env})
		if err != nil {
			return nil, err
		}
		b, _ := json.Marshal(resolved)
		props["lookupRoleArn"] = b
	}
	q, err := json.Marshal(props)
	if err != nil {
		return nil, err
	}

	v, err := p.Value(ctx, Query{Key: m.Key, Props: q, Environment: env, Messages: Messages{io: io, provider: name}})
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encoding the value: %w", err)
	}
	return b, nil
}

// placeholders resolves ${AWS::AccountId} and ${AWS::Region} from a query's environment, and ${AWS::Partition} from its credentials, as upstream's replaceEnvPlaceholders does.
type placeholders struct {
	aws AWS
	env cloudassembly.Environment
}

func (p placeholders) Region(context.Context) (string, error)    { return p.env.Region, nil }
func (p placeholders) AccountID(context.Context) (string, error) { return p.env.Account, nil }
func (p placeholders) Partition(ctx context.Context) (string, error) {
	return p.aws.Partition(ctx, p.env)
}

// errorValue returns the transient value a failed lookup leaves.
func errorValue(err error) jsontext.Value {
	b, _ := json.Marshal(struct {
		Error     string `json:"$providerError"`
		Transient bool   `json:"$dontSaveContext"`
	}{formatError(err), true})
	return b
}

// formatError returns err's message, with each cause of a toolkit error on a line of its own, as upstream's formatErrorMessage does.
func formatError(err error) string {
	if e, ok := err.(*cdkerr.Error); ok && e.Err != nil && e.Msg != "" {
		return e.Msg + "\n" + formatError(e.Err)
	}
	return err.Error()
}
