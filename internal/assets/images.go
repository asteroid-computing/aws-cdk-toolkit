// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package assets

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
)

// imageRepo is the repository of an entry's destination, found out once: the first part of upstream's initOnce.
type imageRepo struct {
	client   *ecr.Client
	repoName string
	repoURI  string // the repository's URI, such as 111111111111.dkr.ecr.us-east-1.amazonaws.com/repo
	imageURI string // the image's, <repoURI>:<image tag>
	imageTag string
}

// imageInit is what upstream's container image handler finds out about its entry's destination once: its initOnce.
type imageInit struct {
	imageRepo
	exists bool // the destination has the image already
}

// imageKey returns the key of what upstream's handler for e keeps: upstream keeps a handler per entry, in a publisher per manifest and environment.
func imageKey(e Entry) string {
	id := e.Asset.Identifier()
	return strings.Join([]string{e.Manifest, e.Env.Account, e.Env.Region, id.AssetID, id.DestinationID}, "\x00")
}

// buildKey returns the key of the local image built for a, which every destination's publish tags: the asset ID and its source, which identify the work graph's build of it, whatever the destination.
func buildKey(a *cloudassembly.DockerImageAssetEntry) string {
	// A source is plain data decoded from JSON, so it always encodes.
	b, _ := json.Marshal([]any{a.ID.AssetID, a.Source}, json.Deterministic(true))
	return string(b)
}

// repository returns the repository of a's destination, found out once per handler: the destination's placeholders resolved, an ECR client through its role and region, and its repository's URI.
// A failure is not remembered, as upstream's isn't.
//
// A missing repository's error names the stack environment's account, which the destination is resolved with, which fixes an upstream defect (H.3-D9, #64): upstream names the base credentials' default account, or <unknown account>, though the repository was looked up through the destination's role, so that a cross-account deployment's error names the wrong account.
func (p *Publisher) repository(ctx context.Context, e Entry, a *cloudassembly.DockerImageAssetEntry) (imageRepo, error) {
	return p.repos.get(imageKey(e), func() (imageRepo, error) {
		dest, err := a.Destination.Resolve(ctx, p.access.Placeholders(e.Env))
		if err != nil {
			return imageRepo{}, err
		}
		t, err := p.access.ForDestination(ctx, e.Env, dest.AWSDestination)
		if err != nil {
			return imageRepo{}, err
		}
		client := ecr.NewFromConfig(t.Config)
		repoURI, err := repositoryURI(ctx, client, dest.RepositoryName)
		if err != nil {
			return imageRepo{}, err
		}
		if repoURI == "" {
			return imageRepo{}, textError(fmt.Sprintf("No ECR repository named '%s' in account %s. Is this account bootstrapped?", dest.RepositoryName, e.Env.Account))
		}
		return imageRepo{client: client, repoName: dest.RepositoryName, repoURI: repoURI, imageURI: repoURI + ":" + dest.ImageTag, imageTag: dest.ImageTag}, nil
	})
}

// initImage returns what a's destination is, found out once per handler, as upstream's initOnce does: its repository, and whether it has the image, with "Check" and "Found" messages.
// A failure is not remembered, as upstream's isn't.
func (p *Publisher) initImage(ctx context.Context, e Entry, a *cloudassembly.DockerImageAssetEntry) (imageInit, error) {
	return p.images.get(imageKey(e), func() (imageInit, error) {
		repo, err := p.repository(ctx, e, a)
		if err != nil {
			return imageInit{}, err
		}
		init := imageInit{imageRepo: repo}
		if err := p.notify(ctx, e, iohost.AssetEventCheck, "Check "+init.imageURI); err != nil {
			return imageInit{}, err
		}
		if init.exists, err = imageExists(ctx, repo.client, repo.repoName, repo.imageTag); err != nil {
			return imageInit{}, err
		}
		if init.exists {
			return init, p.notify(ctx, e, iohost.AssetEventFound, "Found "+init.imageURI)
		}
		return init, nil
	})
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

// buildImage is the container image handler's build: it logs in to the destination's registry, so that a Dockerfile can pull from it, and makes the local image, by building it or running the source's executable, which it records for every destination's publish to tag.
//
// The build always leaves a local image, and asks no destination whether it has the image, which fixes an upstream defect (H.3-D4, #64): upstream's build does nothing when its own entry's destination has the image, though the work graph builds an asset once for all its destinations, so that another destination's publish finds no local image unless docker images finds one tagged for some registry with the same tag, and its push fails on a machine without one, such as a fresh CI runner.
// Its docker messages carry their own type and text, as upstream's have since toolkit-lib 1.43.0 (H.3-D9, #64): before it, upstream's build passed a function of the message alone where emitters are called with the event type and the message, so that every message about the build's docker commands was a debug message whose text was the event type, such as "debug: shell_open".
func (p *Publisher) buildImage(ctx context.Context, e Entry, a *cloudassembly.DockerImageAssetEntry) error {
	repo, err := p.repository(ctx, e, a)
	if err != nil {
		return err
	}
	d := docker{Docker: p.docker, emit: p.emitterFor(ctx, e)}
	if err := p.loginOnce(ctx, d, repo); err != nil {
		return err
	}
	local, err := p.localImage(ctx, e, a, d)
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.local[buildKey(a)] = local
	p.mu.Unlock()
	return nil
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

// runImageExecutable runs an executable source in the manifest's directory, with the docker CLI's environment, and returns the name of the image it printed: its standard output, trimmed, which must be one line.
//
// The command line and each line of its standard error are sent, and a command that prints no line, or more than one, fails at once, naming the command, which departs from upstream (H.3-D5, #64): upstream sends the command line but not the command's standard error, and takes its standard output, whatever it is, as the image's name, so that a command that prints nothing, or several lines, fails later, obscurely, at docker tag.
func (p *Publisher) runImageExecutable(ctx context.Context, e Entry, argv []string) (string, error) {
	if err := p.notify(ctx, e, iohost.AssetEventBuild, executableMessage(argv)); err != nil {
		return "", err
	}
	if err := p.notify(ctx, e, iohost.AssetEventShellOpen, renderForDisplay(argv)); err != nil {
		return "", err
	}
	out, err := runWith(ctx, argv, runOptions{dir: e.Dir, env: p.docker.Env}, func(stderr bool, line string) error {
		if !stderr {
			return nil
		}
		return p.notify(ctx, e, iohost.AssetEventShellStderr, line)
	})
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(out)
	switch {
	case name == "":
		return "", textError(renderForDisplay(argv) + " printed no image name")
	case strings.Contains(name, "\n"):
		return "", textError(renderForDisplay(argv) + " printed more than one line")
	}
	return name, nil
}

// executableMessage returns the message that an executable source is being run, with its argv rendered as a command line, quoted as the platform's shell would read it.
//
// This fixes an upstream defect (H.3-D9, #64): upstream interpolates the argv array, which JavaScript joins with commas, so that the message holds no command line anyone could run.
func executableMessage(argv []string) string {
	return "Building Docker image using command '" + renderForDisplay(argv) + "'"
}

// publishImage is the container image handler's publish: unless the destination has the image, it logs in to its registry, tags the local image the asset's build recorded for it, and pushes it.
// A publish whose build recorded no image fails, naming the asset, which the work graph's order, a publish after its build (I.1-D7), makes a programming error (H.3-D4).
func (p *Publisher) publishImage(ctx context.Context, e Entry, a *cloudassembly.DockerImageAssetEntry) error {
	init, err := p.initImage(ctx, e, a)
	if err != nil {
		return err
	}
	if init.exists {
		return nil
	}
	d := docker{Docker: p.docker, emit: p.emitterFor(ctx, e)}
	if err := p.loginOnce(ctx, d, init.imageRepo); err != nil {
		return err
	}
	p.mu.Lock()
	local, built := p.local[buildKey(a)]
	p.mu.Unlock()
	if !built {
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("container image asset %s has no local image to publish: its build hasn't run", a.Label(true))}
	}
	if err := d.tag(ctx, local, init.imageURI); err != nil {
		return err
	}
	if err := p.notify(ctx, e, iohost.AssetEventUpload, "Push "+init.imageURI); err != nil {
		return err
	}
	return d.push(ctx, init.imageURI)
}

// registryLogins are the registries logged in to: upstream's DockerFactory's loggedInDestinations, for the whole action.
type registryLogins struct {
	mu   sync.Mutex // upstream's critical section: one login at a time
	done map[string]bool
}

// loginOnce logs d in to the registry of repo, unless it was logged in to already in this action, as upstream's loginOncePerDestination does: one login at a time, keyed on the repository URI's host, and a failed login is not remembered, so the next build or publish tries again.
//
// Logins are remembered for the whole action, which departs from upstream (H.3-D3, #64): upstream's DockerFactory belongs to the publisher toolkit-lib keeps per manifest and environment, so that an app with three stacks logs in to one registry three times, and concurrent publishers race.
func (p *Publisher) loginOnce(ctx context.Context, d docker, repo imageRepo) error {
	host, _, _ := strings.Cut(repo.repoURI, "/")
	l := &p.logins
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.done[host] {
		return nil
	}
	if err := d.login(ctx, repo.client); err != nil {
		return err
	}
	if l.done == nil {
		l.done = map[string]bool{}
	}
	l.done[host] = true
	return nil
}
