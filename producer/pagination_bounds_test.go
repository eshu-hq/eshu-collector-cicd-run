// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// itemsJSON renders n minimal JSON objects as an array.
func itemsJSON(n int, field string) string {
	out := "["
	for i := 1; i <= n; i++ {
		if i > 1 {
			out += ","
		}
		out += fmt.Sprintf(`{"id":%d,%q:"example-org/repo-%d"}`, i, field, i)
	}
	return out + "]"
}

// Regression: a page that exactly fills the bound with no rel="next" link is
// the complete window, not a truncated one.
func TestFetchPaginatedArrayExactBoundTruncation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		items     int
		next      bool
		wantLen   int
		wantTrunc bool
	}{
		{name: "exact bound without next link is complete", items: 2, wantLen: 2},
		{name: "exact bound with next link is truncated", items: 2, next: true, wantLen: 2, wantTrunc: true},
		{name: "overfull page is truncated", items: 3, wantLen: 2, wantTrunc: true},
		{name: "short page is complete", items: 1, wantLen: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var serverURL string
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tt.next {
					w.Header().Set("Link", fmt.Sprintf(`<%s/items?page=2>; rel="next"`, serverURL))
				}
				_, _ = w.Write([]byte(itemsJSON(tt.items, "name")))
			}))
			serverURL = server.URL
			t.Cleanup(server.Close)

			page, err := (GitHubClient{HTTPClient: server.Client()}).fetchPaginatedArray(
				context.Background(), server.URL, "tok", server.URL+"/items", 2, "fetch items")
			if err != nil {
				t.Fatalf("fetchPaginatedArray() error = %v", err)
			}
			if len(page.Items) != tt.wantLen || page.Truncated != tt.wantTrunc {
				t.Errorf("fetchPaginatedArray() = (%d items, truncated=%v), want (%d, %v)",
					len(page.Items), page.Truncated, tt.wantLen, tt.wantTrunc)
			}
		})
	}
}

// Regression: an org listing that exactly fills max_repositories with no
// rel="next" link is complete; a remaining item or a next link truncates.
func TestFetchOrgRepositoriesExactBoundTruncation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		items     int
		next      bool
		wantLen   int
		wantTrunc bool
	}{
		{name: "exact bound without next link is complete", items: 2, wantLen: 2},
		{name: "exact bound with next link is truncated", items: 2, next: true, wantLen: 2, wantTrunc: true},
		{name: "extra item in page is truncated", items: 3, wantLen: 2, wantTrunc: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var serverURL string
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tt.next {
					w.Header().Set("Link", fmt.Sprintf(`<%s/orgs/example-org/repos?page=2>; rel="next"`, serverURL))
				}
				_, _ = w.Write([]byte(itemsJSON(tt.items, "full_name")))
			}))
			serverURL = server.URL
			t.Cleanup(server.Close)

			target := ResolvedTarget{APIBaseURL: server.URL, MaxRepositories: 2}
			result, err := (GitHubClient{HTTPClient: server.Client()}).fetchOrgRepositories(
				context.Background(), target, "example-org", "tok")
			if err != nil {
				t.Fatalf("fetchOrgRepositories() error = %v", err)
			}
			if len(result.Repos) != tt.wantLen || result.Truncated != tt.wantTrunc {
				t.Errorf("fetchOrgRepositories() = (%d repos, truncated=%v), want (%d, %v)",
					len(result.Repos), result.Truncated, tt.wantLen, tt.wantTrunc)
			}
		})
	}
}

// Regression: a deployments page that exactly fills max_deployments with no
// rel="next" link emits no deployments_truncated warning.
func TestFetchGitHubDeploymentsExactBoundNoWarning(t *testing.T) {
	t.Parallel()

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/example/repo/actions/runs":
			_, _ = w.Write([]byte(`{"total_count":1,"workflow_runs":[` + githubRunPayload() + `]}`))
		case "/repos/example/repo/actions/runs/1001/jobs":
			_, _ = w.Write([]byte(`{"total_count":0,"jobs":[]}`))
		case "/repos/example/repo/actions/runs/1001/artifacts":
			_, _ = w.Write([]byte(`{"total_count":0,"artifacts":[]}`))
		case "/repos/example/repo/deployments":
			_, _ = w.Write([]byte(`[{"id":4001,"sha":"` + fetchTestSHA + `","environment":"production"}]`))
		case "/repos/example/repo/deployments/4001/statuses":
			_, _ = w.Write([]byte(`[{"id":5001,"state":"success"}]`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	target := githubFetchTarget(server.URL)
	target.MaxDeployments = 1
	window, err := (GitHubClient{HTTPClient: server.Client()}).FetchWindow(context.Background(), target, "fetch-token")
	if err != nil {
		t.Fatalf("FetchWindow() error = %v", err)
	}
	for _, warning := range window.Evidences[0].Warnings {
		if warning.Reason == "deployments_truncated" {
			t.Errorf("Warnings = %+v, want no deployments_truncated for a complete window", window.Evidences[0].Warnings)
		}
	}
}

// Regression: a cross-origin rel="next" Link is refused and surfaces a
// pagination_link_rejected warning instead of silently stopping.
func TestFetchGitHubCrossOriginLinkRejectedWarning(t *testing.T) {
	t.Parallel()

	const evil = `<https://evil.example/next?page=2>; rel="next"`
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/example/repo/actions/runs":
			w.Header().Set("Link", evil)
			_, _ = w.Write([]byte(`{"total_count":1,"workflow_runs":[` + githubRunPayload() + `]}`))
		case "/repos/example/repo/actions/runs/1001/jobs":
			w.Header().Set("Link", evil)
			_, _ = w.Write([]byte(`{"total_count":0,"jobs":[]}`))
		case "/repos/example/repo/actions/runs/1001/artifacts":
			w.Header().Set("Link", evil)
			_, _ = w.Write([]byte(`{"total_count":0,"artifacts":[]}`))
		case "/repos/example/repo/deployments":
			w.Header().Set("Link", evil)
			_, _ = w.Write([]byte(`[{"id":4001,"sha":"` + fetchTestSHA + `","environment":"production"}]`))
		case "/repos/example/repo/deployments/4001/statuses":
			w.Header().Set("Link", evil)
			_, _ = w.Write([]byte(`[{"id":5001,"state":"success"}]`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	target := githubFetchTarget(server.URL)
	target.MaxRuns = 5
	window, err := (GitHubClient{HTTPClient: server.Client()}).FetchWindow(context.Background(), target, "fetch-token")
	if err != nil {
		t.Fatalf("FetchWindow() error = %v", err)
	}
	if !window.Truncated {
		t.Error("window.Truncated = false, want true after the runs Link was refused")
	}
	keys := map[string]bool{}
	for _, warning := range window.Evidences[0].Warnings {
		if warning.Reason == "pagination_link_rejected" {
			keys[warning.Key] = true
		}
	}
	for _, key := range []string{
		"runs:link_rejected",
		"run:1001:jobs:link_rejected",
		"run:1001:artifacts:link_rejected",
		"deployments:link_rejected",
		"deployment:4001:statuses:link_rejected",
	} {
		if !keys[key] {
			t.Errorf("missing pagination_link_rejected warning %q; got %v", key, keys)
		}
	}
}

func TestFetchGitHubOrgCrossOriginLinkRejectedWarning(t *testing.T) {
	t.Parallel()

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/orgs/example-org/repos":
			w.Header().Set("Link", `<https://evil.example/orgs/example-org/repos?page=2>; rel="next"`)
			_, _ = w.Write([]byte(`[]`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	target := ResolvedTarget{
		Provider:        ProviderGitHubActions,
		ScopeID:         "ci-cd:github-actions:example-org",
		Organization:    "example-org",
		APIBaseURL:      server.URL,
		MaxRepositories: 10,
	}
	window, err := (GitHubClient{HTTPClient: server.Client()}).FetchWindow(context.Background(), target, "org-token")
	if err != nil {
		t.Fatalf("FetchWindow(org) error = %v", err)
	}
	reasons := map[string]bool{}
	for _, warning := range window.Warnings {
		reasons[warning.Reason] = true
	}
	if !reasons["pagination_link_rejected"] || !reasons["org_repositories_truncated"] {
		t.Errorf("Warnings = %+v, want pagination_link_rejected and org_repositories_truncated", window.Warnings)
	}
}
