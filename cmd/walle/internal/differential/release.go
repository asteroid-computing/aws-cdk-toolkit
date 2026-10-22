// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package differential

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"golang.org/x/mod/semver"
)

// GitHub reads release tags and compares commits through GitHub's REST API.
type GitHub struct {
	// API is the API's base URL, such as https://api.github.com.
	API string

	// Token, when set, authenticates the requests, which raises GitHub's rate limit.
	Token string

	// Client makes the requests.
	Client *http.Client
}

func (g GitHub) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.API+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if g.Token != "" {
		req.Header.Set("Authorization", "Bearer "+g.Token)
	}
	resp, err := g.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s: %s", path, resp.Status, strings.TrimSpace(string(b)))
	}
	return json.Unmarshal(b, out)
}

// Release is a package's release found by [GitHub.ReleaseAt].
type Release struct {
	// Version is the release's version, without a leading "v".
	Version string

	// Changed are the package's source files, those under its lib directory, that changed between the release's tag and the commit, as far as GitHub's comparison lists them: none means the commit's source of the package is the release's.
	Changed []string
}

// ReleaseAt returns the release of the npm package pkg, of the monorepo repository, last before commit: the highest version whose tag, "<pkg>@v<version>", is commit or one of its ancestors.
// dir is the package's directory in the repository, such as "packages/@aws-cdk/cloudformation-diff".
func (g GitHub) ReleaseAt(ctx context.Context, repository, pkg, dir, commit string) (Release, error) {
	var refs []struct {
		Ref string `json:"ref"`
	}
	prefix := "tags/" + pkg + "@v"
	if err := g.get(ctx, "/repos/"+repository+"/git/matching-refs/"+prefix, &refs); err != nil {
		return Release{}, err
	}
	var versions []string
	for _, r := range refs {
		v := "v" + strings.TrimPrefix(r.Ref, "refs/"+prefix)
		if semver.IsValid(v) && semver.Prerelease(v) == "" {
			versions = append(versions, v)
		}
	}
	slices.SortFunc(versions, func(a, b string) int { return semver.Compare(b, a) })
	for _, v := range versions {
		var cmp struct {
			Status string `json:"status"`
			Files  []struct {
				Filename string `json:"filename"`
			} `json:"files"`
		}
		if err := g.get(ctx, "/repos/"+repository+"/compare/"+pkg+"@"+v+"..."+commit, &cmp); err != nil {
			return Release{}, err
		}
		if cmp.Status != "ahead" && cmp.Status != "identical" {
			continue
		}
		r := Release{Version: strings.TrimPrefix(v, "v")}
		for _, f := range cmp.Files {
			if strings.HasPrefix(f.Filename, dir+"/lib/") {
				r.Changed = append(r.Changed, f.Filename)
			}
		}
		return r, nil
	}
	return Release{}, fmt.Errorf("no release of %s in %s is %s or an ancestor of it", pkg, repository, commit)
}
