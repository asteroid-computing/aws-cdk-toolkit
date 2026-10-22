// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package notices

import (
	"context"
	"crypto/x509"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/jsonjs"
)

// URL is where the official notices are published.
const URL = "https://cli.cdk.dev-tools.aws.dev/notices.json"

// connectivityTTL is how long the answer to a connectivity check is kept, either way.
const connectivityTTL = time.Hour

// Website fetches notices from the notices website: upstream's WebsiteNoticeDataSource, with its NetworkDetector.
type Website struct {
	IO *iohelper.Helper

	// URL is the notices document; it is also what the connectivity check asks for.
	URL string

	Client *http.Client

	// Timeout limits each request, the connectivity check's and the notices'.
	Timeout time.Duration

	// ConnectionFile, when set, keeps the answer to the connectivity check for an hour, in the CDK CLI's connection.json format.
	ConnectionFile string
}

// Fetch checks that the website can be reached, then fetches and parses the notices.
//
// Its errors are [cdkerr.Error] values of Kind [cdkerr.KindToolkit], with upstream's codes: "NoConnectivity" when the check fails; "NetworkError" when the request fails, with "RequestTimeout" as the cause when it took longer than the Timeout; "HttpStatusError" for a status other than 200; "NoticesResponseError" when the body can't be read; "NoticesParseError" when it isn't a notices document, with "MissingNoticesKey" as the cause when it has no notices; and "NoticesRequestError" when no request can be made for the URL.
// When ctx is cancelled, the error satisfies errors.Is(err, ctx.Err()) instead.
func (w *Website) Fetch(ctx context.Context) ([]Notice, error) {
	connected, err := w.hasConnectivity(ctx)
	if err != nil {
		return nil, err
	}
	if !connected {
		return nil, toolkitError("NoConnectivity", "No internet connectivity detected", nil)
	}
	reqCtx, cancel := context.WithTimeout(ctx, w.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, w.URL, nil)
	if err != nil {
		return nil, toolkitError("NoticesRequestError", err.Error(), err)
	}
	resp, err := w.Client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		if reqCtx.Err() != nil {
			err = requestTimeout()
		}
		return nil, toolkitError("NetworkError", humanNetworkError(err), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, toolkitError("HttpStatusError", fmt.Sprintf("%s (Status code: %d)", humanHTTPStatusError(resp.StatusCode), resp.StatusCode), nil)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		if reqCtx.Err() != nil {
			err = requestTimeout()
		}
		return nil, toolkitError("NoticesResponseError", err.Error(), err)
	}
	notices, err := parseNotices(body)
	if err != nil {
		return nil, toolkitError("NoticesParseError", "Parse error: "+err.Error(), err)
	}
	if err := w.IO.Debugf(ctx, "Notices refreshed"); err != nil {
		return nil, err
	}
	return notices, nil
}

func toolkitError(code, msg string, cause error) error {
	return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: code, Msg: msg, Err: cause}
}

func requestTimeout() error {
	return toolkitError("RequestTimeout", "Request timed out", nil)
}

// parseNotices reads a notices document, {"notices": [...]}, as upstream does: a document whose notices are missing, or falsy to JavaScript, fails with "MissingNoticesKey".
func parseNotices(body []byte) ([]Notice, error) {
	doc, err := jsonjs.ParseObject(body)
	if err != nil {
		return nil, err
	}
	v, _ := doc.Get("notices")
	if !jsonjs.Truthy(v) {
		return nil, toolkitError("MissingNoticesKey", "'notices' key is missing from received data", nil)
	}
	var raws []jsontext.Value
	if err := json.Unmarshal(v, &raws); err != nil {
		return nil, err
	}
	return parseNoticeList(raws)
}

// parseNoticeList parses each notice in raws.
func parseNoticeList(raws []jsontext.Value) ([]Notice, error) {
	var out []Notice
	for _, raw := range raws {
		n, err := ParseNotice(raw)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}

// connectivity is the CDK CLI's connection.json.
type connectivity struct {
	Expiration      float64 `json:"expiration"` // in milliseconds since the epoch
	HasConnectivity bool    `json:"hasConnectivity"`
}

// hasConnectivity reports whether the website answers, as upstream's NetworkDetector.hasConnectivity does: from the connection file while its answer is fresh, and otherwise by asking, keeping the answer, either way, for an hour.
// A file that can't be read or written is ignored.
// It fails only when ctx is cancelled, and then keeps nothing.
func (w *Website) hasConnectivity(ctx context.Context) (bool, error) {
	if w.ConnectionFile != "" {
		var c connectivity
		if b, err := os.ReadFile(w.ConnectionFile); err == nil && json.Unmarshal(b, &c) == nil && !expired(c.Expiration) {
			return c.HasConnectivity, nil
		}
	}
	connected, err := w.ping(ctx)
	if err != nil {
		return false, err
	}
	if w.ConnectionFile != "" {
		_ = writeJSON(w.ConnectionFile, connectivity{Expiration: expiration(connectivityTTL), HasConnectivity: connected})
	}
	return connected, nil
}

// ping asks for the URL's headers, as upstream's NetworkDetector.ping does: any status below 500 means connected, and a failed or timed-out request means not.
func (w *Website) ping(ctx context.Context) (bool, error) {
	reqCtx, cancel := context.WithTimeout(ctx, w.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodHead, w.URL, nil)
	if err != nil {
		return false, nil
	}
	resp, err := w.Client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return false, err
		}
		return false, nil
	}
	resp.Body.Close()
	return resp.StatusCode < http.StatusInternalServerError, nil
}

// humanNetworkError returns upstream's humanNetworkError text for a failed request.
// Upstream keys it on Node's error codes; these are the Go errors for the same failures.
func humanNetworkError(err error) string {
	if e, ok := errors.AsType[*net.DNSError](err); ok && e.IsNotFound {
		return fmt.Sprintf("Cannot reach the server. Please check your internet connection or the URL (%s).", e.Name)
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		address := "undefined:undefined"
		if e, ok := errors.AsType[*net.OpError](err); ok && e.Addr != nil {
			if host, port, err := net.SplitHostPort(e.Addr.String()); err == nil {
				address = host + ":" + port
			}
		}
		return fmt.Sprintf("Connection refused. The server at %s is not accepting connections.", address)
	}
	if errors.Is(err, syscall.ECONNRESET) {
		return "Connection was suddenly closed by the server. Please try again later."
	}
	if errors.Is(err, syscall.ETIMEDOUT) {
		return "Connection timed out. The server took too long to respond."
	}
	if e, ok := errors.AsType[x509.CertificateInvalidError](err); ok && e.Reason == x509.Expired {
		return "The SSL certificate of the server has expired. This could be a security risk."
	}
	if _, ok := errors.AsType[x509.UnknownAuthorityError](err); ok {
		return "SSL certificate validation failed. This could indicate a security issue or a misconfigured server."
	}
	if _, ok := errors.AsType[x509.HostnameError](err); ok {
		return "SSL certificate validation failed. This could indicate a security issue or a misconfigured server."
	}
	if e, ok := errors.AsType[*url.Error](err); ok {
		err = e.Err
	}
	return "Network error: " + err.Error()
}

// humanHTTPStatusError returns upstream's humanHttpStatusError text for a status code.
func humanHTTPStatusError(code int) string {
	switch code {
	case 400:
		return "Bad request - the server could not understand the request"
	case 401:
		return "Unauthorized - authentication is required"
	case 403:
		return "Forbidden - you do not have permission to access this resource"
	case 404:
		return "Not found - the requested resource does not exist"
	case 408:
		return "Request timeout - the server timed out waiting for the request"
	case 429:
		return "Too many requests - you have sent too many requests in a given amount of time"
	case 500:
		return "Internal server error - something went wrong on the server"
	case 502:
		return "Bad gateway - the server received an invalid response from an upstream server"
	case 503:
		return "Service unavailable - the server is temporarily unable to handle the request"
	case 504:
		return "Gateway timeout - the server did not receive a timely response from an upstream server"
	}
	if code >= 500 {
		return "Server error - something went wrong on the server"
	}
	return "Client error - something went wrong with the request"
}

// expiration returns the time ttl from now, in milliseconds since the epoch, as upstream's Date.now() + ttl.
func expiration(ttl time.Duration) float64 {
	return float64(time.Now().Add(ttl).UnixMilli())
}

// expired reports whether a time in milliseconds since the epoch has passed, as upstream's Date.now() > expiration.
func expired(ms float64) bool {
	return float64(time.Now().UnixMilli()) > ms
}

// writeJSON writes v to file as fs-extra's ensureFile and writeJSON do: creating the directory, and writing JSON as JavaScript's JSON.stringify does, with a final newline.
func writeJSON(file string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	// Format puts every object's members in JavaScript's order, which a notice as received may not have, and Compact then writes it as JSON.stringify(v) does.
	formatted, err := jsonjs.Format(b)
	if err != nil {
		return err
	}
	out := jsontext.Value(formatted)
	if err := out.Compact(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return os.WriteFile(file, append(out, '\n'), 0o666)
}
