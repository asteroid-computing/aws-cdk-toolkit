// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package notices

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// server is an httptest stand-in for the notices website: it answers HEAD with headStatus and GET with get, and counts both.
type server struct {
	*httptest.Server
	heads, gets atomic.Int32
}

func newServer(t *testing.T, headStatus int, get http.HandlerFunc) *server {
	t.Helper()
	s := &server{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			s.heads.Add(1)
			w.WriteHeader(headStatus)
			return
		}
		s.gets.Add(1)
		get(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

func reply(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		io.WriteString(w, body)
	}
}

func (s *server) website(t *testing.T) *Website {
	t.Helper()
	h, _ := testIO()
	return &Website{IO: h, URL: s.URL + "/notices.json", Client: s.Client(), Timeout: 3 * time.Second}
}

// wantCode checks that err is a toolkit error with the code and message given, and returns it.
func wantCode(t *testing.T, err error, code, msg string) *cdkerr.Error {
	t.Helper()
	e, ok := errors.AsType[*cdkerr.Error](err)
	if !ok || e.Kind != cdkerr.KindToolkit || e.Code != code || e.Msg != msg {
		t.Fatalf("error = %#v, want a toolkit error with Code %q and Msg %q", err, code, msg)
	}
	return e
}

// freshConnection writes a connection file that says the website was reachable a moment ago.
func freshConnection(t *testing.T, connected bool) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "connection.json")
	writeTestJSON(t, file, fmt.Sprintf(`{"expiration": %d, "hasConnectivity": %v}`, time.Now().Add(time.Minute).UnixMilli(), connected))
	return file
}

func writeTestJSON(t *testing.T, file, content string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Ported from upstream's WebsiteNoticeDataSource tests, against an httptest server in place of nock.
func TestWebsiteNoConnectivity(t *testing.T) {
	s := newServer(t, http.StatusInternalServerError, reply(200, `{"notices": []}`))
	_, err := s.website(t).Fetch(t.Context())
	wantCode(t, err, "NoConnectivity", "No internet connectivity detected")
	if s.heads.Load() != 1 || s.gets.Load() != 0 {
		t.Errorf("requests: %d HEAD, %d GET; want the check alone", s.heads.Load(), s.gets.Load())
	}
}

func TestWebsiteSuccess(t *testing.T) {
	s := newServer(t, http.StatusOK, reply(200, `{"notices": [`+basicNotice+`, `+multipleNotice+`]}`))
	h, r := testIO()
	w := s.website(t)
	w.IO = h
	got, err := w.Fetch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].IssueNumber != 16603 || got[1].IssueNumber != 17061 || got[1].Title != "Error when building EKS cluster with monocdk import" {
		t.Errorf("Fetch = %+v, want the two notices", got)
	}
	if msgs := r.Messages(); len(msgs) != 1 || msgs[0].Text != "Notices refreshed" || msgs[0].Level != iohost.LevelDebug {
		t.Errorf("messages = %+v, want Notices refreshed", msgs)
	}
	r.Err = os.ErrPermission
	if _, err := w.Fetch(t.Context()); err != os.ErrPermission {
		t.Errorf("Fetch with a failing host: error = %v, want the host's", err)
	}
}

func TestWebsiteStatus(t *testing.T) {
	s := newServer(t, http.StatusOK, reply(500, `{"notices": []}`))
	_, err := s.website(t).Fetch(t.Context())
	wantCode(t, err, "HttpStatusError", "Internal server error - something went wrong on the server (Status code: 500)")

	s = newServer(t, http.StatusOK, reply(204, ""))
	_, err = s.website(t).Fetch(t.Context())
	wantCode(t, err, "HttpStatusError", "Client error - something went wrong with the request (Status code: 204)")
}

func TestWebsiteParse(t *testing.T) {
	for _, c := range []struct {
		body, msg string
	}{
		{`{"foo": [` + basicNotice + `]}`, "Parse error: 'notices' key is missing from received data"},
		{`{"notices": null}`, "Parse error: 'notices' key is missing from received data"},
		{`{"notices": ""}`, "Parse error: 'notices' key is missing from received data"},
		{`{"notices": 0}`, "Parse error: 'notices' key is missing from received data"},
		{`-09aiskjkj838`, ""},
		{`[]`, ""},
		{`{"notices": {"a": 1}}`, ""},
		{`{"notices": [{"issueNumber": "x"}]}`, ""},
	} {
		s := newServer(t, http.StatusOK, reply(200, c.body))
		_, err := s.website(t).Fetch(t.Context())
		e, ok := errors.AsType[*cdkerr.Error](err)
		if !ok || e.Code != "NoticesParseError" || !strings.HasPrefix(e.Msg, "Parse error: ") || (c.msg != "" && e.Msg != c.msg) {
			t.Errorf("body %s: error = %v, want a NoticesParseError %q", c.body, err, c.msg)
			continue
		}
		missing := errors.Is(err, &cdkerr.Error{Code: "MissingNoticesKey"})
		if missing != (c.msg != "") {
			t.Errorf("body %s: error %v wraps MissingNoticesKey: %v", c.body, err, missing)
		}
	}
}

func TestWebsiteRequestError(t *testing.T) {
	h, _ := testIO()
	w := &Website{IO: h, URL: "://not a url", Client: http.DefaultClient, Timeout: time.Second, ConnectionFile: freshConnection(t, true)}
	_, err := w.Fetch(t.Context())
	e, ok := errors.AsType[*cdkerr.Error](err)
	if !ok || e.Code != "NoticesRequestError" || !strings.Contains(e.Msg, "missing protocol scheme") || e.Err == nil {
		t.Errorf("Fetch of a bad URL: error = %#v, want a NoticesRequestError", err)
	}

	// Without a cached answer, the check fails on the same URL first.
	w.ConnectionFile = ""
	_, err = w.Fetch(t.Context())
	wantCode(t, err, "NoConnectivity", "No internet connectivity detected")
}

func TestWebsiteNetworkError(t *testing.T) {
	// The server drops the connection without answering.
	s := newServer(t, http.StatusOK, func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	})
	_, err := s.website(t).Fetch(t.Context())
	e := wantCode(t, err, "NetworkError", "Network error: EOF")
	if !errors.Is(e, io.EOF) {
		t.Errorf("error = %v, want it to wrap the cause", err)
	}

	// Nothing listens any more; the connectivity check's cached answer says otherwise.
	s.Close()
	w := s.website(t)
	w.ConnectionFile = freshConnection(t, true)
	host, port, _ := net.SplitHostPort(strings.TrimPrefix(s.URL, "http://"))
	_, err = w.Fetch(t.Context())
	wantCode(t, err, "NetworkError", "Connection refused. The server at "+host+":"+port+" is not accepting connections.")
}

func TestWebsiteTimeouts(t *testing.T) {
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	idle := newServer(t, http.StatusOK, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-block:
		}
	})
	w := idle.website(t)
	w.Timeout = 100 * time.Millisecond
	_, err := w.Fetch(t.Context())
	e := wantCode(t, err, "NetworkError", "Network error: Request timed out")
	wantCode(t, e.Err, "RequestTimeout", "Request timed out")

	// A body that stops coming; in a synctest bubble, so that the timeout can't fire before the headers arrive.
	synctest.Test(t, func(t *testing.T) {
		h, _ := testIO()
		w := &Website{IO: h, URL: "https://notices.test/notices.json", Timeout: 3 * time.Second, Client: &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodHead {
				return response(r, 200, ""), nil
			}
			stalled := readerFunc(func([]byte) (int, error) {
				<-r.Context().Done()
				return 0, r.Context().Err()
			})
			return &http.Response{StatusCode: 200, Request: r, Body: io.NopCloser(io.MultiReader(strings.NewReader(`{"notices": [`), stalled))}, nil
		})}}
		_, err := w.Fetch(t.Context())
		e := wantCode(t, err, "NoticesResponseError", "Request timed out")
		wantCode(t, e.Err, "RequestTimeout", "Request timed out")
	})
}

// roundTripper is an http.RoundTripper that calls a function, for tests in a synctest bubble, where real connections can't let fake time pass.
type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func response(r *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

// blockUntilDone answers no request until its context ends.
func blockUntilDone(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return nil, r.Context().Err()
}

// The default timeout, which toolkit.NoticesOptions sets, ends a request that never answers after exactly 3 seconds, the check's and the notices'.
func TestWebsiteTimeoutIsPerRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, _ := testIO()
		w := &Website{IO: h, URL: "https://notices.test/notices.json", Timeout: 3 * time.Second, Client: &http.Client{Transport: roundTripper(blockUntilDone)}}
		start := time.Now()
		if ok, err := w.hasConnectivity(t.Context()); ok || err != nil {
			t.Errorf("hasConnectivity of a server that never answers = %v, %v; want false, nil", ok, err)
		}
		if d := time.Since(start); d != 3*time.Second {
			t.Errorf("the check took %v, want 3s", d)
		}

		w.Client.Transport = roundTripper(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodHead {
				return response(r, 200, ""), nil
			}
			return blockUntilDone(r)
		})
		start = time.Now()
		_, err := w.Fetch(t.Context())
		wantCode(t, err, "NetworkError", "Network error: Request timed out")
		if d := time.Since(start); d != 3*time.Second {
			t.Errorf("the fetch took %v, want 3s", d)
		}
	})
}

// M.7-D11: a cancelled fetch fails with the context's error and caches nothing.
func TestWebsiteCancelled(t *testing.T) {
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		t.Run(method, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			h, _ := testIO()
			file := filepath.Join(t.TempDir(), "connection.json")
			w := &Website{IO: h, URL: "https://notices.test/notices.json", Timeout: time.Minute, ConnectionFile: file, Client: &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
				if r.Method == method {
					cancel()
					return blockUntilDone(r)
				}
				return response(r, 200, `{"notices": []}`), nil
			})}}
			_, err := w.Fetch(ctx)
			if !errors.Is(err, context.Canceled) || errors.Is(err, &cdkerr.Error{}) {
				t.Errorf("Fetch = %v, want the context's error alone", err)
			}
			if _, statErr := os.Stat(file); (method == http.MethodHead) != errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("connection file after a cancelled %s: %v", method, statErr)
			}
		})
	}

	// A cancelled body read is the context's error too.
	ctx, cancel := context.WithCancel(t.Context())
	h, _ := testIO()
	w := &Website{IO: h, URL: "https://notices.test/notices.json", Timeout: time.Minute, Client: &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodHead {
			return response(r, 200, ""), nil
		}
		return &http.Response{StatusCode: 200, Request: r, Body: io.NopCloser(readerFunc(func([]byte) (int, error) {
			cancel()
			return 0, context.Canceled
		}))}, nil
	})}}
	if _, err := w.Fetch(ctx); !errors.Is(err, context.Canceled) || errors.Is(err, &cdkerr.Error{}) {
		t.Errorf("Fetch with a cancelled body = %v, want the context's error alone", err)
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) {
	return f(p)
}

func TestWebsiteBodyError(t *testing.T) {
	h, _ := testIO()
	w := &Website{IO: h, URL: "https://notices.test/notices.json", Timeout: time.Minute, Client: &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodHead {
			return response(r, 200, ""), nil
		}
		return &http.Response{StatusCode: 200, Request: r, Body: io.NopCloser(readerFunc(func([]byte) (int, error) {
			return 0, syscall.ECONNRESET
		}))}, nil
	})}}
	_, err := w.Fetch(t.Context())
	e := wantCode(t, err, "NoticesResponseError", syscall.ECONNRESET.Error())
	if !errors.Is(e, syscall.ECONNRESET) {
		t.Errorf("error = %v, want it to wrap the cause", err)
	}
}

// Ported from upstream's network-detector tests.
func TestHasConnectivity(t *testing.T) {
	for _, c := range []struct {
		status int
		want   bool
	}{
		{200, true},
		{404, true},
		{499, true},
		{500, false},
		{503, false},
	} {
		s := newServer(t, c.status, reply(200, ""))
		if got, err := s.website(t).hasConnectivity(t.Context()); got != c.want || err != nil {
			t.Errorf("HEAD status %d: hasConnectivity = %v, %v; want %v", c.status, got, err, c.want)
		}
	}

	s := newServer(t, 200, reply(200, ""))
	s.Close()
	if got, err := s.website(t).hasConnectivity(t.Context()); got || err != nil {
		t.Errorf("no server: hasConnectivity = %v, %v; want false", got, err)
	}
}

func TestHasConnectivityCache(t *testing.T) {
	for _, connected := range []bool{true, false} {
		s := newServer(t, 500, reply(200, ""))
		w := s.website(t)
		w.ConnectionFile = freshConnection(t, connected)
		if got, err := w.hasConnectivity(t.Context()); got != connected || err != nil || s.heads.Load() != 0 {
			t.Errorf("fresh cached answer %v: hasConnectivity = %v, %v after %d requests; want the cached answer and no request", connected, got, err, s.heads.Load())
		}
	}

	// An expired answer, and a file that can't be read, mean asking again.
	s := newServer(t, 200, reply(200, ""))
	w := s.website(t)
	w.ConnectionFile = filepath.Join(t.TempDir(), "connection.json")
	writeTestJSON(t, w.ConnectionFile, fmt.Sprintf(`{"expiration": %d, "hasConnectivity": false}`, time.Now().Add(-time.Second).UnixMilli()))
	if got, _ := w.hasConnectivity(t.Context()); !got || s.heads.Load() != 1 {
		t.Errorf("expired: hasConnectivity = %v after %d requests, want true after 1", got, s.heads.Load())
	}
	writeTestJSON(t, w.ConnectionFile, "not json")
	if got, _ := w.hasConnectivity(t.Context()); !got || s.heads.Load() != 2 {
		t.Errorf("unreadable: hasConnectivity = %v after %d requests, want true after 2", got, s.heads.Load())
	}

	// A file that can't be written is ignored.
	parent := filepath.Join(t.TempDir(), "file")
	writeTestJSON(t, parent, "")
	w.ConnectionFile = filepath.Join(parent, "connection.json")
	if got, err := w.hasConnectivity(t.Context()); !got || err != nil {
		t.Errorf("unwritable: hasConnectivity = %v, %v; want true", got, err)
	}
}

// The answer is kept for an hour either way, in the CLI's format, and the check runs again after that.
func TestHasConnectivityTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var heads atomic.Int32
		status := 200
		h, _ := testIO()
		file := filepath.Join(t.TempDir(), "cache", "connection.json")
		w := &Website{IO: h, URL: "https://notices.test/notices.json", Timeout: time.Second, ConnectionFile: file, Client: &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
			heads.Add(1)
			return response(r, status, ""), nil
		})}}
		check := func(want bool, wantHeads int32) {
			t.Helper()
			if got, err := w.hasConnectivity(t.Context()); got != want || err != nil || heads.Load() != wantHeads {
				t.Errorf("at %v: hasConnectivity = %v, %v after %d requests; want %v after %d", time.Now().UTC(), got, err, heads.Load(), want, wantHeads)
			}
		}
		check(true, 1)
		b, err := os.ReadFile(file)
		if want := fmt.Sprintf(`{"expiration":%d,"hasConnectivity":true}`+"\n", time.Now().Add(time.Hour).UnixMilli()); err != nil || string(b) != want {
			t.Errorf("connection.json = %q, %v; want %q", b, err, want)
		}
		status = 500
		time.Sleep(time.Hour)
		check(true, 1)
		time.Sleep(time.Millisecond)
		check(false, 2)
		status = 200
		time.Sleep(59 * time.Minute)
		check(false, 2) // the negative answer is kept for the hour too (M.7-D6)
		time.Sleep(time.Minute)
		check(false, 2)
		time.Sleep(time.Millisecond)
		check(true, 3)
	})
}

func TestHumanNetworkError(t *testing.T) {
	addr := &net.TCPAddr{IP: net.IPv6loopback, Port: 443}
	for _, c := range []struct {
		err  error
		want string
	}{
		{&url.Error{Op: "Get", URL: "u", Err: &net.DNSError{Name: "cli.example", IsNotFound: true}}, "Cannot reach the server. Please check your internet connection or the URL (cli.example)."},
		{&net.DNSError{Name: "cli.example", Err: "server misbehaving", IsTemporary: true}, "Network error: lookup cli.example: server misbehaving"},
		{&net.OpError{Op: "dial", Net: "tcp", Addr: addr, Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}, "Connection refused. The server at ::1:443 is not accepting connections."},
		{syscall.ECONNREFUSED, "Connection refused. The server at undefined:undefined is not accepting connections."},
		{&net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}, "Connection refused. The server at undefined:undefined is not accepting connections."},
		{&net.OpError{Op: "dial", Net: "unix", Addr: &net.UnixAddr{Name: "/sock", Net: "unix"}, Err: syscall.ECONNREFUSED}, "Connection refused. The server at undefined:undefined is not accepting connections."},
		{&net.OpError{Op: "read", Err: syscall.ECONNRESET}, "Connection was suddenly closed by the server. Please try again later."},
		{&net.OpError{Op: "dial", Err: syscall.ETIMEDOUT}, "Connection timed out. The server took too long to respond."},
		{&url.Error{Err: x509.CertificateInvalidError{Reason: x509.Expired}}, "The SSL certificate of the server has expired. This could be a security risk."},
		{x509.CertificateInvalidError{Reason: x509.NotAuthorizedToSign}, "Network error: x509: certificate is not authorized to sign other certificates"},
		{x509.UnknownAuthorityError{}, "SSL certificate validation failed. This could indicate a security issue or a misconfigured server."},
		{x509.HostnameError{Certificate: &x509.Certificate{}, Host: "h"}, "SSL certificate validation failed. This could indicate a security issue or a misconfigured server."},
		{&url.Error{Op: "Get", URL: "u", Err: errors.New("boom")}, "Network error: boom"},
		{errors.New("boom"), "Network error: boom"},
	} {
		if got := humanNetworkError(c.err); got != c.want {
			t.Errorf("humanNetworkError(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

func TestHumanHTTPStatusError(t *testing.T) {
	for code, want := range map[int]string{
		400: "Bad request - the server could not understand the request",
		401: "Unauthorized - authentication is required",
		403: "Forbidden - you do not have permission to access this resource",
		404: "Not found - the requested resource does not exist",
		408: "Request timeout - the server timed out waiting for the request",
		429: "Too many requests - you have sent too many requests in a given amount of time",
		500: "Internal server error - something went wrong on the server",
		502: "Bad gateway - the server received an invalid response from an upstream server",
		503: "Service unavailable - the server is temporarily unable to handle the request",
		504: "Gateway timeout - the server did not receive a timely response from an upstream server",
		501: "Server error - something went wrong on the server",
		599: "Server error - something went wrong on the server",
		499: "Client error - something went wrong with the request",
		302: "Client error - something went wrong with the request",
	} {
		if got := humanHTTPStatusError(code); got != want {
			t.Errorf("humanHTTPStatusError(%d) = %q, want %q", code, got, want)
		}
	}
}
