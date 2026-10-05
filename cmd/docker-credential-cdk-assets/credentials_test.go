package main

import (
	"encoding/base64"
	"encoding/json/v2"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const roleARN = "arn:aws:iam::0123456789012:role/my-role"

// Ported from upstream's test/private/docker-credentials.test.ts, cdkCredentialsConfigFile: "Can be overridden by CDK_DOCKER_CREDS_FILE".
func TestCredentialsPathFromEnvironment(t *testing.T) {
	const credsFile = "/tmp/insertfilenamehere_cdk_config.json"
	t.Setenv("CDK_DOCKER_CREDS_FILE", credsFile)
	if got := credentialsPath(); got != credsFile {
		t.Errorf("credentialsPath() = %q, want %q", got, credsFile)
	}
}

func TestCredentialsPathFromEmptyEnvironment(t *testing.T) {
	t.Setenv("CDK_DOCKER_CREDS_FILE", "")
	if got := credentialsPath(); got != "" {
		t.Errorf("credentialsPath() = %q, want the empty path the variable holds", got)
	}
}

// Ported from upstream's cdkCredentialsConfigFile: "Uses homedir if no process env is set".
func TestCredentialsPathFromHomeDirectory(t *testing.T) {
	t.Setenv("CDK_DOCKER_CREDS_FILE", "")
	os.Unsetenv("CDK_DOCKER_CREDS_FILE")
	t.Setenv("HOME", t.TempDir())
	u, err := user.Current()
	if err != nil {
		t.Skipf("the current user isn't in the user database: %v", err)
	}
	want := filepath.Join(u.HomeDir, ".cdk", "cdk-docker-creds.json")
	if got := credentialsPath(); got != want {
		t.Errorf("credentialsPath() = %q, want %q, under the user database's home directory rather than $HOME", got, want)
	}
}

// When the user isn't in the user database, the home directory is $HOME, fixing upstream's helper, whose os.userInfo throws there (H.4 part 1, approved on #65).
func TestHomeDirFrom(t *testing.T) {
	found := func() (*user.User, error) { return &user.User{HomeDir: "/home/from-database"}, nil }
	missing := func() (*user.User, error) { return nil, user.UnknownUserIdError(4242) }
	t.Run("user in the database", func(t *testing.T) {
		t.Setenv("HOME", "/home/from-env")
		if got, want := homeDirFrom(found), "/home/from-database"; got != want {
			t.Errorf("homeDirFrom() = %q, want %q, the user database's rather than $HOME, as upstream's", got, want)
		}
	})
	t.Run("user not in the database", func(t *testing.T) {
		t.Setenv("HOME", "/home/from-env")
		if got, want := homeDirFrom(missing), "/home/from-env"; got != want {
			t.Errorf("homeDirFrom() = %q, want %q, $HOME, where upstream's helper fails", got, want)
		}
	})
	t.Run("user not in the database and no HOME", func(t *testing.T) {
		t.Setenv("HOME", "")
		os.Unsetenv("HOME")
		got := homeDirFrom(missing)
		if got != "" {
			t.Errorf("homeDirFrom() = %q, want empty", got)
		}
		if got, want := defaultCredentialsPath(got), filepath.Join("/", ".cdk", "cdk-docker-creds.json"); got != want {
			t.Errorf("defaultCredentialsPath() = %q, want %q", got, want)
		}
	})
}

func TestDefaultCredentialsPath(t *testing.T) {
	tests := []struct {
		home string
		want string
	}{
		{home: "/home/me", want: filepath.Join("/home/me", ".cdk", "cdk-docker-creds.json")},
		{home: " /home/me\n", want: filepath.Join("/home/me", ".cdk", "cdk-docker-creds.json")},
		{home: "", want: filepath.Join("/", ".cdk", "cdk-docker-creds.json")},
		{home: " \t", want: filepath.Join("/", ".cdk", "cdk-docker-creds.json")},
	}
	for _, tt := range tests {
		if got := defaultCredentialsPath(tt.home); got != tt.want {
			t.Errorf("defaultCredentialsPath(%q) = %q, want %q", tt.home, got, tt.want)
		}
	}
}

// Ported from upstream's cdkCredentialsConfig: "returns undefined if no config exists".
func TestReadConfigMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "does", "not", "exist", "config.json")
	_, err := readConfig(path)
	if want := "unable to find CDK Docker credentials at: " + path; err == nil || err.Error() != want {
		t.Errorf("readConfig() error = %v, want %q", err, want)
	}
}

// Ported from upstream's cdkCredentialsConfig: "returns parsed config if it exists".
// Upstream's test gives ecrRepository a repository ARN, which, being truthy, means true.
func TestReadConfig(t *testing.T) {
	path := writeFile(t, `{
		"version": "0.1",
		"domainCredentials": {
			"test1.example.com": {"secretsManagerSecretId": "mySecret"},
			"test2.example.com": {"ecrRepository": "arn:aws:ecr:bar"},
			"test3.example.com": {"secretsManagerSecretId": "s", "secretsUsernameField": "u", "secretsPasswordField": "p", "assumeRoleArn": "arn:role"}
		}
	}`)
	got, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	want := credentialsConfig{DomainCredentials: map[string]domainSource{
		"test1.example.com": {SecretsManagerSecretID: "mySecret"},
		"test2.example.com": {ECRRepository: true},
		"test3.example.com": {SecretsManagerSecretID: "s", SecretsUsernameField: new("u"), SecretsPasswordField: new("p"), AssumeRoleARN: "arn:role"},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("readConfig() = %+v, want %+v", got, want)
	}
}

// The version is read by neither helper, so a number there is no error.
func TestReadConfigAnyVersion(t *testing.T) {
	if _, err := readConfig(writeFile(t, `{"version": 1, "domainCredentials": {}}`)); err != nil {
		t.Errorf("readConfig() error = %v, want none", err)
	}
}

// A malformed file fails as a missing one does, as upstream's.
func TestReadConfigMalformed(t *testing.T) {
	for _, content := range []string{`{"domainCredentials": `, `{"domainCredentials": {"d": {"ecrRepository": tru}}}`} {
		path := writeFile(t, content)
		_, err := readConfig(path)
		if want := "unable to find CDK Docker credentials at: " + path; err == nil || err.Error() != want {
			t.Errorf("readConfig(%s) error = %v, want %q", content, err, want)
		}
	}
}

// A name given twice has its last value, as JavaScript's JSON.parse gives it.
func TestReadConfigDuplicateNames(t *testing.T) {
	got, err := readConfig(writeFile(t, `{"domainCredentials": {"d": {"secretsManagerSecretId": "first", "ecrRepository": {"a": 1, "a": 2}, "secretsManagerSecretId": "last"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := (domainSource{SecretsManagerSecretID: "last", ECRRepository: true}); !reflect.DeepEqual(got.DomainCredentials["d"], want) {
		t.Errorf("readConfig() = %+v, want %+v", got.DomainCredentials["d"], want)
	}
}

func TestTruthy(t *testing.T) {
	tests := []struct {
		json string
		want truthy
	}{
		{`true`, true},
		{`false`, false},
		{`"arn:aws:ecr:bar"`, true},
		{`""`, false},
		{`1`, true},
		{`-1`, true},
		{`0`, false},
		{`0.0`, false},
		{`-0`, false},
		{`1e-400`, false},
		{`1e400`, true},
		{`"0"`, true},
		{`null`, false},
		{`{}`, true},
		{`[]`, true},
	}
	for _, tt := range tests {
		var c credentialsConfig
		if err := json.Unmarshal([]byte(`{"domainCredentials": {"d": {"ecrRepository": `+tt.json+`}}}`), &c); err != nil {
			t.Errorf("ecrRepository %s: %v", tt.json, err)
			continue
		}
		if got := c.DomainCredentials["d"].ECRRepository; got != tt.want {
			t.Errorf("ecrRepository %s = %v, want %v", tt.json, got, tt.want)
		}
	}
}

// JavaScript's undefined, a field that isn't there, is false.
func TestIsTruthyNoValue(t *testing.T) {
	if isTruthy(nil) {
		t.Error("isTruthy(nil) = true, want false")
	}
}

// testConfig is upstream's fetchDockerLoginCredentials test configuration, with domains added for the cases upstream doesn't test.
var testConfig = credentialsConfig{DomainCredentials: map[string]domainSource{
	"misconfigured.example.com":          {},
	"secret.example.com":                 {SecretsManagerSecretID: "mySecret"},
	"secretwithrole.example.com":         {SecretsManagerSecretID: "mySecret", AssumeRoleARN: roleARN},
	"secretwithcustomfields.example.com": {SecretsManagerSecretID: "mySecret", SecretsUsernameField: new("name"), SecretsPasswordField: new("apiKey"), AssumeRoleARN: roleARN},
	"emptyfields.example.com":            {SecretsManagerSecretID: "mySecret", SecretsUsernameField: new(""), SecretsPasswordField: new("")},
	"ecr.example.com":                    {ECRRepository: true},
	"ecrwithrole.example.com":            {ECRRepository: true, AssumeRoleARN: roleARN},
	"https://byaddress.example.com/v1/":  {SecretsManagerSecretID: "byAddress"},
	"[::1]":                              {SecretsManagerSecretID: "ipv6"},
}}

func TestFetch(t *testing.T) {
	secretCall := func(keyID, id string) call {
		return call{op: "GetSecretValue", keyID: keyID, input: map[string]string{"SecretId": id}}
	}
	tokenCall := func(keyID string) call {
		return call{op: "GetAuthorizationToken", keyID: keyID, input: map[string]string{}}
	}
	assumeCall := call{op: "AssumeRole", keyID: baseKeyID, input: map[string]string{"RoleArn": roleARN, "RoleSessionName": sessionName()}}
	encode := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	const (
		userPass = `{"Username":"secretUser","Secret":"secretPass"}`
		fooBar   = `{"Username":"myFoo","Secret":"myBar"}`
		noFields = `malformed secret string ("username" or "secret" field missing)`
	)

	tests := []struct {
		name      string
		address   string
		secret    *response
		authToken *response
		want      string // the login, as JSON
		wantErr   string // the error's text, or with a leading *, a part of it
		wantCalls []call
	}{
		{
			name:    "throws on unknown domain",
			address: "unknowndomain.example.com",
			wantErr: "unknown domain unknowndomain.example.com",
		},
		{
			name:    "unknown domain names the hostname",
			address: "https://unknowndomain.example.com:5000/v1/",
			wantErr: "unknown domain unknowndomain.example.com",
		},
		{
			name:    "throws on misconfigured domain (no ECR or SM)",
			address: "misconfigured.example.com",
			wantErr: "unknown credential type: no secret ID or ECR repo",
		},
		{
			name:      "does not throw on correctly configured raw domain",
			address:   "https://secret.example.com/v1/",
			want:      userPass,
			wantCalls: []call{secretCall(baseKeyID, "mySecret")},
		},
		{
			name:      "SecretsManager returns the credentials successfully if configured correctly - domain",
			address:   "secret.example.com",
			want:      userPass,
			wantCalls: []call{secretCall(baseKeyID, "mySecret")},
		},
		{
			name:      "SecretsManager returns the credentials successfully if configured correctly - raw domain",
			address:   "https://secret.example.com",
			want:      userPass,
			wantCalls: []call{secretCall(baseKeyID, "mySecret")},
		},
		{
			name:      "SecretsManager supports assuming a role",
			address:   "secretwithrole.example.com",
			want:      userPass,
			wantCalls: []call{assumeCall, secretCall(assumedKeyID, "mySecret")},
		},
		{
			name:      "SecretsManager supports configuring the secret fields",
			address:   "secretwithcustomfields.example.com",
			secret:    new(secretString(`{"name":"secretUser","apiKey":"01234567"}`)),
			want:      `{"Username":"secretUser","Secret":"01234567"}`,
			wantCalls: []call{assumeCall, secretCall(assumedKeyID, "mySecret")},
		},
		{
			name:      "SecretsManager throws when SecretsManager returns an error",
			address:   "secret.example.com",
			secret:    new(awsError("ResourceNotFoundException", "Secrets Manager can't find the specified secret.")),
			wantErr:   "*Secrets Manager can't find the specified secret.",
			wantCalls: []call{secretCall(baseKeyID, "mySecret")},
		},
		{
			name:      "SecretsManager throws when secret does not have the correct fields - key/value",
			address:   "secret.example.com",
			secret:    new(secretString(`{"principal":"foo","credential":"bar"}`)),
			wantErr:   noFields,
			wantCalls: []call{secretCall(baseKeyID, "mySecret")},
		},
		{
			name:      "SecretsManager throws when secret does not have the correct fields - plaintext",
			address:   "secret.example.com",
			secret:    new(secretString(`"myAPIKey"`)),
			wantErr:   noFields,
			wantCalls: []call{secretCall(baseKeyID, "mySecret")},
		},
		{
			name:      "SecretsManager secret that isn't JSON",
			address:   "secret.example.com",
			secret:    new(secretString(`myAPIKey`)),
			wantErr:   "*invalid character 'm' at start of value",
			wantCalls: []call{secretCall(baseKeyID, "mySecret")},
		},
		{
			name:      "SecretsManager secret that is truncated JSON",
			address:   "secret.example.com",
			secret:    new(secretString(`{"username":"secretUser","secret":"secretPass",`)),
			wantErr:   "*unexpected EOF",
			wantCalls: []call{secretCall(baseKeyID, "mySecret")},
		},
		{
			name:      "SecretsManager secret that is null",
			address:   "secret.example.com",
			secret:    new(secretString(`null`)),
			wantErr:   "cannot read properties of null (reading 'username')",
			wantCalls: []call{secretCall(baseKeyID, "mySecret")},
		},
		{
			name:      "SecretsManager secret that is an array",
			address:   "secret.example.com",
			secret:    new(secretString(`["secretUser","secretPass"]`)),
			wantErr:   noFields,
			wantCalls: []call{secretCall(baseKeyID, "mySecret")},
		},
		{
			name:      "SecretsManager secret whose fields aren't strings",
			address:   "secret.example.com",
			secret:    new(secretString(`{"username": 123, "secret": {"a" : [true, null]}}`)),
			want:      `{"Username":123,"Secret":{"a":[true,null]}}`,
			wantCalls: []call{secretCall(baseKeyID, "mySecret")},
		},
		{
			name:      "SecretsManager secret with a user of 0",
			address:   "secret.example.com",
			secret:    new(secretString(`{"username":0,"secret":"secretPass"}`)),
			wantErr:   noFields,
			wantCalls: []call{secretCall(baseKeyID, "mySecret")},
		},
		{
			name:      "SecretsManager secret with a secret of false",
			address:   "secret.example.com",
			secret:    new(secretString(`{"username":"secretUser","secret":false}`)),
			wantErr:   noFields,
			wantCalls: []call{secretCall(baseKeyID, "mySecret")},
		},
		{
			name:      "SecretsManager secret with a field twice",
			address:   "secret.example.com",
			secret:    new(secretString(`{"username":"first","secret":"secretPass","username":"secretUser"}`)),
			want:      userPass,
			wantCalls: []call{secretCall(baseKeyID, "mySecret")},
		},
		{
			name:      "SecretsManager fields named empty",
			address:   "emptyfields.example.com",
			secret:    new(secretString(`{"":"both","username":"secretUser","secret":"secretPass"}`)),
			want:      `{"Username":"both","Secret":"both"}`,
			wantCalls: []call{secretCall(baseKeyID, "mySecret")},
		},
		{
			name:      "SecretsManager fields named empty, missing",
			address:   "emptyfields.example.com",
			wantErr:   `malformed secret string ("" or "" field missing)`,
			wantCalls: []call{secretCall(baseKeyID, "mySecret")},
		},
		{
			name:      "SecretsManager secret with an empty user",
			address:   "secret.example.com",
			secret:    new(secretString(`{"username":"","secret":"secretPass"}`)),
			wantErr:   noFields,
			wantCalls: []call{secretCall(baseKeyID, "mySecret")},
		},
		{
			name:      "SecretsManager secret with an empty secret",
			address:   "secret.example.com",
			secret:    new(secretString(`{"username":"secretUser","secret":""}`)),
			wantErr:   noFields,
			wantCalls: []call{secretCall(baseKeyID, "mySecret")},
		},
		{
			name:      "SecretsManager secret with an empty string",
			address:   "secret.example.com",
			secret:    new(secretString(``)),
			wantErr:   "unable to fetch SecretString from secret: mySecret",
			wantCalls: []call{secretCall(baseKeyID, "mySecret")},
		},
		{
			name:      "SecretsManager secret with a binary value only",
			address:   "secret.example.com",
			secret:    &response{body: `{"Name":"mySecret","SecretBinary":"AAEC"}`},
			wantErr:   "unable to fetch SecretString from secret: mySecret",
			wantCalls: []call{secretCall(baseKeyID, "mySecret")},
		},
		{
			name:      "ECR getAuthorizationToken returns the credentials successfully",
			address:   "ecr.example.com",
			authToken: new(authorizationToken(encode("myFoo:myBar"))),
			want:      fooBar,
			wantCalls: []call{tokenCall(baseKeyID)},
		},
		{
			name:      "ECR getAuthorizationToken throws if ECR errors",
			address:   "ecr.example.com",
			authToken: new(awsError("ServerException", "uhoh")),
			wantErr:   "*uhoh",
			wantCalls: []call{tokenCall(baseKeyID)},
		},
		{
			name:      "ECR getAuthorizationToken supports assuming a role",
			address:   "ecrwithrole.example.com",
			authToken: new(authorizationToken(encode("myFoo:myBar"))),
			want:      fooBar,
			wantCalls: []call{assumeCall, tokenCall(assumedKeyID)},
		},
		{
			name:      "ECR getAuthorizationToken throws if ECR returns no authData",
			address:   "ecr.example.com",
			authToken: &response{body: `{"authorizationData":[]}`},
			wantErr:   "No authorization data received from ECR",
			wantCalls: []call{tokenCall(baseKeyID)},
		},
		{
			name:      "ECR getAuthorizationToken throws if ECR authData is in an incorrect format",
			address:   "ecr.example.com",
			authToken: new(authorizationToken("notabase64encodedstring")),
			wantErr:   "unexpected ECR authData format",
			wantCalls: []call{tokenCall(baseKeyID)},
		},
		// The fixed defect of decodeToken: upstream's lenient decoding returns {"Username":"myFoo","Secret":"myBar"} here.
		{
			name:      "ECR token that isn't valid base64 after its login",
			address:   "ecr.example.com",
			authToken: new(authorizationToken(encode("myFoo:myBar") + "!")),
			wantErr:   "unexpected ECR authData format",
			wantCalls: []call{tokenCall(baseKeyID)},
		},
		{
			name:      "ECR token without a colon",
			address:   "ecr.example.com",
			authToken: new(authorizationToken(encode("myFoomyBar"))),
			wantErr:   "unexpected ECR authData format",
			wantCalls: []call{tokenCall(baseKeyID)},
		},
		{
			name:      "ECR token without a user",
			address:   "ecr.example.com",
			authToken: new(authorizationToken(encode(":myBar"))),
			wantErr:   "unexpected ECR authData format",
			wantCalls: []call{tokenCall(baseKeyID)},
		},
		{
			name:      "ECR token without a secret",
			address:   "ecr.example.com",
			authToken: new(authorizationToken(encode("myFoo:"))),
			wantErr:   "unexpected ECR authData format",
			wantCalls: []call{tokenCall(baseKeyID)},
		},
		{
			name:      "ECR token with a second colon",
			address:   "ecr.example.com",
			authToken: new(authorizationToken(encode("myFoo:myBar:more"))),
			want:      fooBar,
			wantCalls: []call{tokenCall(baseKeyID)},
		},
		{
			name:      "address listed with its scheme, its hostname not",
			address:   "https://byaddress.example.com/v1/",
			want:      userPass,
			wantCalls: []call{secretCall(baseKeyID, "byAddress")},
		},
		{
			name:      "address listed with its scheme, given without it",
			address:   "byaddress.example.com/v1/",
			want:      userPass,
			wantCalls: []call{secretCall(baseKeyID, "byAddress")},
		},
		{
			name:    "address listed with its scheme, given with another path",
			address: "https://byaddress.example.com/v2/",
			wantErr: "unknown domain byaddress.example.com",
		},
		{
			name:      "hostname matched in lower case",
			address:   "HTTPS://Secret.EXAMPLE.com/v1/",
			want:      userPass,
			wantCalls: []call{secretCall(baseKeyID, "mySecret")},
		},
		{
			name:      "IPv6 hostname matched in brackets",
			address:   "[::1]:5000",
			want:      userPass,
			wantCalls: []call{secretCall(baseKeyID, "ipv6")},
		},
		{
			name:    "address that isn't a URL",
			address: "https://exa mple.com",
			wantErr: "*invalid character",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeAWS(t)
			if tt.secret != nil {
				f.setSecret(*tt.secret)
			}
			if tt.authToken != nil {
				f.setAuthToken(*tt.authToken)
			}
			got, err := fetch(t.Context(), f.config(), testConfig, tt.address)
			checkErr(t, err, tt.wantErr)
			if err != nil {
				if got.Username != nil || got.Secret != nil {
					t.Errorf("fetch() = %s, %s with its error, want no login", got.Username, got.Secret)
				}
			} else if b, err := json.Marshal(got); err != nil || string(b) != tt.want {
				t.Errorf("fetch() = %s (%v), want %s", b, err, tt.want)
			}
			if calls := f.recorded(); !reflect.DeepEqual(calls, tt.wantCalls) {
				t.Errorf("AWS calls = %+v, want %+v", calls, tt.wantCalls)
			}
		})
	}
}

// The decoding is strict, fixing upstream's lenient decoding (H.4 part 1, approved on #65).
// Each case records what upstream's Buffer.from(token, 'base64').toString('ascii') returns.
func TestDecodeToken(t *testing.T) {
	tests := []struct {
		name     string
		token    string
		want     string
		wantErr  bool
		upstream string
	}{
		{name: "valid", token: "bXlGb286bXlCYXI=", want: "myFoo:myBar", upstream: "myFoo:myBar"},
		{name: "invalid after the login", token: "bXlGb286bXlCYXI=!", wantErr: true, upstream: "myFoo:myBar"},
		{name: "unpadded", token: "bXlGb286bXlCYXI", wantErr: true, upstream: "myFoo:myBar"},
	}
	for _, tt := range tests {
		got, err := decodeToken(tt.token)
		if tt.wantErr {
			if err == nil {
				t.Errorf("decodeToken(%s) = %q, want an error, where upstream's decodes it to %q", tt.name, got, tt.upstream)
			}
			continue
		}
		if err != nil || string(got) != tt.want {
			t.Errorf("decodeToken(%s) = %q, %v, want %q", tt.name, got, err, tt.want)
		}
	}
}

func TestSessionName(t *testing.T) {
	u, err := user.Current()
	if err != nil {
		t.Skipf("the current user isn't in the user database: %v", err)
	}
	if got, want := sessionName(), userSessionName(u.Username); got != want {
		t.Errorf("sessionName() = %q, want %q", got, want)
	}
}

func TestUserSessionName(t *testing.T) {
	if got, want := userSessionName("a b/c:d_e+f=g,h.i@j-k"), "cdk-assets-a@b@c@d_e+f=g,h.i@j-k"; got != want {
		t.Errorf("userSessionName() = %q, want %q", got, want)
	}
}

// checkErr fails t unless err matches want: its text, or with a leading *, a part of it; empty, no error.
func checkErr(t *testing.T, err error, want string) {
	t.Helper()
	switch {
	case want == "":
		if err != nil {
			t.Errorf("error = %v, want none", err)
		}
	case err == nil:
		t.Errorf("error = nil, want %q", want)
	case strings.HasPrefix(want, "*"):
		if !strings.Contains(err.Error(), want[1:]) {
			t.Errorf("error = %q, want it to contain %q", err, want[1:])
		}
	case err.Error() != want:
		t.Errorf("error = %q, want %q", err, want)
	}
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cdk-docker-creds.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
