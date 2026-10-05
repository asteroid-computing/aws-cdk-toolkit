package main

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
)

// baseKeyID is the access key the tests' base credentials have, and assumedKeyID the one AssumeRole returns.
const (
	baseKeyID    = "BASEKEY"
	assumedKeyID = "ASSUMEDKEY"
)

// fakeAWS answers the three AWS calls the helper makes, Secrets Manager's GetSecretValue, ECR's GetAuthorizationToken and STS's AssumeRole, so that the real SDK clients make them over HTTP.
// It records every call, with the access key it was signed with.
// The helper's module doesn't depend on the library's, so this stands in for the library's internal/awsfake.
type fakeAWS struct {
	url string

	mu        sync.Mutex
	secret    response // GetSecretValue's answer
	authToken response // GetAuthorizationToken's answer
	calls     []call
	agents    []string // each call's User-Agent
}

// response is an answer to a JSON call: its status, 200 when zero, and its body.
type response struct {
	status int
	body   string
}

// call is one request the fake received.
type call struct {
	op    string            // the operation's name
	keyID string            // the access key the request was signed with
	input map[string]string // the request's string parameters
}

// newFakeAWS starts a fake that answers GetSecretValue with the secret string {"username":"secretUser","secret":"secretPass"}, as upstream's tests do by default, and GetAuthorizationToken with nothing until a test sets it.
func newFakeAWS(t *testing.T) *fakeAWS {
	t.Helper()
	f := &fakeAWS{secret: secretString(`{"username":"secretUser","secret":"secretPass"}`)}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
}

// config returns an AWS configuration whose clients call the fake with the base credentials.
func (f *fakeAWS) config() aws.Config {
	return aws.Config{
		Region:       "eu-west-1",
		BaseEndpoint: aws.String(f.url),
		Credentials:  credentials.NewStaticCredentialsProvider(baseKeyID, "base-secret", ""),
	}
}

func (f *fakeAWS) setSecret(r response) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.secret = r
}

func (f *fakeAWS) setAuthToken(r response) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.authToken = r
}

func (f *fakeAWS) recorded() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeAWS) userAgents() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.agents
}

func (f *fakeAWS) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	c := call{keyID: signingKeyID(r.Header.Get("Authorization")), input: map[string]string{}}
	var res response
	f.mu.Lock()
	switch target := r.Header.Get("X-Amz-Target"); target {
	case "secretsmanager.GetSecretValue", "AmazonEC2ContainerRegistry_V20150921.GetAuthorizationToken":
		c.op = target[strings.Index(target, ".")+1:]
		var in map[string]any
		if err := json.Unmarshal(body, &in); err != nil {
			f.mu.Unlock()
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for k, v := range in {
			if s, ok := v.(string); ok {
				c.input[k] = s
			}
		}
		res = f.authToken
		if c.op == "GetSecretValue" {
			res = f.secret
		}
	case "":
		form, err := url.ParseQuery(string(body))
		if err != nil || form.Get("Action") != "AssumeRole" {
			f.mu.Unlock()
			http.Error(w, "unexpected query call", http.StatusBadRequest)
			return
		}
		c.op = "AssumeRole"
		c.input["RoleArn"] = form.Get("RoleArn")
		c.input["RoleSessionName"] = form.Get("RoleSessionName")
	default:
		f.mu.Unlock()
		http.Error(w, "unexpected call "+target, http.StatusBadRequest)
		return
	}
	f.calls = append(f.calls, c)
	f.agents = append(f.agents, r.Header.Get("User-Agent"))
	f.mu.Unlock()

	if c.op == "AssumeRole" {
		w.Header().Set("Content-Type", "text/xml")
		fmt.Fprintf(w, `<AssumeRoleResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><AssumeRoleResult><Credentials><AccessKeyId>%s</AccessKeyId><SecretAccessKey>assumed-secret</SecretAccessKey><SessionToken>assumed-token</SessionToken><Expiration>2099-01-01T00:00:00Z</Expiration></Credentials><AssumedRoleUser><Arn>%s</Arn><AssumedRoleId>AROAEXAMPLE:session</AssumedRoleId></AssumedRoleUser></AssumeRoleResult></AssumeRoleResponse>`, assumedKeyID, c.input["RoleArn"])
		return
	}
	w.Header().Set("Content-Type", "application/x-amz-json-1.1")
	if res.status != 0 {
		w.WriteHeader(res.status)
	}
	io.WriteString(w, res.body)
}

// signingKeyID returns the access key named in a SigV4 Authorization header.
func signingKeyID(auth string) string {
	_, cred, _ := strings.Cut(auth, "Credential=")
	id, _, _ := strings.Cut(cred, "/")
	return id
}

// secretString answers GetSecretValue with s as the secret string, as upstream's mockSecretWithSecretString does.
func secretString(s string) response {
	b, err := json.Marshal(map[string]string{
		"ARN":          "arn:aws:secretsmanager:eu-west-1:0123456789012:secret:mySecret",
		"Name":         "mySecret",
		"SecretString": s,
	})
	if err != nil {
		panic(err)
	}
	return response{body: string(b)}
}

// authorizationToken answers GetAuthorizationToken with token, as upstream's mockEcrAuthorizationData does.
func authorizationToken(token string) response {
	return response{body: fmt.Sprintf(`{"authorizationData":[{"authorizationToken":%q,"proxyEndpoint":"https://0123456789012.dkr.ecr.eu-west-1.amazonaws.com"}]}`, token)}
}

// awsError answers a JSON call with an error of type name, and a client error's status so that the SDK doesn't retry.
// The message is under both spellings, since Secrets Manager's errors model it as Message and ECR's as message.
func awsError(name, message string) response {
	return response{status: http.StatusBadRequest, body: fmt.Sprintf(`{"__type":%q,"message":%[2]q,"Message":%[2]q}`, name, message)}
}
