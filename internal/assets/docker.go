package assets

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
)

// DockerEnv names the environment variable that names the docker CLI to use, such as finch or podman: upstream's CDK_DOCKER.
// It is one of the process globals the library reads, through the environment the toolkit passes (H.3-D2).
const DockerEnv = "CDK_DOCKER"

// Docker is how container image assets reach the docker CLI (H.3-D1, H.3-D2).
type Docker struct {
	// Command is the docker CLI, or a compatible one, such as finch or podman: [DockerCommand]'s answer for the process's environment.
	Command string

	// Env is the environment the docker CLI and container image executables run with: the process's, as upstream passes them process.env; nil means the process's too.
	Env []string
}

// DockerCommand returns the docker command env names, as upstream's getDockerCmd does: the value of [DockerEnv] when it is set, even to nothing, and "docker" otherwise.
func DockerCommand(env []string) string {
	for _, kv := range slices.Backward(env) {
		if v, ok := strings.CutPrefix(kv, DockerEnv+"="); ok {
			return v
		}
	}
	return "docker"
}

// emitter sends a message of type t about the asset being built or published: upstream's EventEmitter.
type emitter func(t iohost.AssetEventType, text string) error

// docker runs the docker CLI, sending its messages with emit: upstream's Docker, made for one use, as upstream's DockerFactory makes one for each build and each publish.
type docker struct {
	Docker
	emit emitter
}

// execOptions are how [docker.execute] runs a command.
type execOptions struct {
	runOptions

	// extraEnv is added to the environment.
	extraEnv []string

	// ignore sends nothing about the command, neither its command line nor its output, as upstream's 'ignore' output destination does.
	// Otherwise its command line is sent, as upstream's default destination sends it, and each line of its output, which upstream writes to the process's streams (Epic H's EH-2).
	ignore bool
}

// execute runs the docker CLI with args, and returns its standard output.
// A docker CLI that can't be found fails with upstream's advice to install it or set [DockerEnv].
func (d docker) execute(ctx context.Context, args []string, o execOptions) (string, error) {
	argv := append([]string{d.Command}, args...)
	o.env = d.Env
	if len(o.extraEnv) > 0 {
		if o.env == nil {
			o.env = os.Environ()
		}
		o.env = append(slices.Clip(o.env), o.extraEnv...)
	}
	onLine := func(bool, string) error { return nil }
	if !o.ignore {
		if err := d.emit(iohost.AssetEventShellOpen, renderForDisplay(redactArgs(argv, o.redact))); err != nil {
			return "", err
		}
		onLine = func(stderr bool, line string) error {
			if stderr {
				return d.emit(iohost.AssetEventShellStderr, line)
			}
			return d.emit(iohost.AssetEventShellStdout, line)
		}
	}
	out, err := runWith(ctx, argv, o.runOptions, onLine)
	if pe, ok := errors.AsType[*fs.PathError](err); errors.Is(err, exec.ErrNotFound) || (ok && pe.Path == d.Command) {
		return "", textError(fmt.Sprintf("Failed to find and execute '%s' while attempting to build a container asset. Please install '%s' and try again. (Or set the '%s' environment variable to choose a different compatible container client.)", d.Command, d.Command, DockerEnv))
	}
	return out, err
}

// exists reports whether a local image has tag, as upstream's exists does: docker inspect's exit code 1 (Docker) or 125 (Podman) means it hasn't, and any other failure is an error.
func (d docker) exists(ctx context.Context, tag string) (bool, error) {
	_, err := d.execute(ctx, []string{"inspect", tag}, execOptions{ignore: true})
	if err == nil {
		return true, nil
	}
	if f, ok := errors.AsType[*processFailed](err); ok && (f.exitCode == 1 || f.exitCode == 125) {
		return false, nil
	}
	return false, err
}

// build builds the image in dir from src, tagged tag, as upstream's build does: with its flags in upstream's order, in dir, with BUILDX_NO_DEFAULT_ATTESTATIONS=1 added to the environment, since the provenance attestations Docker adds by default confuse publishing, and with the values of --build-arg and --secret masked wherever the command line is shown (H.3-D8).
// Map-valued options are in sorted key order, where upstream's are in the manifest's, which only changes the order docker sees them in.
func (d docker) build(ctx context.Context, dir, tag string, src cloudassembly.DockerImageSource) error {
	_, err := d.execute(ctx, buildArgs(tag, src), execOptions{
		runOptions: runOptions{dir: dir, redact: []string{"--build-arg", "--secret"}},
		extraEnv:   []string{"BUILDX_NO_DEFAULT_ATTESTATIONS=1"},
	})
	return err
}

// buildArgs returns the arguments of docker build for src, tagged tag, as upstream's build writes them.
func buildArgs(tag string, src cloudassembly.DockerImageSource) []string {
	args := []string{"build"}
	pairs := func(flag string, m map[string]string, format func(k, v string) string) {
		for _, k := range slices.Sorted(maps.Keys(m)) {
			args = append(args, flag, format(k, m[k]))
		}
	}
	keyValue := func(k, v string) string { return k + "=" + v }
	pairs("--build-arg", src.DockerBuildArgs, keyValue)
	pairs("--build-context", src.DockerBuildContexts, keyValue)
	pairs("--secret", src.DockerBuildSecrets, func(k, v string) string { return "id=" + k + "," + v })
	optional := func(flag, value string) {
		if value != "" {
			args = append(args, flag, value)
		}
	}
	optional("--ssh", src.DockerBuildSSH)
	args = append(args, "--tag", tag)
	optional("--target", src.DockerBuildTarget)
	optional("--file", src.DockerFile)
	optional("--network", src.NetworkMode)
	optional("--platform", src.Platform)
	for _, o := range src.DockerOutputs {
		args = append(args, "--output="+o)
	}
	for _, c := range src.CacheFrom {
		args = append(args, "--cache-from", cacheFlag(c))
	}
	if src.CacheTo != nil {
		args = append(args, "--cache-to", cacheFlag(*src.CacheTo))
	}
	if src.CacheDisabled {
		args = append(args, "--no-cache")
	}
	return append(args, ".")
}

// cacheFlag returns the value of a --cache-from or --cache-to flag for c, as upstream's cacheOptionToFlag does: type=<type>, then ,<key>=<value> for each parameter, in sorted key order.
// Parameters that are there but empty leave a trailing comma, as upstream's do.
func cacheFlag(c cloudassembly.DockerCacheOption) string {
	flag := "type=" + c.Type
	if c.Params != nil {
		var params []string
		for _, k := range slices.Sorted(maps.Keys(c.Params)) {
			params = append(params, k+"="+c.Params[k])
		}
		flag += "," + strings.Join(params, ",")
	}
	return flag
}

// login logs docker in to the registry of client's account and region, as upstream's login does: with an ECR authorization token, whose password goes to docker login's standard input, never its arguments, so that it lands wherever the user's Docker configuration keeps credentials (H.3-D3).
// Nothing is sent about the command, as upstream ignores it, so that docker's warning about storing the password unencrypted isn't shown.
func (d docker) login(ctx context.Context, client *ecr.Client) error {
	c, err := ecrCredentials(ctx, client, d.emit)
	if err != nil {
		return err
	}
	_, err = d.execute(ctx, []string{"login", "--username", c.username, "--password-stdin", registryHost(c.endpoint)}, execOptions{runOptions: runOptions{stdin: c.password}, ignore: true})
	return err
}

// registryHost returns endpoint without its http:// or https:// scheme and one trailing slash, as upstream's login strips them.
func registryHost(endpoint string) string {
	if s, ok := strings.CutPrefix(endpoint, "https://"); ok {
		endpoint = s
	} else {
		endpoint = strings.TrimPrefix(endpoint, "http://")
	}
	return strings.TrimSuffix(endpoint, "/")
}

// tag tags the local image from with to.
func (d docker) tag(ctx context.Context, from, to string) error {
	_, err := d.execute(ctx, []string{"tag", from, to}, execOptions{})
	return err
}

// push pushes the local image tagged ref.
func (d docker) push(ctx context.Context, ref string) error {
	_, err := d.execute(ctx, []string{"push", ref}, execOptions{})
	return err
}

// findImageByTag returns the first local image whose tag is imageTag and whose repository has one slash in its name, such as a registry's, as upstream's findImageByTag does, or nothing when there is none or docker fails.
// Nothing is sent about the command, as upstream ignores it.
func (d docker) findImageByTag(ctx context.Context, imageTag string) string {
	// A failure returns no output, so it finds nothing, as upstream's catch does.
	out, _ := d.execute(ctx, []string{"images", "--format", "{{.Repository}}:{{.Tag}}", "--filter", "reference=*/*:" + imageTag}, execOptions{ignore: true})
	first, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	return strings.TrimSpace(first)
}
