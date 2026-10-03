package contextprovider

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
	"github.com/aws/aws-sdk-go-v2/aws"
)

// awsFake is an httptest fake of the AWS operations the providers call, which real SDK clients talk to: the JSON protocols of SSM, KMS and Cloud Control, the query protocols of EC2 and Elastic Load Balancing, and Route 53's REST-XML protocol.
// It answers each operation with the responses set for it, in turn, repeating the last, and records every call.
// It also implements AWS, handing out a configuration that points the clients at it.
type awsFake struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	responses map[string][]response
	calls     []awsCall

	// role is the lookup role of the last Config call.
	role LookupRole
}

type response struct {
	status int
	body   string
}

// awsCall is one call the fake received: the operation, and its parameters, as a form, query string or JSON body.
type awsCall struct {
	op     string
	params url.Values
	body   string
}

func newAWSFake(t *testing.T) *awsFake {
	f := &awsFake{t: t, responses: map[string][]response{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// on sets the successful responses to op, replacing any set before.
func (f *awsFake) on(op string, bodies ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.responses[op] = nil
	for _, b := range bodies {
		f.responses[op] = append(f.responses[op], response{http.StatusOK, b})
	}
}

// onError makes op fail with status and body.
func (f *awsFake) onError(op string, status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.responses[op] = []response{{status, body}}
}

// callsTo returns the calls to op.
func (f *awsFake) callsTo(op string) []awsCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []awsCall
	for _, c := range f.calls {
		if c.op == op {
			out = append(out, c)
		}
	}
	return out
}

func (f *awsFake) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	c := awsCall{body: string(body)}
	contentType := "text/xml"
	switch {
	case r.Header.Get("X-Amz-Target") != "":
		var service string
		service, c.op, _ = strings.Cut(r.Header.Get("X-Amz-Target"), ".")
		contentType = "application/x-amz-json-1.1"
		if service == "CloudApiService" {
			contentType = "application/x-amz-json-1.0"
		}
	case strings.HasPrefix(r.URL.Path, "/2013-04-01/hostedzonesbyname"):
		c.op, c.params = "ListHostedZonesByName", r.URL.Query()
	case strings.HasPrefix(r.URL.Path, "/2013-04-01/hostedzone/"):
		c.op, c.params = "GetHostedZone", url.Values{"Id": {strings.TrimPrefix(r.URL.Path, "/2013-04-01/hostedzone/")}}
	default:
		c.params, _ = url.ParseQuery(string(body))
		c.op = c.params.Get("Action")
	}

	f.mu.Lock()
	f.calls = append(f.calls, c)
	queue := f.responses[c.op]
	var resp response
	if len(queue) > 0 {
		resp = queue[0]
		if len(queue) > 1 {
			f.responses[c.op] = queue[1:]
		}
	}
	f.mu.Unlock()
	if len(queue) == 0 {
		f.t.Errorf("awsFake: unexpected call to %q", c.op)
		http.Error(w, "unexpected call", http.StatusNotImplemented)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(resp.status)
	io.WriteString(w, resp.body)
}

func (f *awsFake) ResolveEnvironment(_ context.Context, env cloudassembly.Environment) (cloudassembly.Environment, error) {
	return env, nil
}

func (f *awsFake) Partition(context.Context, cloudassembly.Environment) (string, error) {
	return "aws", nil
}

func (f *awsFake) Config(_ context.Context, env cloudassembly.Environment, role LookupRole) (aws.Config, error) {
	f.mu.Lock()
	f.role = role
	f.mu.Unlock()
	return aws.Config{
		Region: env.Region,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "AKIDEXAMPLE", SecretAccessKey: "secret", Source: "awsFake"}, nil
		}),
		BaseEndpoint: aws.String(f.srv.URL),
		HTTPClient:   f.srv.Client(),
		Retryer:      func() aws.Retryer { return aws.NopRetryer{} },
	}, nil
}

// value asks p for the value of a query with props, in account 123456789012 and region us-east-1, through the fake.
func (f *awsFake) value(p Provider, props string) (any, error) {
	f.t.Helper()
	q := Query{
		Key:         "key",
		Props:       []byte(props),
		Environment: cloudassembly.MakeEnvironment("123456789012", "us-east-1"),
		Messages:    Messages{io: iohelper.New(&toolkittest.Recorder{}, iohost.ActionSynth), provider: "test"},
		aws:         f,
	}
	return p.Value(f.t.Context(), q)
}

// wantValue checks that p answers the query with props with the value that encodes as want, in the same key order.
func (f *awsFake) wantValue(p Provider, props, want string) {
	f.t.Helper()
	v, err := f.value(p, props)
	if err != nil {
		f.t.Fatalf("lookup failed: %v", err)
	}
	got, err := json.Marshal(v)
	if err != nil {
		f.t.Fatal(err)
	}
	compact := jsontext.Value(want)
	if err := compact.Compact(); err != nil {
		f.t.Fatalf("want: %v", err)
	}
	if string(got) != string(compact) {
		f.t.Errorf("value =\n%s\nwant\n%s", got, compact)
	}
}

// wantParams checks that c has the parameters in want, among others.
func wantParams(t *testing.T, c awsCall, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if got := c.params.Get(k); got != v {
			t.Errorf("%s: parameter %s = %q, want %q", c.op, k, got, v)
		}
	}
}

// xmlBody encodes v, an EC2 or Route 53 response, as XML.
func xmlBody(v any) string {
	b, err := xml.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}
