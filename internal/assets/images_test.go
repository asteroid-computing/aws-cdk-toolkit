package assets

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The container image tests run real ECR clients against the AWS fake, and a stand-in docker CLI, a shell script first on PATH, never a Docker daemon (H.3-D10).
// Most port upstream's docker-images.test.ts.

// fakeDocker is a stand-in for the docker CLI: a shell script, first on PATH, that logs each invocation and answers from a case statement on its arguments.
type fakeDocker struct {
	dir string // on PATH, so that other stand-ins, such as an executable source's command, can go here
	log string
}

// invocation is one run of a stand-in.
type invocation struct {
	argv  []string // the command's name, not its path, and its arguments
	dir   string
	stdin string
}

// newFakeDocker puts a stand-in named name first on PATH, which answers from cases, a shell case statement's branches on "$*", such as "inspect*) exit 1;;"; anything else succeeds with no output.
// Tests that use it can't run in parallel, as PATH is the process's.
func newFakeDocker(t *testing.T, name, cases string) *fakeDocker {
	t.Helper()
	f := &fakeDocker{dir: t.TempDir()}
	f.log = filepath.Join(f.dir, "log")
	f.add(t, name, cases)
	t.Setenv("PATH", f.dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return f
}

// add puts another stand-in, named name, beside f's, logging to the same file.
func (f *fakeDocker) add(t *testing.T, name, cases string) {
	t.Helper()
	// Each invocation is one line, written with one printf so that concurrent ones don't interleave: the directory, standard input and argv, separated by tabs.
	script(t, f.dir, name, `in=$(cat)
rec=$(printf '%s\t%s\t%s' "$(pwd -P)" "$in" "$(basename "$0")"; for a in "$@"; do printf '\t%s' "$a"; done)
printf '%s\n' "$rec" >> '`+f.log+`'
case "$*" in
`+cases+`
esac
`)
}

// calls returns the invocations so far.
func (f *fakeDocker) calls(t *testing.T) []invocation {
	t.Helper()
	b, err := os.ReadFile(f.log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []invocation
	for l := range strings.Lines(string(b)) {
		fields := strings.Split(strings.TrimSuffix(l, "\n"), "\t")
		out = append(out, invocation{dir: fields[0], stdin: fields[1], argv: fields[2:]})
	}
	return out
}

// commandLines returns the argv of each invocation so far, joined with spaces.
func (f *fakeDocker) commandLines(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, c := range f.calls(t) {
		out = append(out, strings.Join(c.argv, " "))
	}
	return out
}

func (f *fakeDocker) wantCommandLines(t *testing.T, want ...string) {
	t.Helper()
	if got := f.commandLines(t); !slices.Equal(got, want) {
		t.Errorf("docker command lines:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// realPath returns path with its symbolic links resolved, as a command's working directory reads, such as /private/var for /var on macOS.
func realPath(t *testing.T, path string) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// imageDest is upstream's destination for its tests' images, with a role the fake knows.
func imageDest() cloudassembly.DockerImageDestination {
	return cloudassembly.DockerImageDestination{AWSDestination: cloudassembly.AWSDestination{Region: region, AssumeRoleARN: role}, RepositoryName: "repo", ImageTag: "abcdef"}
}

// image returns the entry of container image asset id, with destination theDestination, building src for d, and makes the manifest directory's dockerdir.
func (e *testEnv) image(id string, src cloudassembly.DockerImageSource, d cloudassembly.DockerImageDestination) Entry {
	if err := os.MkdirAll(filepath.Join(e.dir, "dockerdir"), 0o755); err != nil {
		panic(err)
	}
	return Entry{
		Dir:      e.dir,
		Asset:    &cloudassembly.DockerImageAssetEntry{ID: cloudassembly.AssetDestinationID{AssetID: id, DestinationID: "theDestination"}, Source: src, Destination: d},
		Env:      cloudassembly.MakeEnvironment(account, region),
		Manifest: "manifest",
	}
}

// simpleImage is upstream's /simple/cdk.out: theAsset, built from dockerdir, to repo:abcdef.
func (e *testEnv) simpleImage() Entry {
	return e.image("theAsset", cloudassembly.DockerImageSource{Directory: "dockerdir"}, imageDest())
}

const (
	repoURI  = "12345.amazonaws.com/repo"
	imageURI = repoURI + ":abcdef"
	// token is user:pass in base64.
	token        = "dXNlcjpwYXNz"
	notFoundBody = `{"__type": "ImageNotFoundException", "message": "File does not exist"}`
)

// authorization returns GetAuthorizationToken's answer, with tok and proxy endpoint.
func authorization(tok, endpoint string) string {
	return `{"authorizationData": [{"authorizationToken": "` + tok + `", "proxyEndpoint": "` + endpoint + `"}]}`
}

// ecrOK answers as upstream's tests' mocks do by default: repo has repoURI, the image isn't in it, and the token is user:pass for https://proxy.com/.
func (e *testEnv) ecrOK() {
	e.f.On("DescribeRepositories", `{"repositories": [{"repositoryUri": "`+repoURI+`"}]}`)
	e.f.OnError("DescribeImages", http.StatusBadRequest, notFoundBody)
	e.f.On("GetAuthorizationToken", authorization(token, "https://proxy.com/"))
}

// buildAndPublish builds en and then publishes it, as the work graph does for an asset with one destination.
func (e *testEnv) buildAndPublish(t *testing.T, en Entry) {
	t.Helper()
	if err := e.p.Build(t.Context(), en); err != nil {
		t.Fatal(err)
	}
	e.publish(t, en, PublishOptions{})
}

// From upstream's "build and upload docker image if not exists anywhere".
func TestImageBuiltAndPushed(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	fake := newFakeDocker(t, "docker", "inspect*) exit 1;;")
	e.buildAndPublish(t, e.simpleImage())
	fake.wantCommandLines(t,
		"docker login --username user --password-stdin proxy.com",
		"docker inspect cdkasset-theasset",
		"docker build --tag cdkasset-theasset .",
		"docker tag cdkasset-theasset "+imageURI,
		"docker push "+imageURI,
	)
	calls := fake.calls(t)
	if got, want := calls[2].dir, realPath(t, filepath.Join(e.dir, "dockerdir")); got != want {
		t.Errorf("build ran in %s, want %s", got, want)
	}
	// The password goes to standard input, never the arguments.
	if calls[0].stdin != "pass" {
		t.Errorf("login's standard input = %q, want the password", calls[0].stdin)
	}
	for _, c := range calls[1:] {
		if c.stdin != "" {
			t.Errorf("%q had standard input %q", c.argv, c.stdin)
		}
	}
	if body := e.f.CallsTo("DescribeRepositories")[0].Body; !strings.Contains(body, `"repositoryNames":["repo"]`) {
		t.Errorf("DescribeRepositories body = %s", body)
	}
}

// From upstream's "upload docker image if not uploaded yet but exists locally".
func TestImageCachedLocally(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	fake := newFakeDocker(t, "docker", "")
	e.buildAndPublish(t, e.simpleImage())
	fake.wantCommandLines(t,
		"docker login --username user --password-stdin proxy.com",
		"docker inspect cdkasset-theasset",
		"docker tag cdkasset-theasset "+imageURI,
		"docker push "+imageURI,
	)
	e.wantText(t, "cached: Cached cdkasset-theasset")
}

// From upstream's "Do nothing if docker image already exists" and "successful run does not need to query account ID".
func TestImageFoundDoesNothing(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	e.f.On("DescribeImages", `{"imageDetails": []}`)
	fake := newFakeDocker(t, "docker", "")
	en := e.simpleImage()
	if _, err := e.p.access.ForDestination(t.Context(), en.Env, imageDest().AWSDestination); err != nil {
		t.Fatal(err)
	}
	before := len(e.f.CallsTo("GetCallerIdentity"))
	e.buildAndPublish(t, en)
	fake.wantCommandLines(t)
	if after := len(e.f.CallsTo("GetCallerIdentity")); after != before {
		t.Errorf("%d GetCallerIdentity calls while publishing, want none", after-before)
	}
	calls := e.f.CallsTo("DescribeImages")
	if len(calls) != 1 || !strings.Contains(calls[0].Body, `"imageIds":[{"imageTag":"abcdef"}]`) || !strings.Contains(calls[0].Body, `"repositoryName":"repo"`) {
		t.Errorf("DescribeImages calls = %+v, want one for repo:abcdef, shared by the build and the publish", calls)
	}
	want := []string{
		"start: Building theAsset",
		"check: Check " + imageURI,
		"found: Found " + imageURI,
		"success: Built theAsset",
		"start: Publishing theAsset:theDestination",
		"success: Published theAsset:theDestination",
	}
	if got := e.texts(); !slices.Equal(got, want) {
		t.Errorf("messages = %q, want %q", got, want)
	}
	if n := len(e.f.CallsTo("GetAuthorizationToken")); n != 0 {
		t.Errorf("%d GetAuthorizationToken calls, want none", n)
	}
}

// From upstream's "pass destination properties to AWS client": the destination's role is assumed, and ECR is asked in its region.
func TestImageDestinationRoleAndRegion(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	e.f.On("DescribeImages", `{}`)
	newFakeDocker(t, "docker", "")
	en := e.simpleImage()
	en.Env = cloudassembly.MakeEnvironment(account, "us-somewhere-1")
	en.Asset.(*cloudassembly.DockerImageAssetEntry).Destination.RepositoryName = "repo-${AWS::AccountId}-${AWS::Region}"
	e.buildAndPublish(t, en)
	// The destination's placeholders are resolved, its own region standing for ${AWS::Region}.
	if body := e.f.CallsTo("DescribeRepositories")[0].Body; !strings.Contains(body, `"repo-11111-`+region+`"`) {
		t.Errorf("DescribeRepositories body = %s, want the resolved repository name", body)
	}
	if roles := e.f.AssumedRoles(); len(roles) != 1 || roles[0].RoleARN != role {
		t.Errorf("assumed roles = %+v, want %s", roles, role)
	}
	if auth := e.f.CallsTo("DescribeRepositories")[0].Header.Get("Authorization"); !strings.Contains(auth, "/"+region+"/ecr/") {
		t.Errorf("DescribeRepositories was signed for %q, want region %s", auth, region)
	}
}

// From upstream's build option tests, "build with networkMode option" and the rest, which check the whole command line.
// Map-valued options are in sorted key order, where upstream's tests expect the manifest's.
func TestImageBuildOptions(t *testing.T) {
	for _, tc := range []struct {
		name string
		src  cloudassembly.DockerImageSource
		want string
	}{
		{"network", cloudassembly.DockerImageSource{NetworkMode: "default"}, "--tag cdkasset-theasset --network default ."},
		{"platform", cloudassembly.DockerImageSource{Platform: "linux/arm64"}, "--tag cdkasset-theasset --platform linux/arm64 ."},
		{"cache", cloudassembly.DockerImageSource{CacheFrom: []cloudassembly.DockerCacheOption{{Type: "registry", Params: map[string]string{"ref": "abcdef"}}}, CacheTo: &cloudassembly.DockerCacheOption{Type: "inline"}}, "--tag cdkasset-theasset --cache-from type=registry,ref=abcdef --cache-to type=inline ."},
		{"no cache", cloudassembly.DockerImageSource{CacheDisabled: true}, "--tag cdkasset-theasset --no-cache ."},
		{"cache from several", cloudassembly.DockerImageSource{CacheFrom: []cloudassembly.DockerCacheOption{{Type: "registry", Params: map[string]string{"ref": "cache:ref"}}, {Type: "registry", Params: map[string]string{"ref": "cache:main"}}, {Type: "gha"}}}, "--tag cdkasset-theasset --cache-from type=registry,ref=cache:ref --cache-from type=registry,ref=cache:main --cache-from type=gha ."},
		{"cache to complex", cloudassembly.DockerImageSource{CacheTo: &cloudassembly.DockerCacheOption{Type: "registry", Params: map[string]string{"ref": "cache:main", "mode": "max", "compression": "zstd"}}}, "--tag cdkasset-theasset --cache-to type=registry,compression=zstd,mode=max,ref=cache:main ."},
		{"build contexts", cloudassembly.DockerImageSource{DockerBuildContexts: map[string]string{"mycontext": "../context", "alpine": "docker-image://alpine:latest"}}, "--build-context alpine=docker-image://alpine:latest --build-context mycontext=../context --tag cdkasset-theasset ."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.ecrOK()
			fake := newFakeDocker(t, "docker", "inspect*) exit 1;;")
			tc.src.Directory = "dockerdir"
			e.buildAndPublish(t, e.image("theAsset", tc.src, imageDest()))
			if got := fake.commandLines(t); len(got) != 5 || got[2] != "docker build "+tc.want {
				t.Errorf("command lines = %q, want docker build %s", got, tc.want)
			}
		})
	}
}

// From upstream's "correctly identify Docker directory if path is absolute".
func TestImageAbsoluteDirectory(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	fake := newFakeDocker(t, "docker", "inspect*) exit 1;;")
	abs := t.TempDir()
	e.buildAndPublish(t, e.image("theAsset", cloudassembly.DockerImageSource{Directory: abs + "/sub/.."}, imageDest()))
	if calls := fake.calls(t); len(calls) != 5 || calls[2].dir != realPath(t, abs) {
		t.Errorf("calls = %+v, want the build in %s", calls, abs)
	}
	e.wantText(t, "build: Building Docker image at "+abs)
}

// From upstream's "upload externally generated Docker image".
func TestImageExecutable(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	fake := newFakeDocker(t, "docker", "")
	fake.add(t, "sometool", "*) echo '  external:tag  ';;")
	e.buildAndPublish(t, e.image("theExternalAsset", cloudassembly.DockerImageSource{Executable: []string{"sometool"}}, imageDest()))
	fake.wantCommandLines(t,
		"docker login --username user --password-stdin proxy.com",
		"sometool",
		"docker tag external:tag "+imageURI,
		"docker push "+imageURI,
	)
	if got := fake.calls(t)[1].dir; got != realPath(t, e.dir) {
		t.Errorf("the executable ran in %s, want the manifest's directory %s", got, e.dir)
	}
}

// From upstream's "logging in only once for two assets".
func TestImageLoginOnceForTwoAssets(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	fake := newFakeDocker(t, "docker", "inspect*) exit 1;;")
	for _, id := range []string{"theAsset1", "theAsset2"} {
		d := imageDest()
		d.ImageTag = id
		en := e.image(id, cloudassembly.DockerImageSource{Directory: "dockerdir"}, d)
		e.buildAndPublish(t, en)
	}
	fake.wantCommandLines(t,
		"docker login --username user --password-stdin proxy.com",
		"docker inspect cdkasset-theasset1",
		"docker build --tag cdkasset-theasset1 .",
		"docker tag cdkasset-theasset1 "+repoURI+":theAsset1",
		"docker push "+repoURI+":theAsset1",
		"docker inspect cdkasset-theasset2",
		"docker build --tag cdkasset-theasset2 .",
		"docker tag cdkasset-theasset2 "+repoURI+":theAsset2",
		"docker push "+repoURI+":theAsset2",
	)
}

// From upstream's "logging in twice for two repository domains (containing account id & region)".
func TestImageLoginPerRegistry(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	e.f.Handle("DescribeRepositories", func(c awsfake.Call) awsfake.Response {
		uri := map[bool]string{true: "12345.amazonaws.com/repo", false: "12346.amazonaws.com/repo2"}[strings.Contains(c.Body, `"repo"`)]
		return awsfake.Response{Status: http.StatusOK, Body: `{"repositories": [{"repositoryUri": "` + uri + `"}]}`}
	})
	e.f.On("DescribeRepositories")
	e.f.On("GetAuthorizationToken", authorization(token, "https://12345.proxy.com/"), authorization(token, "https://12346.proxy.com/"))
	fake := newFakeDocker(t, "docker", "inspect*) exit 1;;")
	for i, id := range []string{"theAsset1", "theAsset2"} {
		d := imageDest()
		d.RepositoryName, d.ImageTag = []string{"repo", "repo2"}[i], id
		e.buildAndPublish(t, e.image(id, cloudassembly.DockerImageSource{Directory: "dockerdir"}, d))
	}
	fake.wantCommandLines(t,
		"docker login --username user --password-stdin 12345.proxy.com",
		"docker inspect cdkasset-theasset1",
		"docker build --tag cdkasset-theasset1 .",
		"docker tag cdkasset-theasset1 12345.amazonaws.com/repo:theAsset1",
		"docker push 12345.amazonaws.com/repo:theAsset1",
		"docker login --username user --password-stdin 12346.proxy.com",
		"docker inspect cdkasset-theasset2",
		"docker build --tag cdkasset-theasset2 .",
		"docker tag cdkasset-theasset2 12346.amazonaws.com/repo2:theAsset2",
		"docker push 12346.amazonaws.com/repo2:theAsset2",
	)
}

// From upstream's "overriding the docker command".
func TestImageDockerCommand(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	fake := newFakeDocker(t, "custom", "")
	e.p.docker.Command = "custom"
	e.buildAndPublish(t, e.simpleImage())
	fake.wantCommandLines(t,
		"custom login --username user --password-stdin proxy.com",
		"custom inspect cdkasset-theasset",
		"custom tag cdkasset-theasset "+imageURI,
		"custom push "+imageURI,
	)
}

// twoDestinations returns the entries of upstream's /multi-dest/cdk.out: theAsset, built from dockerdir, to repo1:abcdef and repo2:abcdef, in two regions, and makes the fake answer for both repositories.
func (e *testEnv) twoDestinations(t *testing.T) (Entry, Entry) {
	t.Helper()
	e.f.Handle("DescribeRepositories", func(c awsfake.Call) awsfake.Response {
		uri := map[bool]string{true: "12345.amazonaws.com/repo1", false: "12345.amazonaws.com/repo2"}[strings.Contains(c.Body, `"repo1"`)]
		return awsfake.Response{Status: http.StatusOK, Body: `{"repositories": [{"repositoryUri": "` + uri + `"}]}`}
	})
	e.f.On("DescribeRepositories")
	var out []Entry
	for i, dest := range []string{"dest1", "dest2"} {
		d := imageDest()
		d.RepositoryName, d.Region = []string{"repo1", "repo2"}[i], []string{region, "eu-south-99"}[i]
		en := e.image("theAsset", cloudassembly.DockerImageSource{Directory: "dockerdir"}, d)
		en.Asset.(*cloudassembly.DockerImageAssetEntry).ID.DestinationID = dest
		out = append(out, en)
	}
	return out[0], out[1]
}

// From upstream's "publish re-tags image when local tag is missing for a destination", adapted to the work graph, which builds the asset once, for its first destination, where upstream's test builds it for each.
// The second destination's publish finds the image the build tagged for the first through docker images, and tags it for itself.
func TestImageTwoDestinations(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	fake := newFakeDocker(t, "docker", `inspect*) exit 1;;
images*) echo 12345.amazonaws.com/repo1:abcdef;;`)
	first, second := e.twoDestinations(t)
	if err := e.p.Build(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	e.publish(t, first, PublishOptions{})
	e.publish(t, second, PublishOptions{})
	fake.wantCommandLines(t,
		"docker login --username user --password-stdin proxy.com",
		"docker inspect cdkasset-theasset",
		"docker build --tag cdkasset-theasset .",
		"docker tag cdkasset-theasset 12345.amazonaws.com/repo1:abcdef",
		"docker push 12345.amazonaws.com/repo1:abcdef",
		"docker inspect 12345.amazonaws.com/repo2:abcdef",
		"docker images --format {{.Repository}}:{{.Tag}} --filter reference=*/*:abcdef",
		"docker tag 12345.amazonaws.com/repo1:abcdef 12345.amazonaws.com/repo2:abcdef",
		"docker push 12345.amazonaws.com/repo2:abcdef",
	)
}

// TestImageBuildSkipped pins H.3-D4's mirrored defect: when the destination the build node carries has the image already, the build does nothing, so the other destination's publish finds no local image on a machine without one, tags nothing, and its push fails.
// The fix's build would leave cdkasset-theasset, and the publish would tag it for repo2 and push it.
func TestImageBuildSkipped(t *testing.T) {
	if !buildSkipped(imageInit{exists: true}) || buildSkipped(imageInit{}) {
		t.Error("buildSkipped doesn't follow whether the destination has the image")
	}
	e := newEnv(t)
	e.ecrOK()
	e.f.Handle("DescribeImages", func(c awsfake.Call) awsfake.Response {
		if strings.Contains(c.Body, `"repo1"`) {
			return awsfake.Response{Status: http.StatusOK, Body: `{}`}
		}
		return awsfake.Response{Status: http.StatusBadRequest, Body: notFoundBody}
	})
	e.f.On("DescribeImages")
	fake := newFakeDocker(t, "docker", `inspect*) exit 1;;
push*) echo 'An image does not exist locally with the tag: 12345.amazonaws.com/repo2' >&2; exit 1;;`)
	first, second := e.twoDestinations(t)
	if err := e.p.Build(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	e.publish(t, first, PublishOptions{})
	wantPublishError(t, e.p.Publish(t.Context(), second, PublishOptions{}), "docker push 12345.amazonaws.com/repo2:abcdef exited with error code 1: An image does not exist locally")
	fake.wantCommandLines(t,
		"docker login --username user --password-stdin proxy.com",
		"docker inspect 12345.amazonaws.com/repo2:abcdef",
		"docker images --format {{.Repository}}:{{.Tag}} --filter reference=*/*:abcdef",
		"docker push 12345.amazonaws.com/repo2:abcdef",
	)
}

// The publish of an entry this publisher built pushes the tag the build left, without looking for it.
func TestImagePublishAfterBuildPushesItsTag(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	fake := newFakeDocker(t, "docker", "\"inspect cdkasset\"*) exit 1;;\ninspect*) exit 99;;")
	e.buildAndPublish(t, e.simpleImage())
	if got := fake.commandLines(t); slices.Contains(got, "docker inspect "+imageURI) {
		t.Errorf("command lines = %q, want no check for the built tag", got)
	}
}

// A publish whose local image has the destination's tag already pushes it.
func TestImageTagFromExistingFindsTheTag(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	fake := newFakeDocker(t, "docker", "")
	e.publish(t, e.simpleImage(), PublishOptions{})
	fake.wantCommandLines(t,
		"docker login --username user --password-stdin proxy.com",
		"docker inspect "+imageURI,
		"docker push "+imageURI,
	)
}

// A failure to check for the destination's tag locally fails the publish.
func TestImageTagFromExistingFails(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	newFakeDocker(t, "docker", "inspect*) echo 'daemon down' >&2; exit 2;;")
	wantPublishError(t, e.p.Publish(t.Context(), e.simpleImage(), PublishOptions{}), "docker inspect "+imageURI+" exited with error code 2: daemon down")
}

// TestLoginScope pins H.3-D3's mirrored scope: logins are remembered per manifest and environment, as upstream's DockerFactory is, so that two manifests log in to one registry twice.
// The fix remembers them for the action, so that this logs in once.
func TestLoginScope(t *testing.T) {
	a := Entry{Manifest: "m", Env: cloudassembly.MakeEnvironment("1", "r")}
	if got, want := loginScope(a), (progressKey{"m", "1", "r"}); got != want {
		t.Errorf("loginScope = %v, want %v", got, want)
	}
	e := newEnv(t)
	e.ecrOK()
	fake := newFakeDocker(t, "docker", "")
	for _, manifest := range []string{"one", "two"} {
		en := e.simpleImage()
		en.Manifest = manifest
		e.buildAndPublish(t, en)
	}
	logins := 0
	for _, l := range fake.commandLines(t) {
		if strings.HasPrefix(l, "docker login") {
			logins++
		}
	}
	if logins != 2 {
		t.Errorf("%d logins for two manifests, want 2: %q", logins, fake.commandLines(t))
	}
}

// Concurrent builds and publishes in one scope log in to a registry once.
func TestLoginOnceConcurrently(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	fake := newFakeDocker(t, "docker", "login*) sleep 0.2;;")
	var wg sync.WaitGroup
	for _, id := range []string{"a", "b", "c", "d"} {
		d := imageDest()
		d.ImageTag = id
		en := e.image(id, cloudassembly.DockerImageSource{Directory: "dockerdir"}, d)
		wg.Go(func() {
			if err := e.p.Build(t.Context(), en); err != nil {
				t.Error(err)
			}
			if err := e.p.Publish(t.Context(), en, PublishOptions{}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	logins := 0
	for _, l := range fake.commandLines(t) {
		if strings.HasPrefix(l, "docker login") {
			logins++
		}
	}
	if logins != 1 {
		t.Errorf("%d logins, want 1", logins)
	}
	if n := len(e.f.CallsTo("GetAuthorizationToken")); n != 1 {
		t.Errorf("%d GetAuthorizationToken calls, want 1", n)
	}
}

// A failed login isn't remembered: the next build or publish tries again.
func TestLoginRetriedAfterFailure(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	marker := filepath.Join(t.TempDir(), "failed")
	fake := newFakeDocker(t, "docker", `login*) if [ ! -e '`+marker+`' ]; then touch '`+marker+`'; echo denied >&2; exit 1; fi;;`)
	en := e.simpleImage()
	err := e.p.Build(t.Context(), en)
	if ce, ok := err.(*cdkerr.Error); !ok || ce.Code != "AssetBuildFailed" || !strings.Contains(err.Error(), "docker login --username user --password-stdin proxy.com exited with error code 1: denied") {
		t.Errorf("Build = %v, want the login's failure", err)
	}
	e.publish(t, en, PublishOptions{})
	fake.wantCommandLines(t,
		"docker login --username user --password-stdin proxy.com",
		"docker login --username user --password-stdin proxy.com",
		"docker inspect "+imageURI,
		"docker push "+imageURI,
	)
}

// TestBuildEmitter pins H.3-D9's mirrored build messages: every message about the build's docker commands is a debug message whose text is the event type.
// The fix passes the build's messages through as they are, as the publish's are.
func TestBuildEmitter(t *testing.T) {
	type msg struct {
		t    iohost.AssetEventType
		text string
	}
	var got []msg
	emit := buildEmitter(func(t iohost.AssetEventType, text string) error {
		got = append(got, msg{t, text})
		return nil
	})
	if err := emit(iohost.AssetEventShellOpen, "docker build ."); err != nil {
		t.Fatal(err)
	}
	if want := []msg{{iohost.AssetEventDebug, "shell_open"}}; !slices.Equal(got, want) {
		t.Errorf("messages = %v, want %v", got, want)
	}
	stop := errors.New("stop")
	if err := buildEmitter(func(iohost.AssetEventType, string) error { return stop })(iohost.AssetEventDebug, "x"); err != stop {
		t.Errorf("error = %v, want the emitter's", err)
	}
}

// The messages of a build and a publish: the build's docker messages carry only their event type (H.3-D9), the publish's their command lines and output; logging in and docker inspect send nothing, as upstream ignores them.
func TestImageMessages(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	newFakeDocker(t, "docker", `inspect*) echo inspected; exit 1;;
login*) echo 'Login Succeeded';;
build*) echo step 1;;
push*) echo pushed;;`)
	en := e.simpleImage()
	en.StackName = "Stack"
	e.buildAndPublish(t, en)
	want := []string{
		"Stack: start: Building theAsset",
		"Stack: check: Check " + imageURI,
		"Stack: debug: debug",
		"Stack: build: Building Docker image at " + filepath.Join(e.dir, "dockerdir"),
		"Stack: debug: shell_open",
		"Stack: debug: shell_stdout",
		"Stack: debug: shell_open",
		"Stack: success: Built theAsset",
		"Stack: start: Publishing theAsset:theDestination",
		"Stack: upload: Push " + imageURI,
		"Stack: shell_open: docker push " + imageURI,
		"Stack: shell_stdout: pushed",
		"Stack: success: Published theAsset:theDestination",
	}
	if got := e.texts(); !slices.Equal(got, want) {
		t.Errorf("messages:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The publish's own login sends its message with its text.
func TestImagePublishLoginMessage(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	newFakeDocker(t, "docker", "")
	e.publish(t, e.simpleImage(), PublishOptions{})
	e.wantText(t, "debug: Fetching ECR authorization token")
	e.wantText(t, "shell_open: docker push "+imageURI)
}

// TestMissingRepositoryAccount pins H.3-D9's mirrored error: a missing repository's error names the base credentials' account, though the destination is in the stack's account, 22222, reached through its role.
// The fix names 22222.
func TestMissingRepositoryAccount(t *testing.T) {
	e := newEnv(t)
	crossRole := "arn:aws:iam::22222:role/image-publishing"
	e.f.RegisterRole("22222", crossRole, account)
	e.f.OnError("DescribeRepositories", http.StatusBadRequest, `{"__type": "RepositoryNotFoundException", "message": "no"}`)
	newFakeDocker(t, "docker", "")
	en := e.simpleImage()
	en.Env = cloudassembly.MakeEnvironment("22222", region)
	en.Asset.(*cloudassembly.DockerImageAssetEntry).Destination.AssumeRoleARN = crossRole
	wantPublishError(t, e.p.Publish(t.Context(), en, PublishOptions{}), "No ECR repository named 'repo' in account 11111. Is this account bootstrapped?")
	if got, err := e.p.missingRepositoryAccount(t.Context()); got != account || err != nil {
		t.Errorf("missingRepositoryAccount = %q, %v, want %s", got, err, account)
	}

	// With no default account, it is upstream's placeholder.
	e = newEnv(t)
	e.f.OnError("GetCallerIdentity", http.StatusForbidden, `<ErrorResponse><Error><Code>AccessDenied</Code><Message>no</Message></Error></ErrorResponse>`)
	if got, err := e.p.missingRepositoryAccount(t.Context()); got != "<unknown account>" || err != nil {
		t.Errorf("missingRepositoryAccount = %q, %v, want <unknown account>", got, err)
	}
	e.rec.Err = errors.New("host is gone")
	if _, err := e.p.missingRepositoryAccount(t.Context()); !errors.Is(err, e.rec.Err) {
		t.Errorf("missingRepositoryAccount = %v, want the host's error", err)
	} else if _, ok := errors.AsType[notifyError](err); !ok {
		t.Errorf("missingRepositoryAccount = %#v, want the host's error marked as such, to fail the action", err)
	}
}

// A repository ECR lists nothing for is missing too.
func TestMissingRepositoryEmptyList(t *testing.T) {
	e := newEnv(t)
	e.f.On("DescribeRepositories", `{"repositories": []}`)
	newFakeDocker(t, "docker", "")
	err := e.p.Build(t.Context(), e.simpleImage())
	if err == nil || !strings.Contains(err.Error(), "No ECR repository named 'repo' in account 11111. Is this account bootstrapped?") {
		t.Errorf("Build = %v", err)
	}
}

// Any other error looking up the repository or the image fails.
func TestImageLookupErrors(t *testing.T) {
	for _, op := range []string{"DescribeRepositories", "DescribeImages"} {
		e := newEnv(t)
		e.ecrOK()
		e.f.OnError(op, http.StatusBadRequest, `{"__type": "AccessDeniedException", "message": "denied by policy"}`)
		newFakeDocker(t, "docker", "")
		wantPublishError(t, e.p.Publish(t.Context(), e.simpleImage(), PublishOptions{}), "denied by policy")
		e.wantText(t, "fail: denied by policy")
	}
}

// From upstream's isPublished: whether the destination has the image, a failure counting as not published after a debug message; the check is shared with the publish that follows.
func TestImageIsPublished(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	newFakeDocker(t, "docker", "")
	en := e.simpleImage()
	if ok, err := e.p.IsPublished(t.Context(), en, false); ok || err != nil {
		t.Errorf("IsPublished = %v, %v, want false", ok, err)
	}
	e.publish(t, en, PublishOptions{})
	if n := len(e.f.CallsTo("DescribeImages")); n != 1 {
		t.Errorf("%d DescribeImages calls, want 1", n)
	}

	e = newEnv(t)
	e.ecrOK()
	e.f.On("DescribeImages", `{}`)
	if ok, err := e.p.IsPublished(t.Context(), en, false); !ok || err != nil {
		t.Errorf("IsPublished = %v, %v, want true", ok, err)
	}

	e = newEnv(t)
	e.f.OnError("DescribeRepositories", http.StatusBadRequest, `{"__type": "AccessDeniedException", "message": "denied by policy"}`)
	if ok, err := e.p.IsPublished(t.Context(), en, false); ok || err != nil {
		t.Errorf("IsPublished = %v, %v, want false", ok, err)
	}
	if got, want := e.texts(), []string{"debug: denied by policy"}; !slices.Equal(got, want) {
		t.Errorf("messages = %q, want %q", got, want)
	}
}

// A host that fails to take a message fails IsPublished, Build and Publish with its error alone.
func TestImageHostFailure(t *testing.T) {
	hostErr := errors.New("host is gone")
	fail := func(e *testEnv, op, body string, status int) {
		e.f.Handle(op, func(awsfake.Call) awsfake.Response {
			e.rec.Err = hostErr
			return awsfake.Response{Status: status, Body: body}
		})
		e.f.On(op)
	}
	newFakeDocker(t, "docker", "")

	e := newEnv(t)
	e.ecrOK()
	fail(e, "DescribeRepositories", `{"repositories": [{"repositoryUri": "`+repoURI+`"}]}`, http.StatusOK)
	if _, err := e.p.IsPublished(t.Context(), e.simpleImage(), false); err != hostErr {
		t.Errorf("IsPublished = %v, want the host's error", err)
	}
	if got := e.texts(); len(got) != 1 {
		t.Errorf("messages = %q, want only the check the host failed on", got)
	}

	e = newEnv(t)
	e.ecrOK()
	fail(e, "DescribeImages", notFoundBody, http.StatusBadRequest)
	if err := e.p.Build(t.Context(), e.simpleImage()); err != hostErr {
		t.Errorf("Build = %v, want the host's error alone", err)
	}
	for _, text := range e.texts() {
		if strings.HasPrefix(text, "fail:") {
			t.Errorf("Build sent %q after the host failed", text)
		}
	}

	e = newEnv(t)
	e.ecrOK()
	fail(e, "DescribeImages", notFoundBody, http.StatusBadRequest)
	if err := e.p.Publish(t.Context(), e.simpleImage(), PublishOptions{}); err != hostErr {
		t.Errorf("Publish = %v, want the host's error alone", err)
	}
	for _, text := range e.texts() {
		if strings.HasPrefix(text, "fail:") {
			t.Errorf("Publish sent %q after the host failed", text)
		}
	}
}

// What upstream keeps per handler is kept per manifest, environment, asset and destination.
func TestImageKey(t *testing.T) {
	base := Entry{Manifest: "m", Env: cloudassembly.MakeEnvironment("1", "r"), Asset: &cloudassembly.DockerImageAssetEntry{ID: cloudassembly.AssetDestinationID{AssetID: "a", DestinationID: "d"}}}
	variants := []func(*Entry){
		func(e *Entry) { e.Manifest = "other" },
		func(e *Entry) { e.Env.Account = "2" },
		func(e *Entry) { e.Env.Region = "s" },
		func(e *Entry) { e.Manifest, e.Env.Account = "m1", "" },
		func(e *Entry) { e.Asset.(*cloudassembly.DockerImageAssetEntry).ID.AssetID = "b" },
		func(e *Entry) { e.Asset.(*cloudassembly.DockerImageAssetEntry).ID.DestinationID = "e" },
	}
	for i, vary := range variants {
		v := base
		a := *base.Asset.(*cloudassembly.DockerImageAssetEntry)
		v.Asset = &a
		vary(&v)
		if imageKey(v) == imageKey(base) {
			t.Errorf("variant %d has the base's key %q", i, imageKey(base))
		}
	}
	same := base
	same.StackName, same.Dir = "S", "/elsewhere"
	if imageKey(same) != imageKey(base) {
		t.Error("the stack name or directory changed the key")
	}
}

// An empty executable counts as one, as an empty array is true in JavaScript, and fails to run.
func TestImageEmptyExecutable(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	fake := newFakeDocker(t, "docker", "")
	err := e.p.Build(t.Context(), e.image("theAsset", cloudassembly.DockerImageSource{Directory: "dockerdir", Executable: []string{}}, imageDest()))
	if err == nil || !strings.Contains(err.Error(), "run() requires a non-empty argv") {
		t.Errorf("Build = %v, want the empty executable's failure", err)
	}
	fake.wantCommandLines(t, "docker login --username user --password-stdin proxy.com")
}

// A source with neither a directory nor an executable fails, with upstream's error.
func TestImageNoDirectory(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	newFakeDocker(t, "docker", "inspect*) exit 1;;")
	err := e.p.Build(t.Context(), e.image("theAsset", cloudassembly.DockerImageSource{Platform: "linux/arm64"}, imageDest()))
	if err == nil || !strings.Contains(err.Error(), `'directory' is expected in the DockerImage asset source, got: {"platform":"linux/arm64"}`) {
		t.Errorf("Build = %v", err)
	}
}

// TestImageExecutableIgnored pins H.3-D5's mirrored executable: nothing about the command is sent, and an empty standard output is the image's name, so the failure comes from docker tag.
// The fix sends the command line and its standard error, and fails naming the command when it prints no image name.
func TestImageExecutableIgnored(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	fake := newFakeDocker(t, "docker", `tag*) echo 'invalid reference format' >&2; exit 1;;`)
	fake.add(t, "sometool", "*) echo progress >&2;;")
	en := e.image("theExternalAsset", cloudassembly.DockerImageSource{Executable: []string{"sometool", "an arg"}}, imageDest())
	err := e.p.Build(t.Context(), en)
	if err == nil || !strings.Contains(err.Error(), "docker tag '' "+imageURI+" exited with error code 1: invalid reference format") {
		t.Errorf("Build = %v, want docker tag's failure", err)
	}
	for _, text := range e.texts() {
		if strings.Contains(text, "progress") || strings.Contains(text, "sometool 'an arg'") {
			t.Errorf("message %q is about the executable", text)
		}
	}
	e.wantText(t, "build: Building Docker image using command 'sometool,an arg'")

	// Its environment is the docker CLI's.
	e = newEnv(t)
	e.ecrOK()
	out := filepath.Join(t.TempDir(), "env")
	fake.add(t, "sometool", `*) echo "$FROM_CALLER" > '`+out+`'; echo image;;`)
	e.p.docker.Env = append(os.Environ(), "FROM_CALLER=yes")
	if got, err := e.p.runImageExecutable(t.Context(), en, []string{"sometool"}); got != "image" || err != nil {
		t.Errorf("runImageExecutable = %q, %v", got, err)
	}
	if b, _ := os.ReadFile(out); string(b) != "yes\n" {
		t.Errorf("the executable saw FROM_CALLER=%q", b)
	}
}

// TestExecutableMessage pins H.3-D9's mirrored executable message, which joins the argv with commas.
// The fix renders it as a command line.
func TestExecutableMessage(t *testing.T) {
	if got, want := executableMessage([]string{"tool", "an arg"}), "Building Docker image using command 'tool,an arg'"; got != want {
		t.Errorf("executableMessage = %q, want %q", got, want)
	}
}

// Cancelling a build kills the docker CLI and everything it started, returns the cancellation, and tags nothing (G.10).
func TestImageBuildCancelled(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	dir := t.TempDir()
	started, late := filepath.Join(dir, "started"), filepath.Join(dir, "late")
	fake := newFakeDocker(t, "docker", `inspect*) exit 1;;
build*) (sleep 1; echo late > '`+late+`') & touch '`+started+`'; wait;;`)
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for {
			if _, err := os.Stat(started); err == nil {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	start := time.Now()
	err := e.p.Build(ctx, e.simpleImage())
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Build = %v, want the cancellation", err)
	}
	if d := time.Since(start); d > 900*time.Millisecond {
		t.Errorf("Build took %v", d)
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(late); err == nil {
		t.Error("a process the build started ran on after cancellation")
	}
	for _, l := range fake.commandLines(t) {
		if strings.HasPrefix(l, "docker tag") {
			t.Errorf("tagged after cancellation: %q", l)
		}
	}
}

// The docker CLI and the build get the environment given, the build with BUILDX_NO_DEFAULT_ATTESTATIONS=1 added (H.3-D2).
func TestImageEnvironment(t *testing.T) {
	e := newEnv(t)
	e.ecrOK()
	out := filepath.Join(t.TempDir(), "env")
	newFakeDocker(t, "docker", `inspect*) exit 1;;
build*) echo "$FROM_CALLER $BUILDX_NO_DEFAULT_ATTESTATIONS" >> '`+out+`';;
push*) echo "$FROM_CALLER ${BUILDX_NO_DEFAULT_ATTESTATIONS:-unset}" >> '`+out+`';;`)
	e.p.docker.Env = append(os.Environ(), "FROM_CALLER=yes")
	e.buildAndPublish(t, e.simpleImage())
	if b, _ := os.ReadFile(out); string(b) != "yes 1\nyes unset\n" {
		t.Errorf("the build and push saw %q", b)
	}
}

func TestDockerCommand(t *testing.T) {
	for _, tc := range []struct {
		env  []string
		want string
	}{
		{nil, "docker"},
		{[]string{"HOME=/h", "CDK_DOCKER=finch"}, "finch"},
		{[]string{"CDK_DOCKER="}, ""},
		{[]string{"CDK_DOCKERX=podman"}, "docker"},
		{[]string{"CDK_DOCKER=podman", "CDK_DOCKER=finch"}, "finch"},
	} {
		if got := DockerCommand(tc.env); got != tc.want {
			t.Errorf("DockerCommand(%q) = %q, want %q", tc.env, got, tc.want)
		}
	}
}
