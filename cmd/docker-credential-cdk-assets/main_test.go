package main

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// runAsHelper, set in a test binary's environment, makes it run as the helper rather than run its tests, so that the tests run the real main in a process of its own, as docker does.
const runAsHelper = "DOCKER_CREDENTIAL_CDK_ASSETS_RUN_AS_HELPER"

func TestMain(m *testing.M) {
	if os.Getenv(runAsHelper) == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// result is what a run of the helper did.
type result struct {
	stdout, stderr string
	code           int
}

// runHelper runs the helper with args and stdin, in an environment holding env and nothing from the test's own but PATH, so that the AWS SDK finds no credentials, region or endpoint but those given.
func runHelper(t *testing.T, env []string, stdin string, args ...string) result {
	t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append([]string{runAsHelper + "=1", "PATH=" + os.Getenv("PATH")}, env...)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return result{stdout: stdout.String(), stderr: stderr.String(), code: cmd.ProcessState.ExitCode()}
}

// fakeEnv returns an environment whose AWS calls go to f with the base credentials, and whose credentials file is credsFile.
func fakeEnv(t *testing.T, f *fakeAWS, credsFile string) []string {
	dir := t.TempDir()
	return []string{
		"CDK_DOCKER_CREDS_FILE=" + credsFile,
		"HOME=" + dir,
		"AWS_CONFIG_FILE=" + filepath.Join(dir, "no-config"),
		"AWS_SHARED_CREDENTIALS_FILE=" + filepath.Join(dir, "no-credentials"),
		"AWS_EC2_METADATA_DISABLED=true",
		"AWS_ENDPOINT_URL=" + f.url,
		"AWS_REGION=eu-west-1",
		"AWS_ACCESS_KEY_ID=" + baseKeyID,
		"AWS_SECRET_ACCESS_KEY=base-secret",
	}
}

const testFile = `{"version": "1.0", "domainCredentials": {
	"secret.example.com": {"secretsManagerSecretId": "mySecret"},
	"ecrwithrole.example.com": {"ecrRepository": true, "assumeRoleArn": "arn:aws:iam::0123456789012:role/my-role"}
}}`

func TestGet(t *testing.T) {
	f := newFakeAWS(t)
	got := runHelper(t, fakeEnv(t, f, writeFile(t, testFile)), "secret.example.com\n", "get")
	want := result{stdout: `{"Username":"secretUser","Secret":"secretPass"}`}
	if got != want {
		t.Errorf("get = %+v, want %+v", got, want)
	}
	checkUserAgents(t, f, 1)
}

// checkUserAgents fails t unless f received n calls, each with cdk-assets in its user agent, as upstream's calls have.
func checkUserAgents(t *testing.T, f *fakeAWS, n int) {
	t.Helper()
	agents := f.userAgents()
	if len(agents) != n {
		t.Errorf("%d calls, want %d", len(agents), n)
	}
	for _, a := range agents {
		if !slices.Contains(strings.Fields(a), "cdk-assets") {
			t.Errorf("user agent %q, want it to hold cdk-assets", a)
		}
	}
}

// The helper's AWS calls, the role's included, use the endpoint, region and credentials of its environment.
func TestGetWithRoleFromEnvironment(t *testing.T) {
	f := newFakeAWS(t)
	f.setAuthToken(authorizationToken("QVdTOnRva2Vu")) // AWS:token
	got := runHelper(t, fakeEnv(t, f, writeFile(t, testFile)), "https://ecrwithrole.example.com", "get")
	want := result{stdout: `{"Username":"AWS","Secret":"token"}`}
	if got != want {
		t.Errorf("get = %+v, want %+v", got, want)
	}
	var ops []string
	for _, c := range f.recorded() {
		ops = append(ops, c.op+" signed by "+c.keyID)
	}
	if got, want := strings.Join(ops, ", "), "AssumeRole signed by "+baseKeyID+", GetAuthorizationToken signed by "+assumedKeyID; got != want {
		t.Errorf("AWS calls = %s, want %s", got, want)
	}
	checkUserAgents(t, f, 2)
}

// Docker's other commands do nothing: they read neither the file, which here doesn't exist, nor stdin, and make no AWS calls.
func TestOtherCommands(t *testing.T) {
	f := newFakeAWS(t)
	env := fakeEnv(t, f, filepath.Join(t.TempDir(), "missing.json"))
	for _, args := range [][]string{nil, {"store"}, {"erase"}, {"list"}, {"version"}, {"get", "extra"}} {
		if got := runHelper(t, env, "secret.example.com\n", args...); got != (result{}) {
			t.Errorf("command %q = %+v, want an empty success", args, got)
		}
	}
	if calls := f.recorded(); len(calls) != 0 {
		t.Errorf("AWS calls = %+v, want none", calls)
	}
}

func TestGetErrors(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.json")
	tests := []struct {
		name      string
		credsFile string
		stdin     string
		wantErr   string
	}{
		{
			name:      "missing file",
			credsFile: missing,
			stdin:     "secret.example.com",
			wantErr:   "unable to find CDK Docker credentials at: " + missing,
		},
		{
			name:      "unknown domain",
			credsFile: writeFile(t, testFile),
			stdin:     "unknown.example.com",
			wantErr:   "unknown domain unknown.example.com",
		},
		{
			name:      "secret without the fields",
			credsFile: writeFile(t, `{"domainCredentials": {"other.example.com": {"secretsManagerSecretId": "mySecret", "secretsUsernameField": "name"}}}`),
			stdin:     "other.example.com",
			wantErr:   `malformed secret string ("name" or "secret" field missing)`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := runHelper(t, fakeEnv(t, newFakeAWS(t), tt.credsFile), tt.stdin, "get")
			want := result{stderr: "docker-credential-cdk-assets: " + tt.wantErr + "\n", code: 1}
			if got != want {
				t.Errorf("get = %+v, want %+v", got, want)
			}
		})
	}
}

// An AWS configuration the SDK can't load, here a profile that doesn't exist, fails before any AWS call.
func TestGetAWSConfigError(t *testing.T) {
	f := newFakeAWS(t)
	env := append(fakeEnv(t, f, writeFile(t, testFile)), "AWS_PROFILE=no-such-profile")
	got := runHelper(t, env, "secret.example.com", "get")
	if got.code != 1 || got.stdout != "" || !strings.Contains(got.stderr, "no-such-profile") {
		t.Errorf("get = %+v, want status 1, nothing on stdout, and an error naming the profile", got)
	}
	if calls := f.recorded(); len(calls) != 0 {
		t.Errorf("AWS calls = %+v, want none", calls)
	}
}

func TestRunStdinError(t *testing.T) {
	t.Setenv("CDK_DOCKER_CREDS_FILE", writeFile(t, testFile))
	readErr := errors.New("read failed")
	var stdout bytes.Buffer
	if err := run(t.Context(), []string{"get"}, errReader{readErr}, &stdout); !errors.Is(err, readErr) {
		t.Errorf("run() error = %v, want %v", err, readErr)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want nothing", stdout.String())
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// TestRealAccount is the real-account step of part 1 of H.4 (issue #65): the helper's get against a real secret, and against a real ECR registry through a role, with the credentials and region of the test's environment.
// It is opt in, and ./walle check never runs it; see docs/getting-started/development.md.
//
//   - DOCKER_CREDENTIAL_TEST_SECRET_ID names a secret whose string is a JSON object with a registry's login in its username and secret fields.
//   - DOCKER_CREDENTIAL_TEST_ECR_ROLE_ARN names a role, in a second account, that the environment's credentials can assume and that may call ecr:GetAuthorizationToken.
func TestRealAccount(t *testing.T) {
	tests := []struct {
		name   string
		envVar string
		source func(string) map[string]any
	}{
		{"secret", "DOCKER_CREDENTIAL_TEST_SECRET_ID", func(id string) map[string]any { return map[string]any{"secretsManagerSecretId": id} }},
		{"ECR through a role", "DOCKER_CREDENTIAL_TEST_ECR_ROLE_ARN", func(arn string) map[string]any { return map[string]any{"ecrRepository": true, "assumeRoleArn": arn} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			value := os.Getenv(tt.envVar)
			if value == "" {
				t.Skipf("set %s to run against a real account", tt.envVar)
			}
			b, err := json.Marshal(map[string]any{"version": "1.0", "domainCredentials": map[string]any{"integ.test.domain": tt.source(value)}})
			if err != nil {
				t.Fatal(err)
			}
			env := append(os.Environ(), "CDK_DOCKER_CREDS_FILE="+writeFile(t, string(b)))
			got := runHelper(t, env, "integ.test.domain\n", "get")
			if got.code != 0 || got.stderr != "" {
				t.Fatalf("get failed with status %d: %s", got.code, got.stderr)
			}
			var l struct{ Username, Secret string }
			if err := json.Unmarshal([]byte(got.stdout), &l); err != nil {
				t.Fatalf("get wrote %d bytes that aren't a login: %v", len(got.stdout), err)
			}
			if l.Username == "" || l.Secret == "" {
				t.Errorf("get wrote a login with an empty user (%t) or secret (%t)", l.Username == "", l.Secret == "")
			}
		})
	}
}
