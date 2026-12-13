// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFetchGitHubOrgDiscoveryWithAllowlistAndPagination(t *testing.T) {
	t.Parallel()

	var serverURL string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/orgs/example-org/repos":
			if r.URL.Query().Get("page") == "" || r.URL.Query().Get("page") == "1" {
				w.Header().Set("Link", fmt.Sprintf(`<%s/orgs/example-org/repos?page=2>; rel="next"`, serverURL))
				_, _ = w.Write([]byte(`[
					{"full_name":"example-org/repo-a","html_url":"https://github.com/example-org/repo-a"},
					{"full_name":"example-org/repo-excluded","html_url":"https://github.com/example-org/repo-excluded"}
				]`))
				return
			}
			_, _ = w.Write([]byte(`[
				{"full_name":"example-org/repo-b","html_url":"https://github.com/example-org/repo-b"}
			]`))
		case "/repos/example-org/repo-a/actions/runs":
			_, _ = w.Write([]byte(`{"total_count":1,"workflow_runs":[` +
				`{"id":101,"workflow_id":11,"name":"CI-A","run_attempt":1,"run_number":1,` +
				`"event":"push","status":"completed","conclusion":"success","head_branch":"main",` +
				`"head_sha":"` + fetchTestSHA + `","run_started_at":"2026-10-27T00:00:00Z","updated_at":"2026-10-27T00:05:00Z",` +
				`"html_url":"https://github.com/example-org/repo-a/actions/runs/101","path":".github/workflows/ci.yml",` +
				`"repository":{"full_name":"example-org/repo-a","html_url":"https://github.com/example-org/repo-a"},` +
				`"actor":{"login":"octocat"}}]}`))
		case "/repos/example-org/repo-a/actions/runs/101/jobs":
			_, _ = w.Write([]byte(`{"total_count":0,"jobs":[]}`))
		case "/repos/example-org/repo-a/actions/runs/101/artifacts":
			_, _ = w.Write([]byte(`{"total_count":0,"artifacts":[]}`))
		case "/repos/example-org/repo-a/deployments":
			_, _ = w.Write([]byte(`[]`))
		case "/repos/example-org/repo-b/actions/runs":
			// Zero runs on repo-b, but repo-b still has a deployment!
			_, _ = w.Write([]byte(`{"total_count":0,"workflow_runs":[]}`))
		case "/repos/example-org/repo-b/deployments":
			_, _ = w.Write([]byte(`[{"id":9001,"sha":"` + fetchTestSHA + `","environment":"production"}]`))
		case "/repos/example-org/repo-b/deployments/9001/statuses":
			_, _ = w.Write([]byte(`[{"id":9101,"state":"success","environment":"production"}]`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	serverURL = server.URL
	t.Cleanup(server.Close)

	target := ResolvedTarget{
		Provider:        ProviderGitHubActions,
		ScopeID:         "ci-cd:github-actions:example-org",
		Organization:    "example-org",
		Allowed:         []string{"example-org/repo-a", "repo-b"},
		APIBaseURL:      server.URL,
		SourceURI:       "https://github.com/example-org",
		MaxRuns:         5,
		MaxJobs:         10,
		MaxArtifacts:    10,
		MaxDeployments:  10,
		MaxRepositories: 10,
	}

	window, err := (GitHubClient{HTTPClient: server.Client()}).FetchWindow(context.Background(), target, "org-token")
	if err != nil {
		t.Fatalf("FetchWindow(org) error = %v", err)
	}
	if len(window.Evidences) != 1 || window.Evidences[0].RunID != "101" {
		t.Fatalf("Evidences = %+v, want run 101 from repo-a", window.Evidences)
	}
	if len(window.Deployments) != 1 || window.Deployments[0].ID != "9001" {
		t.Fatalf("Deployments = %+v, want deployment 9001 from repo-b", window.Deployments)
	}
	if window.Deployments[0].Repository.FullName != "example-org/repo-b" {
		t.Errorf("deployment repository = %+v, want example-org/repo-b", window.Deployments[0].Repository)
	}

	// BuildWindowResult emits distinct canonical repository_ids for repo-a and repo-b.
	cfg := Config{
		InstanceID:    "cicd-run-primary",
		CollectorKind: CollectorKind,
		GitHubTargets: []ResolvedTarget{target},
	}
	claim := validSDKClaim(target.ScopeID, "gen-org-1")
	result, err := BuildWindowResult(claim, cfg, window, testAuthorizer{})
	if err != nil {
		t.Fatalf("BuildWindowResult(org) error = %v", err)
	}
	wantRepoA := canonicalRepositoryID("https://github.com/example-org/repo-a")
	wantRepoB := canonicalRepositoryID("https://github.com/example-org/repo-b")
	seenRun, seenDeploy := false, false
	for _, fact := range result.Facts {
		if fact.Kind == KindRun {
			seenRun = true
			if got := fact.Payload["repository_id"]; got != wantRepoA {
				t.Errorf("run repository_id = %v, want %q", got, wantRepoA)
			}
		}
		if fact.Kind == KindDeploymentEvent {
			seenDeploy = true
			if got := fact.Payload["repository_id"]; got != wantRepoB {
				t.Errorf("deployment repository_id = %v, want %q", got, wantRepoB)
			}
			if got := fact.Payload["provider_repository_id"]; got != "github.com/example-org/repo-b" {
				t.Errorf("deployment provider_repository_id = %v, want github.com/example-org/repo-b", got)
			}
		}
	}
	if !seenRun || !seenDeploy {
		t.Fatalf("missing facts: seenRun=%v seenDeploy=%v", seenRun, seenDeploy)
	}
}

func TestFetchGitHubDisallowedSingleRepoFailsClosed(t *testing.T) {
	t.Parallel()

	target := githubFetchTarget("https://api.github.com")
	target.Allowed = []string{"other-org/other-repo"}

	_, err := (GitHubClient{}).FetchWindow(context.Background(), target, "fetch-token")
	var terminal *TerminalError
	if !errors.As(err, &terminal) || terminal.Reason != ReasonTargetScopeMismatch {
		t.Fatalf("FetchWindow(disallowed repo) = %v, want TerminalError(%s)", err, ReasonTargetScopeMismatch)
	}
}

func TestOrgDiscoveryWildcardTruncationAndRepoErrors(t *testing.T) {
	t.Parallel()

	if got := targetOrganization(ResolvedTarget{Repository: "example-org/*"}); got != "example-org" {
		t.Errorf("targetOrganization(wildcard) = %q, want example-org", got)
	}
	if !repoAllowed("example-org/svc", []string{"example-org/*"}) {
		t.Error("repoAllowed(org/*) = false, want true")
	}
	if repoAllowed("", []string{"example-org/svc"}) {
		t.Error("repoAllowed(empty) = true, want false")
	}

	// Org discovery hits max_repositories cap and encounters a 404 repo (degrades with warning).
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/orgs/example-org/repos":
			_, _ = w.Write([]byte(`[
				{"full_name":"example-org/missing-actions","html_url":"https://github.com/example-org/missing-actions"},
				{"full_name":"example-org/second","html_url":"https://github.com/example-org/second"}
			]`))
		case "/repos/example-org/missing-actions/actions/runs":
			http.Error(w, "not found", http.StatusNotFound)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	target := ResolvedTarget{
		Provider:        ProviderGitHubActions,
		ScopeID:         "ci-cd:github-actions:example-org",
		Repository:      "example-org/*",
		APIBaseURL:      server.URL,
		MaxRuns:         2,
		MaxJobs:         10,
		MaxArtifacts:    10,
		MaxDeployments:  10,
		MaxRepositories: 1,
	}
	window, err := (GitHubClient{HTTPClient: server.Client()}).FetchWindow(context.Background(), target, "org-token")
	if err != nil {
		t.Fatalf("FetchWindow(org truncated + 404 repo) error = %v", err)
	}
	if !window.Truncated {
		t.Error("window.Truncated = false, want true at max_repositories cap")
	}
	reasons := map[string]bool{}
	for _, w := range window.Warnings {
		reasons[w.Reason] = true
	}
	if !reasons["org_repositories_truncated"] || !reasons["org_repository_unavailable"] {
		t.Errorf("Warnings = %+v, want org_repositories_truncated and org_repository_unavailable", window.Warnings)
	}

	// 401 on an org repo fails terminal immediately.
	authServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/orgs/example-org/repos" {
			_, _ = w.Write([]byte(`[{"full_name":"example-org/repo-a","html_url":"https://github.com/example-org/repo-a"}]`))
			return
		}
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	t.Cleanup(authServer.Close)
	target.APIBaseURL = authServer.URL
	_, err = (GitHubClient{HTTPClient: authServer.Client()}).FetchWindow(context.Background(), target, "bad-token")
	var terminal *TerminalError
	if !errors.As(err, &terminal) || terminal.Reason != ReasonProviderDenied {
		t.Fatalf("FetchWindow(org 401) = %v, want TerminalError(%s)", err, ReasonProviderDenied)
	}
}

func TestDeadlineCancellationMidWindowCommitsPartial(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/example/repo/actions/runs":
			_, _ = w.Write([]byte(`{"total_count":2,"workflow_runs":[` + githubRunPayload() + `,` +
				`{"id":1002,"workflow_id":42,"name":"Publish","run_attempt":1,"run_number":8,` +
				`"event":"push","status":"completed","conclusion":"success","head_branch":"main",` +
				`"head_sha":"` + fetchTestSHA + `","run_started_at":"2026-10-27T01:00:00Z","updated_at":"2026-10-27T01:05:00Z",` +
				`"html_url":"https://github.com/example/repo/actions/runs/1002","path":".github/workflows/ci.yml",` +
				`"repository":{"full_name":"example/repo","html_url":"https://github.com/example/repo"},` +
				`"actor":{"login":"octocat"}}]}`))
		case "/repos/example/repo/actions/runs/1001/jobs":
			_, _ = w.Write([]byte(`{"total_count":0,"jobs":[]}`))
		case "/repos/example/repo/actions/runs/1001/artifacts":
			_, _ = w.Write([]byte(`{"total_count":0,"artifacts":[]}`))
		case "/repos/example/repo/actions/runs/1002/jobs":
			cancel()
			<-r.Context().Done()
		default:
			t.Errorf("unexpected path after cancel: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	target := githubFetchTarget(server.URL)
	target.MaxRuns = 5
	window, err := (GitHubClient{HTTPClient: server.Client()}).FetchWindow(ctx, target, "fetch-token")
	if err != nil {
		t.Fatalf("FetchWindow(mid-window cancel) error = %v", err)
	}
	if !window.Truncated || len(window.Evidences) != 1 {
		t.Fatalf("window = (truncated=%v, runs=%d), want (true, 1)", window.Truncated, len(window.Evidences))
	}
}

func TestOrgDiscoveryRateLimitMidOrgAndDeadlineCancel(t *testing.T) {
	t.Parallel()

	// 1. Rate-limit on second repo commits first repo partial with RateLimited=true.
	rlServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/orgs/example-org/repos":
			_, _ = w.Write([]byte(`[
				{"full_name":"example-org/repo-a","html_url":"https://github.com/example-org/repo-a"},
				{"full_name":"example-org/repo-b","html_url":"https://github.com/example-org/repo-b"}
			]`))
		case "/repos/example-org/repo-a/actions/runs":
			_, _ = w.Write([]byte(`{"total_count":1,"workflow_runs":[` + githubRunPayload() + `]}`))
		case "/repos/example-org/repo-a/actions/runs/1001/jobs":
			_, _ = w.Write([]byte(`{"total_count":0,"jobs":[]}`))
		case "/repos/example-org/repo-a/actions/runs/1001/artifacts":
			_, _ = w.Write([]byte(`{"total_count":0,"artifacts":[]}`))
		case "/repos/example-org/repo-a/deployments":
			_, _ = w.Write([]byte(`[]`))
		case "/repos/example-org/repo-b/actions/runs":
			w.Header().Set("Retry-After", "60")
			http.Error(w, "rate limited", http.StatusTooManyRequests)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(rlServer.Close)

	target := ResolvedTarget{
		Provider:        ProviderGitHubActions,
		ScopeID:         "ci-cd:github-actions:example-org",
		Organization:    "example-org",
		APIBaseURL:      rlServer.URL,
		MaxRuns:         2,
		MaxJobs:         10,
		MaxArtifacts:    10,
		MaxDeployments:  10,
		MaxRepositories: 10,
	}
	win, err := (GitHubClient{HTTPClient: rlServer.Client()}).FetchWindow(context.Background(), target, "org-tok")
	if err != nil {
		t.Fatalf("FetchWindow(org mid-rate-limit) error = %v", err)
	}
	if !win.RateLimited || len(win.Evidences) != 1 {
		t.Fatalf("org mid-rate-limit = (rateLimited=%v, runs=%d), want (true, 1)", win.RateLimited, len(win.Evidences))
	}

	// 2. Context cancellation before second org repo commits first repo partial.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cancelServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/orgs/example-org/repos":
			_, _ = w.Write([]byte(`[
				{"full_name":"example-org/repo-a","html_url":"https://github.com/example-org/repo-a"},
				{"full_name":"example-org/repo-b","html_url":"https://github.com/example-org/repo-b"}
			]`))
		case "/repos/example-org/repo-a/actions/runs":
			_, _ = w.Write([]byte(`{"total_count":1,"workflow_runs":[` + githubRunPayload() + `]}`))
		case "/repos/example-org/repo-a/actions/runs/1001/jobs":
			_, _ = w.Write([]byte(`{"total_count":0,"jobs":[]}`))
		case "/repos/example-org/repo-a/actions/runs/1001/artifacts":
			_, _ = w.Write([]byte(`{"total_count":0,"artifacts":[]}`))
		case "/repos/example-org/repo-a/deployments":
			_, _ = w.Write([]byte(`[]`))
		case "/repos/example-org/repo-b/actions/runs":
			cancel()
			<-r.Context().Done()
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(cancelServer.Close)
	target.APIBaseURL = cancelServer.URL
	win, err = (GitHubClient{HTTPClient: cancelServer.Client()}).FetchWindow(ctx, target, "org-tok")
	if err != nil {
		t.Fatalf("FetchWindow(org cancel) error = %v", err)
	}
	if !win.RateLimited && !win.Truncated || len(win.Evidences) != 1 {
		t.Fatalf("org cancel = (truncated=%v, rateLimited=%v, runs=%d), want partial with 1 run", win.Truncated, win.RateLimited, len(win.Evidences))
	}

	// 3. Org repos endpoint 403 fails terminal.
	denyServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "forbidden", http.StatusForbidden)
	}))
	t.Cleanup(denyServer.Close)
	target.APIBaseURL = denyServer.URL
	if _, err := (GitHubClient{HTTPClient: denyServer.Client()}).FetchWindow(context.Background(), target, "org-tok"); err == nil {
		t.Error("FetchWindow(org 403) = nil, want terminal error")
	}
}
