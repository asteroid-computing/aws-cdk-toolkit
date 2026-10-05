package assets

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/aws/smithy-go"
	"golang.org/x/sync/singleflight"
)

// Publisher builds and publishes the assets of one action: upstream's AssetPublishing, its file handler, and toolkit-lib's PublishingAws and cachedPublisher.
// One Publisher serves every stack and manifest of the action (H.2-D1).
// It is safe for concurrent use; the work graph's workers share it.
type Publisher struct {
	io     *iohelper.Helper
	access *awsauth.Access

	accounts    cache[string]
	ownerships  cache[ownership]
	encryptions cache[bucketEncryption]

	mu       sync.Mutex
	progress map[progressKey]*manifestProgress
}

// New returns a publisher that sends its messages with io and reaches each destination through access.
func New(io *iohelper.Helper, access *awsauth.Access) *Publisher {
	return &Publisher{io: io, access: access, progress: map[progressKey]*manifestProgress{}}
}

// Entry is an asset entry with what building and publishing it needs.
type Entry struct {
	// Dir is the directory of the asset's manifest, which its source's path is relative to.
	Dir string

	// Asset is the asset and one of its destinations: a *cloudassembly.FileAssetEntry; container images arrive with H.3.
	Asset cloudassembly.AssetEntry

	// Env is the environment of the stack whose asset it is, resolved, which the destination's placeholders are resolved with and whose account and region it is published to unless it names its own region.
	Env cloudassembly.Environment

	// StackName starts each message, as "<stack name>: "; empty for none.
	StackName string

	// Manifest identifies the asset manifest the entry is in, such as the manifest's file, and ManifestEntries is how many entries it has.
	// Upstream keeps a publisher per manifest and environment, which counts the progress percentage over that manifest's entries and starts every message with the stack name of its first caller; these two fields let one Publisher do the same (H.2-D8).
	Manifest        string
	ManifestEntries int
}

// PublishOptions are the options for [Publisher.Publish].
type PublishOptions struct {
	// AllowCrossAccount allows publishing to a bucket another account owns: [AllowCrossAccount]'s answer for the stack's environment.
	// Its zero value forbids it, where upstream's default allows it; the toolkit always passes upstream's answer.
	AllowCrossAccount bool

	// Force uploads the asset even when the destination has it already.
	Force bool
}

// Build builds e's asset, sending a start message and then a success or failure message, as upstream's buildEntry does.
// Building a file asset does nothing: packaging happens when it is published, as upstream's does.
//
// A failure is a [cdkerr.KindToolkit] error with Code "AssetBuildFailed", which wraps this entry's error only, where upstream's carries every failure the manifest's publisher has had (Epic H's EH-5).
func (p *Publisher) Build(ctx context.Context, e Entry) error {
	label := e.Asset.Label(false)
	if err := p.event(ctx, e, iohost.AssetEventStart, "Building "+label); err != nil {
		return err
	}
	var err error
	switch e.Asset.(type) {
	case *cloudassembly.FileAssetEntry:
	default:
		err = unsupported(e.Asset)
	}
	p.complete(e)
	if err != nil {
		if nerr := p.event(ctx, e, iohost.AssetEventFail, errorText(err)); nerr != nil {
			return nerr
		}
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "AssetBuildFailed", Msg: "Failed to build asset " + label, Err: err}
	}
	return p.event(ctx, e, iohost.AssetEventSuccess, "Built "+label)
}

// Publish publishes e's asset to its destination, sending a start message and then a success or failure message, as upstream's publishEntry does.
//
// A failure is a [cdkerr.KindToolkit] error with Code "AssetPublishFailed", which wraps this entry's error only (Epic H's EH-5).
func (p *Publisher) Publish(ctx context.Context, e Entry, opts PublishOptions) error {
	label := e.Asset.Label(true)
	if err := p.event(ctx, e, iohost.AssetEventStart, "Publishing "+label); err != nil {
		return err
	}
	var err error
	switch a := e.Asset.(type) {
	case *cloudassembly.FileAssetEntry:
		err = p.publishFile(ctx, e, a, opts)
	default:
		err = unsupported(e.Asset)
	}
	if notify, ok := errors.AsType[notifyError](err); ok {
		return notify.err
	}
	p.complete(e)
	if err != nil {
		if nerr := p.event(ctx, e, iohost.AssetEventFail, errorText(err)); nerr != nil {
			return nerr
		}
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "AssetPublishFailed", Msg: "Failed to publish asset " + label, Err: err}
	}
	return p.event(ctx, e, iohost.AssetEventSuccess, "Published "+label)
}

// IsPublished reports whether e's destination has its asset already, as upstream's isEntryPublished does; the work graph's pruning calls it before a run (I.2).
// allowCrossAccount is [AllowCrossAccount]'s answer for the stack's environment.
//
// A failure to check counts as not published, after a debug message, as upstream's does; only a failure to resolve the destination's placeholders, or to send a message, is returned.
func (p *Publisher) IsPublished(ctx context.Context, e Entry, allowCrossAccount bool) (bool, error) {
	switch a := e.Asset.(type) {
	case *cloudassembly.FileAssetEntry:
		ok, err := p.fileIsPublished(ctx, e, a, allowCrossAccount)
		if notify, isNotify := errors.AsType[notifyError](err); isNotify {
			return false, notify.err
		}
		return ok, err
	}
	return false, unsupported(e.Asset)
}

func unsupported(a cloudassembly.AssetEntry) error {
	return &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("Publishing asset %s isn't supported yet: only file assets can be published", a.Label(true))}
}

// notifyError is a host's failure to take a message, which fails the action rather than the asset.
type notifyError struct{ err error }

func (e notifyError) Error() string { return e.err.Error() }
func (e notifyError) Unwrap() error { return e.err }

// errorText returns err's text as upstream's messages carry an error's message: an AWS error's message without the SDK's operation and request details, and Go's text otherwise.
func errorText(err error) string {
	if e, ok := errors.AsType[smithy.APIError](err); ok {
		if e.ErrorMessage() != "" {
			return e.ErrorMessage()
		}
		return e.ErrorCode()
	}
	return err.Error()
}

// progressKey identifies what upstream keeps a publisher for: a manifest, in an environment.
type progressKey struct {
	manifest, account, region string
}

// manifestProgress is what upstream's publisher for one manifest and environment counts.
type manifestProgress struct {
	prefix    string // the stack name of the first entry seen, and ": ", or nothing
	completed int    // the builds and publishes finished, successfully or not
}

// progressFor returns the progress kept for e's manifest and environment, starting it with e's stack name if it is the first.
func (p *Publisher) progressFor(e Entry) *manifestProgress {
	key := progressKey{e.Manifest, e.Env.Account, e.Env.Region}
	pr, ok := p.progress[key]
	if !ok {
		pr = &manifestProgress{}
		if e.StackName != "" {
			pr.prefix = e.StackName + ": "
		}
		p.progress[key] = pr
	}
	return pr
}

// complete counts a build or publish of e as finished.
func (p *Publisher) complete(e Entry) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.progressFor(e).completed++
}

// event sends a message about e: upstream's progressEvent, as toolkit-lib's listener turns it into a message.
// Upstream's shell_stdout, shell_stderr and shell_close events are dropped by that listener; here a command's output lines are sent (Epic H's EH-2), and its close is never sent.
func (p *Publisher) event(ctx context.Context, e Entry, t iohost.AssetEventType, text string) error {
	code := iohost.AssetsI5271
	switch t {
	case iohost.AssetEventStart:
		code = iohost.AssetsI5270
	case iohost.AssetEventSuccess:
		code = iohost.AssetsI5275
	case iohost.AssetEventFail:
		code = iohost.AssetsE5279
	}
	p.mu.Lock()
	payload := publishEvent(p.progressFor(e), e, t, text)
	p.mu.Unlock()
	return p.io.Notify(ctx, code.Msg(payload.Message, payload))
}

// publishEvent returns the payload of an event about e, as upstream's ParallelSafeAssetProgress makes it.
//
// H.2-D8: mirrors upstream pending review: the percentage is upstream's, builds and publishes finished over the manifest's entries, which passes 100 when both are counted; the stack name is that of the manifest's first entry seen; and the asset is never set.
// The recommendation reports each entry's own progress instead, 0 until it finishes and 100 after, names each call's own stack, and sets the asset.
func publishEvent(pr *manifestProgress, e Entry, t iohost.AssetEventType, text string) iohost.PublishAssetEvent {
	percent := 100
	if e.ManifestEntries > 0 {
		percent = int(math.Floor(float64(pr.completed) / float64(e.ManifestEntries) * 100))
	}
	msg := pr.prefix + string(t) + ": " + text
	return iohost.PublishAssetEvent{Type: t, Message: msg, ProgressPercentage: percent}
}

// cache is a concurrency-safe cache of values by key, whose concurrent lookups of one key share the work; a failed lookup is not cached.
type cache[V any] struct {
	mu    sync.Mutex
	m     map[string]V
	group singleflight.Group
}

func (c *cache[V]) get(key string, lookup func() (V, error)) (V, error) {
	c.mu.Lock()
	v, ok := c.m[key]
	c.mu.Unlock()
	if ok {
		return v, nil
	}
	out, err, _ := c.group.Do(key, func() (any, error) {
		v, err := lookup()
		if err != nil {
			return v, err
		}
		c.mu.Lock()
		if c.m == nil {
			c.m = map[string]V{}
		}
		c.m[key] = v
		c.mu.Unlock()
		return v, nil
	})
	if err != nil {
		var zero V
		return zero, err
	}
	return out.(V), nil
}
