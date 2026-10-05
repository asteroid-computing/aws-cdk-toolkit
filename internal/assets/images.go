package assets

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
)

// imageInit is what upstream's container image handler finds out about its entry's destination once: its initOnce.
type imageInit struct {
	client   *ecr.Client
	repoURI  string // the repository's URI, such as 111111111111.dkr.ecr.us-east-1.amazonaws.com/repo
	imageURI string // the image's, <repoURI>:<image tag>
	imageTag string
	exists   bool // the destination has the image already
}

// imageKey returns the key of what upstream's handler for e keeps: upstream keeps a handler per entry, in a publisher per manifest and environment.
func imageKey(e Entry) string {
	id := e.Asset.Identifier()
	return strings.Join([]string{e.Manifest, e.Env.Account, e.Env.Region, id.AssetID, id.DestinationID}, "\x00")
}

// initImage returns what a's destination is, found out once per handler, as upstream's initOnce does: the destination's placeholders resolved, an ECR client through its role and region, its repository's URI, and whether it has the image, with "Check" and "Found" messages.
// A failure is not remembered, as upstream's isn't.
func (p *Publisher) initImage(ctx context.Context, e Entry, a *cloudassembly.DockerImageAssetEntry) (imageInit, error) {
	return p.images.get(imageKey(e), func() (imageInit, error) {
		dest, err := a.Destination.Resolve(ctx, p.access.Placeholders(e.Env))
		if err != nil {
			return imageInit{}, err
		}
		t, err := p.access.ForDestination(ctx, e.Env, dest.AWSDestination)
		if err != nil {
			return imageInit{}, err
		}
		client := ecr.NewFromConfig(t.Config)
		repoURI, err := repositoryURI(ctx, client, dest.RepositoryName)
		if err != nil {
			return imageInit{}, err
		}
		if repoURI == "" {
			account, err := p.missingRepositoryAccount(ctx)
			if err != nil {
				return imageInit{}, err
			}
			return imageInit{}, textError(fmt.Sprintf("No ECR repository named '%s' in account %s. Is this account bootstrapped?", dest.RepositoryName, account))
		}
		init := imageInit{client: client, repoURI: repoURI, imageURI: repoURI + ":" + dest.ImageTag, imageTag: dest.ImageTag}
		if err := p.notify(ctx, e, iohost.AssetEventCheck, "Check "+init.imageURI); err != nil {
			return imageInit{}, err
		}
		if init.exists, err = imageExists(ctx, client, dest.RepositoryName, dest.ImageTag); err != nil {
			return imageInit{}, err
		}
		if init.exists {
			return init, p.notify(ctx, e, iohost.AssetEventFound, "Found "+init.imageURI)
		}
		return init, nil
	})
}

// missingRepositoryAccount returns the account the error for a missing repository names.
//
// H.3-D9: mirrors upstream pending review: it is the base credentials' default account, or <unknown account> when there is none, though the repository was looked up through the destination's role, so that a cross-account deployment's error names the wrong account.
// The fix names the stack environment's account, which the destination is resolved with already.
func (p *Publisher) missingRepositoryAccount(ctx context.Context) (string, error) {
	a, ok, err := p.access.Provider().DefaultAccount(ctx)
	if err != nil {
		return "", notifyError{err}
	}
	if !ok {
		return "<unknown account>", nil
	}
	return a.ID, nil
}

// imageIsPublished is the container image handler's isPublished: whether the destination has the image, any failure to find out counting as not published, after a debug message.
func (p *Publisher) imageIsPublished(ctx context.Context, e Entry, a *cloudassembly.DockerImageAssetEntry) (bool, error) {
	init, err := p.initImage(ctx, e, a)
	if err == nil {
		return init.exists, nil
	}
	if _, ok := errors.AsType[notifyError](err); ok {
		return false, err
	}
	if nerr := p.notify(ctx, e, iohost.AssetEventDebug, errorText(err)); nerr != nil {
		return false, nerr
	}
	return notPublishedAfter(err)
}

// emitterFor returns the emitter of messages about e.
func (p *Publisher) emitterFor(ctx context.Context, e Entry) emitter {
	return func(t iohost.AssetEventType, text string) error { return p.notify(ctx, e, t, text) }
}

// buildImage is the container image handler's build: unless the destination has the image, it logs in to its registry, so that a Dockerfile can pull from it, makes the local image, by building it or running the source's executable, and tags it with the destination's URI.
func (p *Publisher) buildImage(ctx context.Context, e Entry, a *cloudassembly.DockerImageAssetEntry) error {
	init, err := p.initImage(ctx, e, a)
	if err != nil {
		return err
	}
	if buildSkipped(init) {
		return nil
	}
	d := docker{Docker: p.docker, emit: buildEmitter(p.emitterFor(ctx, e))}
	if err := p.loginOnce(ctx, e, d, init); err != nil {
		return err
	}
	local, err := p.localImage(ctx, e, a, d)
	if err != nil {
		return err
	}
	if err := d.tag(ctx, local, init.imageURI); err != nil {
		return err
	}
	p.mu.Lock()
	p.built[imageKey(e)] = true
	p.mu.Unlock()
	return nil
}

// buildSkipped reports whether building an entry's image does nothing, given what its destination is.
//
// H.3-D4: mirrors upstream pending review: the build does nothing when its own entry's destination has the image, though the work graph builds an asset once for all its destinations, so that another destination's publish finds no local image unless [docker.findImageByTag] finds one tagged for some registry with the same tag, and its push fails on a machine without one, such as a fresh CI runner.
// The fix contacts no destination when building beyond the login, always leaves a local image, recorded under the build node's ID, and has the publish tag that image, in place of tagFromExisting.
func buildSkipped(init imageInit) bool {
	return init.exists
}

// buildEmitter returns the emitter upstream's build gives the docker CLI it builds with, given the publisher's emit.
//
// H.3-D9: mirrors upstream pending review: upstream's build passes a function of the message alone where emitters are called with the event type and the message, so that every message about the build's docker commands, from logging in to tagging, is a debug message whose text is the event type: "debug: debug" for fetching the token, "debug: shell_open" for a command line, and, as each line of output is sent here (Epic H's EH-2), "debug: shell_stdout" or "debug: shell_stderr" for each line.
// The fix passes emit itself, so that the messages have their type and text, as the publish's already have.
func buildEmitter(emit emitter) emitter {
	return func(t iohost.AssetEventType, _ string) error {
		return emit(iohost.AssetEventDebug, string(t))
	}
}

// localImage makes the local image of a's source, and returns its name, as upstream's ContainerImageBuilder does: the name the source's executable prints, or cdkasset-<asset ID in lower case>, built in the source's directory unless an image with that name exists already, which is "Cached".
// The name relies on asset IDs being hashes of their content, as upstream's does.
func (p *Publisher) localImage(ctx context.Context, e Entry, a *cloudassembly.DockerImageAssetEntry, d docker) (string, error) {
	// An empty executable counts, as an empty array is true in JavaScript, and fails to run.
	if a.Source.Executable != nil {
		return p.runImageExecutable(ctx, e, a.Source.Executable)
	}
	local := "cdkasset-" + strings.ToLower(a.ID.AssetID)
	cached, err := d.exists(ctx, local)
	if err != nil {
		return "", err
	}
	if cached {
		return local, p.notify(ctx, e, iohost.AssetEventCached, "Cached "+local)
	}
	if a.Source.Directory == "" {
		b, err := json.Marshal(a.Source)
		if err != nil {
			return "", err
		}
		return "", fmt.Errorf("'directory' is expected in the DockerImage asset source, got: %s", b)
	}
	dir := a.Source.Directory
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(e.Dir, dir)
	}
	dir = filepath.Clean(dir)
	if err := p.notify(ctx, e, iohost.AssetEventBuild, "Building Docker image at "+dir); err != nil {
		return "", err
	}
	return local, d.build(ctx, dir, local, a.Source)
}

// runImageExecutable runs an executable source in the manifest's directory, with the docker CLI's environment, and returns the name of the image it printed.
//
// H.3-D5: mirrors upstream pending review: nothing about the command is sent, neither its command line nor its output, as upstream ignores it; and its standard output, trimmed, is the image's name, whatever it is, so that a command that prints nothing, or several lines, fails later, at docker tag.
// The fix sends the command line and each line of its standard error, and fails at once, naming the command, when it prints no line or more than one.
func (p *Publisher) runImageExecutable(ctx context.Context, e Entry, argv []string) (string, error) {
	if err := p.notify(ctx, e, iohost.AssetEventBuild, executableMessage(argv)); err != nil {
		return "", err
	}
	out, err := runWith(ctx, argv, runOptions{dir: e.Dir, env: p.docker.Env}, func(bool, string) error { return nil })
	return strings.TrimSpace(out), err
}

// executableMessage returns the message that an executable source is being run.
//
// H.3-D9: mirrors upstream pending review: upstream interpolates the argv array, which JavaScript joins with commas, so that the message holds no command line anyone could run.
// The fix renders the argv as a command line, quoted as the platform's shell would read it.
func executableMessage(argv []string) string {
	return "Building Docker image using command '" + strings.Join(argv, ",") + "'"
}

// publishImage is the container image handler's publish: unless the destination has the image, it logs in to its registry, tags the image for it if this entry's build didn't, and pushes it.
func (p *Publisher) publishImage(ctx context.Context, e Entry, a *cloudassembly.DockerImageAssetEntry) error {
	init, err := p.initImage(ctx, e, a)
	if err != nil {
		return err
	}
	if init.exists {
		return nil
	}
	d := docker{Docker: p.docker, emit: p.emitterFor(ctx, e)}
	if err := p.loginOnce(ctx, e, d, init); err != nil {
		return err
	}
	p.mu.Lock()
	built := p.built[imageKey(e)]
	p.mu.Unlock()
	if !built {
		if err := tagFromExisting(ctx, d, init); err != nil {
			return err
		}
	}
	if err := p.notify(ctx, e, iohost.AssetEventUpload, "Push "+init.imageURI); err != nil {
		return err
	}
	return d.push(ctx, init.imageURI)
}

// tagFromExisting tags a local image for init's destination, when it has no image tagged with the destination's URI, from the first local image [docker.findImageByTag] finds with the destination's tag, as upstream's publish does for an entry it didn't build; when it finds none, nothing is tagged, and the push fails.
// It is upstream's fallback for H.3-D4's mirrored build skip (see buildSkipped), which the fix removes.
func tagFromExisting(ctx context.Context, d docker, init imageInit) error {
	exists, err := d.exists(ctx, init.imageURI)
	if err != nil || exists {
		return err
	}
	if existing := d.findImageByTag(ctx, init.imageTag); existing != "" {
		return d.tag(ctx, existing, init.imageURI)
	}
	return nil
}

// loginScope returns the scope in which one login to a registry serves every build and publish.
//
// H.3-D3: mirrors upstream pending review: logins are remembered per manifest and environment, as upstream's DockerFactory belongs to the publisher toolkit-lib keeps for each, so that an app with three stacks logs in to one registry three times.
// The fix remembers them for the whole action, which is fewer logins with the same outcome.
func loginScope(e Entry) progressKey {
	return progressKey{e.Manifest, e.Env.Account, e.Env.Region}
}

// registryLogins are the registries logged in to in one scope: upstream's DockerFactory's loggedInDestinations.
type registryLogins struct {
	mu   sync.Mutex // upstream's critical section: one login at a time in the scope
	done map[string]bool
}

// loginOnce logs d in to the registry of init's repository, unless it was logged in to already in e's login scope, as upstream's loginOncePerDestination does: one login at a time in the scope, keyed on the repository URI's host, and a failed login is not remembered, so the next build or publish tries again.
func (p *Publisher) loginOnce(ctx context.Context, e Entry, d docker, init imageInit) error {
	host, _, _ := strings.Cut(init.repoURI, "/")
	p.mu.Lock()
	l := p.logins[loginScope(e)]
	if l == nil {
		l = &registryLogins{done: map[string]bool{}}
		p.logins[loginScope(e)] = l
	}
	p.mu.Unlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.done[host] {
		return nil
	}
	if err := d.login(ctx, init.client); err != nil {
		return err
	}
	l.done[host] = true
	return nil
}
