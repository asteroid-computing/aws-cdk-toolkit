// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

// Package awsfake is an httptest fake of AWS, for tests: real SDK clients talk to it, so tests need no mocks (ADR 0001, Epic D's ED-3).
//
// It speaks the protocols the toolkit's clients use: the JSON protocols (by X-Amz-Target), the Smithy RPC v2 CBOR protocol (by its path, read and answered as JSON; see cbor.go), the query protocols (by the form's Action), the REST-XML protocols of Route 53 and of S3, path style, by method and query (see s3.go), and Lambda's and AppSync's REST-JSON protocols, by method and path (see lambda.go and appsync.go).
// Each operation is answered with the responses set for it, in turn, repeating the last, or else by the handler set for it with [Server.Handle], and every call is recorded.
// STS's GetCallerIdentity and AssumeRole, when nothing else is set for them, are answered from a model of identities and roles; see [Server.RegisterUser].
// CloudFormation can be answered by a model of stacks and change sets; see [NewCloudFormation].
//
// Clients configured with [Server.ConfigFor] reach the fake in process: their requests are served in the goroutine that sends them, so a handler's timers belong to the caller's testing/synctest bubble and run on its clock (L.1-D2).
package awsfake

import (
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
)

// Server is the fake.
type Server struct {
	t   testing.TB
	srv *httptest.Server

	mu        sync.Mutex
	responses map[string][]response
	handlers  map[string]func(Call) Response
	calls     []Call

	// The STS model; see sts.go.
	identities map[string]identity
	roles      map[string]role
	assumed    []AssumedRole
	stsFailure *stsError
}

type response struct {
	status int
	body   string
}

// Response is a handler's answer to a call: an HTTP status, a body, and any headers, such as the ETag of an S3 upload.
type Response struct {
	Status int
	Body   string
	Header http.Header
}

// Call is one call the fake received.
type Call struct {
	// Op is the operation, such as "GetParameter".
	Op string

	// Params are the parameters of a query or REST call, from the form or the URL, with an S3 call's Bucket and Key from its path.
	Params url.Values

	// Body is the request body, which holds a JSON call's parameters.
	Body string

	// Header is the request's header.
	Header http.Header
}

// New starts a fake that lives as long as the test.
// A call to an operation with no responses or handler set fails the test.
func New(t testing.TB) *Server {
	f := &Server{t: t, responses: map[string][]response{}, handlers: map[string]func(Call) Response{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// On sets the successful responses to op, replacing any set before.
func (f *Server) On(op string, bodies ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.responses[op] = nil
	for _, b := range bodies {
		f.responses[op] = append(f.responses[op], response{http.StatusOK, b})
	}
}

// OnError makes op fail with status and body, replacing any responses set before.
func (f *Server) OnError(op string, status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.responses[op] = []response{{status, body}}
}

// Then adds a response with status and body after those already set for op.
func (f *Server) Then(op string, status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.responses[op] = append(f.responses[op], response{status, body})
}

// Handle makes h answer the calls to op that no response set with On, OnError or Then answers, replacing any handler set before.
// A handler runs without the fake's lock held, and may be called concurrently.
func (f *Server) Handle(op string, h func(Call) Response) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers[op] = h
}

// Calls returns every call made so far, in the order they were made.
func (f *Server) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// CallsTo returns the calls to op.
func (f *Server) CallsTo(op string) []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Call
	for _, c := range f.calls {
		if c.Op == op {
			out = append(out, c)
		}
	}
	return out
}

// URL returns the fake's address, which AWS_ENDPOINT_URL can name to point the SDK's default resolution at it.
func (f *Server) URL() string {
	return f.srv.URL
}

// HTTPClient returns a client that sends every request to the fake, whatever its URL, for clients the test can't point at it otherwise, such as the SDK's own STS client for a profile that assumes a role.
func (f *Server) HTTPClient() *http.Client {
	c := *f.srv.Client()
	base := c.Transport
	c.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.URL.Scheme, r.URL.Host = "http", f.srv.Listener.Addr().String()
		return base.RoundTrip(r)
	})
	return &c
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// ConfigFor returns a configuration in region that points clients at the fake, with static credentials and no retries.
// Its clients reach the fake in process, without a connection.
func (f *Server) ConfigFor(region string) aws.Config {
	return aws.Config{
		Region: region,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "AKIDEXAMPLE", SecretAccessKey: "secret", Source: "awsfake"}, nil
		}),
		BaseEndpoint: aws.String(f.srv.URL),
		HTTPClient:   &http.Client{Transport: roundTripFunc(f.roundTrip)},
		Retryer:      func() aws.Retryer { return aws.NopRetryer{} },
	}
}

// roundTrip serves r in the calling goroutine.
// A request whose context is done when it is served fails with the context's error, as an HTTP transport's does, whether or not the fake acted on it, so that a call cancelled mid-flight leaves its outcome unknown to the caller, as a real one does.
func (f *Server) roundTrip(r *http.Request) (*http.Response, error) {
	if r.Body == nil { // a client's request may have none; a server's always has one
		r = r.Clone(r.Context())
		r.Body = http.NoBody
	}
	w := httptest.NewRecorder()
	f.serve(w, r)
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	resp := w.Result()
	resp.Request = r
	return resp, nil
}

func (f *Server) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	c := Call{Body: string(body), Header: r.Header.Clone()}
	// A client's request carries its length outside its header.
	if r.ContentLength > 0 && c.Header.Get("Content-Length") == "" {
		c.Header.Set("Content-Length", strconv.FormatInt(r.ContentLength, 10))
	}
	contentType := "text/xml"
	encode := func(body string) string { return body }
	switch {
	case r.Header.Get("Smithy-Protocol") == rpcv2CBOR:
		var ok bool
		if c.Op, c.Body, ok = cborCall(r, body); !ok {
			c.Op = r.Method + " " + r.URL.Path
		}
		contentType, encode = "application/cbor", toCBOR
	case r.Header.Get("X-Amz-Target") != "":
		_, c.Op, _ = strings.Cut(r.Header.Get("X-Amz-Target"), ".")
		// The client names the JSON protocol version it speaks, 1.0 or 1.1, and expects the same back.
		contentType = r.Header.Get("Content-Type")
	case strings.HasPrefix(r.URL.Path, "/2013-04-01/hostedzonesbyname"):
		c.Op, c.Params = "ListHostedZonesByName", r.URL.Query()
	case strings.HasPrefix(r.URL.Path, "/2013-04-01/hostedzone/"):
		c.Op, c.Params = "GetHostedZone", url.Values{"Id": {strings.TrimPrefix(r.URL.Path, "/2013-04-01/hostedzone/")}}
	case strings.HasPrefix(r.URL.Path, appSyncAPIs):
		var ok bool
		if c.Op, c.Params, ok = appSyncCall(r); !ok {
			c.Op = r.Method + " " + r.URL.Path
		}
		contentType = "application/json"
	case strings.HasPrefix(r.URL.Path, lambdaFunctions):
		var ok bool
		if c.Op, c.Params, ok = lambdaCall(r); !ok {
			c.Op = r.Method + " " + r.URL.Path
		}
		contentType = "application/json"
	case r.URL.Path != "/" && r.URL.Path != "":
		// Every other protocol posts to the root, so a path is an S3 bucket, and perhaps a key.
		c.Op, c.Params = s3Call(r)
	default:
		c.Params, _ = url.ParseQuery(string(body))
		c.Op = c.Params.Get("Action")
	}

	f.mu.Lock()
	f.calls = append(f.calls, c)
	queue := f.responses[c.Op]
	var resp response
	if len(queue) > 0 {
		resp = queue[0]
		if len(queue) > 1 {
			f.responses[c.Op] = queue[1:]
		}
	}
	handler := f.handlers[c.Op]
	f.mu.Unlock()
	if len(queue) == 0 && handler != nil {
		h := handler(c)
		for k, v := range h.Header {
			w.Header()[k] = v
		}
		w.Header().Set("Content-Type", contentType)
		if contentType == "application/cbor" {
			w.Header().Set("Smithy-Protocol", rpcv2CBOR)
		}
		w.WriteHeader(h.Status)
		io.WriteString(w, encode(h.Body))
		return
	}
	if len(queue) == 0 && f.serveSTS(w, r, c) {
		return
	}
	if len(queue) == 0 {
		f.t.Errorf("awsfake: unexpected call to %q", c.Op)
		http.Error(w, "unexpected call", http.StatusNotImplemented)
		return
	}
	w.Header().Set("Content-Type", contentType)
	if contentType == "application/cbor" {
		w.Header().Set("Smithy-Protocol", rpcv2CBOR)
	}
	w.WriteHeader(resp.status)
	io.WriteString(w, encode(resp.body))
}

// WantParams checks that c has the parameters in want, among others.
func WantParams(t testing.TB, c Call, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if got := c.Params.Get(k); got != v {
			t.Errorf("%s: parameter %s = %q, want %q", c.Op, k, got, v)
		}
	}
}

// XMLBody encodes v, the response of a query or REST-XML operation, as XML.
func XMLBody(v any) string {
	b, err := xml.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}
