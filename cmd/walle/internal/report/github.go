// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
)

// release is the part of a GitHub release the report reads.
type release struct {
	Tag        string `json:"tag_name"`
	Commit     string `json:"target_commitish"` // upstream's release workflow sets the commit's SHA
	Body       string `json:"body"`
	HTMLURL    string `json:"html_url"`
	TarballURL string `json:"tarball_url"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
}

// issue is the part of a GitHub issue the report reads.
type issue struct {
	Number      int    `json:"number"`
	Title       string `json:"title"`
	State       string `json:"state"`
	HTMLURL     string `json:"html_url"`
	PullRequest any    `json:"pull_request,omitzero"` // set on pull requests, which the issues endpoint lists too
}

// github is a client of GitHub's REST API, rooted at api, such as https://api.github.com.
type github struct {
	api    string
	client *http.Client
}

// authTransport adds a token to the requests it sends to one host, the API's, and to no other.
// Release tarballs redirect from the API to codeload.github.com, which needs no token.
type authTransport struct {
	host  string
	token string
	base  http.RoundTripper
}

func (t authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.token != "" && req.URL.Host == t.host {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+t.token)
	}
	return t.base.RoundTrip(req)
}

// newClient returns an HTTP client that authenticates to api's host with token, if it is not empty, through base.
func newClient(api, token string, base http.RoundTripper) (*http.Client, error) {
	u, err := url.Parse(api)
	if err != nil {
		return nil, err
	}
	if base == nil {
		base = http.DefaultTransport
	}
	return &http.Client{Transport: authTransport{host: u.Host, token: token, base: base}}, nil
}

var nextLink = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// do sends a request with an optional JSON body, decodes a JSON response into out, unless it is nil, and returns the URL of the next page from the Link header, if there is one.
func (g *github) do(ctx context.Context, method, u string, in, out any) (string, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return "", err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return "", fmt.Errorf("%s %s: %s: %s", method, u, resp.Status, bytes.TrimSpace(msg))
	}
	if out != nil {
		if err := json.UnmarshalRead(resp.Body, out); err != nil {
			return "", fmt.Errorf("%s %s: %w", method, u, err)
		}
	}
	if m := nextLink.FindStringSubmatch(resp.Header.Get("Link")); m != nil {
		return m[1], nil
	}
	return "", nil
}

// releases lists repo's releases, newest first, a page at a time, until done returns true for a page or there are no more pages.
func (g *github) releases(ctx context.Context, repo string, done func([]release) bool) ([]release, error) {
	var all []release
	u := g.api + "/repos/" + repo + "/releases?per_page=100"
	for u != "" {
		var page []release
		next, err := g.do(ctx, http.MethodGet, u, nil, &page)
		if err != nil {
			return nil, err
		}
		all = append(all, page...)
		if done(page) {
			break
		}
		u = next
	}
	return all, nil
}

// issues lists repo's issues, open and closed, that carry label, leaving out pull requests.
func (g *github) issues(ctx context.Context, repo, label string) ([]issue, error) {
	var all []issue
	u := g.api + "/repos/" + repo + "/issues?state=all&per_page=100&labels=" + url.QueryEscape(label)
	for u != "" {
		var page []issue
		next, err := g.do(ctx, http.MethodGet, u, nil, &page)
		if err != nil {
			return nil, err
		}
		for _, i := range page {
			if i.PullRequest == nil {
				all = append(all, i)
			}
		}
		u = next
	}
	return all, nil
}

// createIssue opens an issue in repo with one label.
func (g *github) createIssue(ctx context.Context, repo, title, body, label string) (issue, error) {
	in := map[string]any{"title": title, "body": body, "labels": []string{label}}
	var out issue
	_, err := g.do(ctx, http.MethodPost, g.api+"/repos/"+repo+"/issues", in, &out)
	return out, err
}

// closeIssue closes issue n of repo as completed.
func (g *github) closeIssue(ctx context.Context, repo string, n int) error {
	in := map[string]string{"state": "closed", "state_reason": "completed"}
	_, err := g.do(ctx, http.MethodPatch, g.api+"/repos/"+repo+"/issues/"+strconv.Itoa(n), in, nil)
	return err
}
