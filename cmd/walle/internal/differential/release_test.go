// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package differential

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// fakeGitHub serves the tags of @aws-cdk/cloudformation-diff and the comparison of each with the commit, as GitHub's API does: statuses maps a tag's version to its status, and only the tags after it are compared.
func fakeGitHub(t *testing.T, statuses map[string]string, compared *[]string) GitHub {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/aws/aws-cdk-cli/git/matching-refs/tags/@aws-cdk/cloudformation-diff@v", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token" {
			http.Error(w, "no token", http.StatusUnauthorized)
			return
		}
		var refs []string
		for _, v := range []string{"2.187.4", "2.187.5", "2.188.0-rc.1", "2.187.6", "2.10.0", "not-a-version"} {
			refs = append(refs, fmt.Sprintf(`{"ref": "refs/tags/@aws-cdk/cloudformation-diff@v%s"}`, v))
		}
		fmt.Fprintf(w, "[%s]", strings.Join(refs, ","))
	})
	mux.HandleFunc("GET /repos/aws/aws-cdk-cli/compare/{range...}", func(w http.ResponseWriter, r *http.Request) {
		base, head, _ := strings.Cut(r.PathValue("range"), "...")
		v := strings.TrimPrefix(base, "@aws-cdk/cloudformation-diff@v")
		*compared = append(*compared, v)
		if head != commit {
			http.Error(w, "unknown head", http.StatusNotFound)
			return
		}
		fmt.Fprintf(w, `{"status": %q, "files": [{"filename": "packages/@aws-cdk/cloudformation-diff/package.json"}, {"filename": "packages/@aws-cdk/cloudformation-diff/lib/format.ts"}, {"filename": "packages/@aws-cdk/toolkit-lib/lib/index.ts"}]}`, statuses[v])
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return GitHub{API: srv.URL, Token: "token", Client: srv.Client()}
}

func TestReleaseAt(t *testing.T) {
	var compared []string
	gh := fakeGitHub(t, map[string]string{"2.187.6": "behind", "2.187.5": "ahead", "2.187.4": "ahead"}, &compared)
	got, err := gh.ReleaseAt(context.Background(), "aws/aws-cdk-cli", CloudFormationDiff, "packages/@aws-cdk/cloudformation-diff", commit)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != "2.187.5" {
		t.Errorf("version %s, want 2.187.5", got.Version)
	}
	if want := []string{"packages/@aws-cdk/cloudformation-diff/lib/format.ts"}; !slices.Equal(got.Changed, want) {
		t.Errorf("changed %q, want %q", got.Changed, want)
	}
	// Newest first, skipping the prerelease and what isn't a version, until one is an ancestor.
	if want := []string{"2.187.6", "2.187.5"}; !slices.Equal(compared, want) {
		t.Errorf("compared %q, want %q", compared, want)
	}
}

func TestReleaseAtIdentical(t *testing.T) {
	var compared []string
	gh := fakeGitHub(t, map[string]string{"2.187.6": "identical"}, &compared)
	got, err := gh.ReleaseAt(context.Background(), "aws/aws-cdk-cli", CloudFormationDiff, "packages/@aws-cdk/cloudformation-diff", commit)
	if err != nil || got.Version != "2.187.6" {
		t.Errorf("ReleaseAt = %+v, %v, want 2.187.6", got, err)
	}
}

func TestReleaseAtNone(t *testing.T) {
	var compared []string
	gh := fakeGitHub(t, map[string]string{"2.187.6": "behind", "2.187.5": "diverged", "2.187.4": "behind", "2.10.0": "behind"}, &compared)
	if got, err := gh.ReleaseAt(context.Background(), "aws/aws-cdk-cli", CloudFormationDiff, "packages/@aws-cdk/cloudformation-diff", commit); err == nil {
		t.Errorf("ReleaseAt with no release before the commit = %+v", got)
	}
	gh.Token = ""
	if _, err := gh.ReleaseAt(context.Background(), "aws/aws-cdk-cli", CloudFormationDiff, "packages/@aws-cdk/cloudformation-diff", commit); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("ReleaseAt with a failing request = %v, want its status", err)
	}
}
