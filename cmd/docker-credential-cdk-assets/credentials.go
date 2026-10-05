package main

import (
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

// credentialsConfig is a CDK Docker credentials file: upstream's DockerCredentialsConfig.
// Its version is read by neither helper, so it isn't decoded, and any value is accepted.
type credentialsConfig struct {
	DomainCredentials map[string]domainSource `json:"domainCredentials"`
}

// domainSource says where one registry's login comes from: upstream's DockerDomainCredentialSource.
type domainSource struct {
	SecretsManagerSecretID string  `json:"secretsManagerSecretId"`
	SecretsUsernameField   *string `json:"secretsUsernameField"`
	SecretsPasswordField   *string `json:"secretsPasswordField"`
	ECRRepository          truthy  `json:"ecrRepository"`
	AssumeRoleARN          string  `json:"assumeRoleArn"`
}

// jsonOptions are the options the helper parses JSON with: as JavaScript's JSON.parse, it accepts an object with a name twice, and keeps the last value.
var jsonOptions = jsontext.AllowDuplicateNames(true)

// truthy is a JSON value read as JavaScript reads it in a condition: see [isTruthy].
// Upstream tests ecrRepository for truth, and its own tests give it a repository ARN rather than true, so a file written that way works with either helper.
type truthy bool

// UnmarshalJSONFrom implements [json.UnmarshalerFrom].
func (t *truthy) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	v, err := dec.ReadValue()
	if err != nil {
		return err
	}
	*t = truthy(isTruthy(v))
	return nil
}

// isTruthy reports whether v is true in a JavaScript condition: false, null, "", 0 and no value at all (JavaScript's undefined) are not, and anything else is.
func isTruthy(v jsontext.Value) bool {
	switch v.Kind() {
	case 0, 'n', 'f':
		return false
	case '"':
		return string(v) != `""`
	case '0':
		f, _ := strconv.ParseFloat(string(v), 64)
		return f != 0
	}
	return true
}

// login is what the helper writes for docker: upstream's DockerCredentials.
// Its fields are JSON values, because a secret's fields are written as they are, as upstream's JSON.stringify writes them, even when they aren't strings.
type login struct {
	Username jsontext.Value
	Secret   jsontext.Value
}

// credentialsPath returns where the credentials file is: upstream's cdkCredentialsConfigFile.
// A CDK_DOCKER_CREDS_FILE that is set but empty is still the path, as upstream's.
func credentialsPath() string {
	if p, ok := os.LookupEnv("CDK_DOCKER_CREDS_FILE"); ok {
		return p
	}
	return defaultCredentialsPath(homeDir())
}

// defaultCredentialsPath returns the file's place under home, or under / when home is blank, as upstream's.
func defaultCredentialsPath(home string) string {
	home = strings.TrimSpace(home)
	if home == "" {
		home = "/"
	}
	return filepath.Join(home, ".cdk", "cdk-docker-creds.json")
}

// homeDir returns the current user's home directory, as homeDirFrom finds it with user.Current.
func homeDir() string {
	return homeDirFrom(user.Current)
}

// homeDirFrom returns the home directory of the user current returns, from the user database, as Node's os.userInfo reads it, rather than $HOME.
//
// It fixes an upstream defect, as approved for part 1 of H.4 on #65: when the user isn't in the user database, as with a container run under an arbitrary user ID, upstream's os.userInfo throws, so its helper fails before it reads the credentials file.
// Here the home directory is then $HOME, or empty when that isn't set either.
func homeDirFrom(current func() (*user.User, error)) string {
	if u, err := current(); err == nil {
		return u.HomeDir
	}
	home, _ := os.UserHomeDir()
	return home
}

// readConfig reads and parses the credentials file at path: upstream's cdkCredentialsConfig.
// A file that can't be read and one that can't be parsed fail alike, as upstream's.
func readConfig(path string) (credentialsConfig, error) {
	var c credentialsConfig
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &c, jsonOptions)
	}
	if err != nil {
		return credentialsConfig{}, fmt.Errorf("unable to find CDK Docker credentials at: %s", path)
	}
	return c, nil
}

// fetch returns the login for the registry at address, from the source c lists for it: upstream's fetchDockerLoginCredentials.
// The source is the one listed for the address's hostname, or else for the address itself, with https:// added if it has no scheme.
func fetch(ctx context.Context, cfg aws.Config, c credentialsConfig, address string) (login, error) {
	endpoint := address
	if !strings.Contains(endpoint, "://") {
		endpoint = "https://" + endpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return login{}, err
	}
	domain := hostname(u)
	src, ok := c.DomainCredentials[domain]
	if !ok {
		src, ok = c.DomainCredentials[endpoint]
	}
	if !ok {
		return login{}, fmt.Errorf("unknown domain %s", domain)
	}
	if src.AssumeRoleARN != "" {
		cfg = assumeRole(cfg, src.AssumeRoleARN)
	}
	switch {
	case src.SecretsManagerSecretID != "":
		return fromSecret(ctx, cfg, src)
	case bool(src.ECRRepository):
		return fromECR(ctx, cfg)
	}
	return login{}, errors.New("unknown credential type: no secret ID or ECR repo")
}

// hostname returns u's hostname as JavaScript's URL gives it: in lower case, and with an IPv6 address in brackets.
func hostname(u *url.URL) string {
	h := strings.ToLower(u.Hostname())
	if strings.Contains(h, ":") {
		h = "[" + h + "]"
	}
	return h
}

// fromSecret returns the login held in the fields of a Secrets Manager secret's JSON string.
// A field that is missing or false in a JavaScript condition is malformed; any other value is the login's, whatever its type.
func fromSecret(ctx context.Context, cfg aws.Config, src domainSource) (login, error) {
	out, err := secretsmanager.NewFromConfig(cfg).GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(src.SecretsManagerSecretID)})
	if err != nil {
		return login{}, err
	}
	if aws.ToString(out.SecretString) == "" {
		return login{}, fmt.Errorf("unable to fetch SecretString from secret: %s", src.SecretsManagerSecretID)
	}
	var secret jsontext.Value
	if err := json.Unmarshal([]byte(*out.SecretString), &secret, jsonOptions); err != nil {
		return login{}, err
	}
	userField := fieldName(src.SecretsUsernameField, "username")
	secretField := fieldName(src.SecretsPasswordField, "secret")
	// Upstream reads the fields of null as JavaScript does, which throws.
	if secret.Kind() == 'n' {
		return login{}, fmt.Errorf("cannot read properties of null (reading '%s')", userField)
	}
	// Any other value but an object has no fields, so it fails to decode, and leaves fields empty.
	var fields map[string]jsontext.Value
	_ = json.Unmarshal(secret, &fields, jsonOptions)
	username, password := fields[userField], fields[secretField]
	if !isTruthy(username) || !isTruthy(password) {
		return login{}, fmt.Errorf("malformed secret string (%q or %q field missing)", userField, secretField)
	}
	return login{Username: username, Secret: password}, nil
}

// fieldName returns name, or def when the file doesn't give one, as upstream's ?? does: a name given as "" is "".
func fieldName(name *string, def string) string {
	if name == nil {
		return def
	}
	return *name
}

// fromECR returns a login to the caller's default ECR registry in the default region, from an authorization token: upstream's obtainEcrCredentials.
// The token is a user and a secret separated by a colon; as upstream's, anything after a second colon is dropped.
func fromECR(ctx context.Context, cfg aws.Config) (login, error) {
	out, err := ecr.NewFromConfig(cfg).GetAuthorizationToken(ctx, &ecr.GetAuthorizationTokenInput{})
	if err != nil {
		return login{}, err
	}
	if len(out.AuthorizationData) == 0 {
		//lint:ignore ST1005 upstream's error text, kept as it is.
		return login{}, errors.New("No authorization data received from ECR")
	}
	token, err := decodeToken(aws.ToString(out.AuthorizationData[0].AuthorizationToken))
	parts := strings.Split(string(token), ":")
	username, secret := parts[0], ""
	if len(parts) > 1 {
		secret = parts[1]
	}
	if err != nil || username == "" || secret == "" {
		return login{}, errors.New("unexpected ECR authData format")
	}
	return login{Username: jsonString(username), Secret: jsonString(secret)}, nil
}

// decodeToken decodes an ECR authorization token from base64.
//
// It fixes an upstream defect, as approved for part 1 of H.4 on #65: the decoding is strict, so a token that isn't valid base64 fails.
// Upstream's Buffer.from decodes what it can of it and ignores the rest, so a valid login followed by anything else is taken as the login.
// ECR's tokens are always valid base64.
func decodeToken(s string) ([]byte, error) {
	return base64.StdEncoding.DecodeString(s)
}

// jsonString returns s as a JSON string.
func jsonString(s string) jsontext.Value {
	v, _ := json.Marshal(s, jsontext.AllowInvalidUTF8(true))
	return v
}

// assumeRole returns cfg with its credentials replaced by role's, assumed with cfg's credentials.
func assumeRole(cfg aws.Config, role string) aws.Config {
	p := stscreds.NewAssumeRoleProvider(sts.NewFromConfig(cfg), role, func(o *stscreds.AssumeRoleOptions) {
		o.RoleSessionName = sessionName()
	})
	cfg.Credentials = aws.NewCredentialsCache(p)
	return cfg
}

// unsafeSessionChars matches the characters a role session name can't hold.
var unsafeSessionChars = regexp.MustCompile(`[^\w+=,.@-]`)

// sessionName returns the role session name upstream's helper gives the current user, or cdk-assets-noname when the user isn't in the user database.
func sessionName() string {
	u, err := user.Current()
	if err != nil {
		return "cdk-assets-noname"
	}
	return userSessionName(u.Username)
}

// userSessionName returns the role session name upstream's helper gives the user named username: cdk-assets- and the name, its unsafe characters replaced with @.
func userSessionName(username string) string {
	return "cdk-assets-" + unsafeSessionChars.ReplaceAllString(username, "@")
}
