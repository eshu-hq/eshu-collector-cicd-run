// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

func TestParseNextLinkAndSameOriginValidation(t *testing.T) {
	t.Parallel()

	header := `<https://api.github.com/repos/o/r/actions/runs?page=1>; rel="prev", <https://api.github.com/repos/o/r/actions/runs?page=3>; rel="next", <https://api.github.com/repos/o/r/actions/runs?page=5>; rel="last"`
	if got := parseNextLink(header); got != "https://api.github.com/repos/o/r/actions/runs?page=3" {
		t.Errorf("parseNextLink() = %q, want page=3", got)
	}
	if got := parseNextLink(`<https://api.github.com/repos/o/r/actions/runs?page=1>; rel="prev"`); got != "" {
		t.Errorf("parseNextLink(no next) = %q, want empty", got)
	}
	if _, err := validateSameOriginLink("https://api.github.com", "https://evil.example/steal"); err == nil {
		t.Error("validateSameOriginLink(cross-origin) = nil, want rejection")
	}
	if _, err := validateSameOriginLink("https://api.github.com", "https://user:pass@api.github.com/next"); err == nil {
		t.Error("validateSameOriginLink(userinfo) = nil, want rejection")
	}
	if got := clampPerPage(500); got != 100 {
		t.Errorf("clampPerPage(500) = %d, want 100", got)
	}
	if got := clampPerPage(25); got != 25 {
		t.Errorf("clampPerPage(25) = %d, want 25", got)
	}
	if got := clampPerPage(0); got != 1 {
		t.Errorf("clampPerPage(0) = %d, want 1", got)
	}
	if got := parseNextLink(`malformed; rel="next", <>; rel="next", <https://api.github.com/ok>; bogus; rel="next"`); got != "https://api.github.com/ok" {
		t.Errorf("parseNextLink(mixed) = %q, want https://api.github.com/ok", got)
	}
	if _, err := validateSameOriginLink("://bad-base", "https://api.github.com/next"); err == nil {
		t.Error("validateSameOriginLink(bad base) = nil, want error")
	}
	// Cyclic Link header stops cleanly.
	h := http.Header{"Link": []string{`<https://api.github.com/page?p=1>; rel="next"`}}
	visited := map[string]bool{"https://api.github.com/page?p=1": true}
	if next, err := nextPageURL("https://api.github.com", h, visited); err != nil || next != "" {
		t.Errorf("nextPageURL(cyclic) = (%q, %v), want empty nil", next, err)
	}
}

func TestFetchGitLabPaginatesPipelinesAndJobs(t *testing.T) {
	t.Parallel()

	var serverURL string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if perPage, err := strconv.Atoi(r.URL.Query().Get("per_page")); err == nil && perPage > 100 {
			t.Errorf("gitlab %s sent per_page=%d, must be <= 100", r.URL.Path, perPage)
		}
		page := r.URL.Query().Get("page")
		if page == "" {
			page = "1"
		}
		switch r.URL.EscapedPath() {
		case "/projects/eshu-hq%2Fdemo/pipelines":
			w.Header().Set("X-Total", "2")
			if page == "1" {
				w.Header().Set("Link", fmt.Sprintf(`<%s/projects/eshu-hq%%2Fdemo/pipelines?per_page=2&page=2>; rel="next"`, serverURL))
				_, _ = w.Write([]byte(`[{"id":41}]`))
				return
			}
			_, _ = w.Write([]byte(`[{"id":42}]`))
		case "/projects/eshu-hq%2Fdemo/pipelines/41":
			_, _ = w.Write([]byte(`{"id":41,"iid":1,"status":"success","source":"push","ref":"main","sha":"` + fetchTestSHA + `","web_url":"https://gitlab.com/eshu-hq/demo/-/pipelines/41"}`))
		case "/projects/eshu-hq%2Fdemo/pipelines/42":
			_, _ = w.Write([]byte(`{"id":42,"iid":2,"status":"success","source":"push","ref":"main","sha":"` + fetchTestSHA + `","web_url":"https://gitlab.com/eshu-hq/demo/-/pipelines/42"}`))
		case "/projects/eshu-hq%2Fdemo/pipelines/41/jobs":
			w.Header().Set("X-Total", "2")
			if page == "1" {
				w.Header().Set("Link", fmt.Sprintf(`<%s/projects/eshu-hq%%2Fdemo/pipelines/41/jobs?per_page=100&page=2>; rel="next"`, serverURL))
				_, _ = w.Write([]byte(`[{"id":1,"name":"j1","status":"success"}]`))
				return
			}
			_, _ = w.Write([]byte(`[{"id":2,"name":"j2","status":"success"}]`))
		case "/projects/eshu-hq%2Fdemo/pipelines/42/jobs":
			_, _ = w.Write([]byte(`[]`))
		default:
			t.Errorf("unexpected gitlab path %s", r.URL.EscapedPath())
			http.NotFound(w, r)
		}
	}))
	serverURL = server.URL
	t.Cleanup(server.Close)

	target := ResolvedTarget{
		Provider:   ProviderGitLabCI,
		ScopeID:    "gitlab-ci://gitlab.com/eshu-hq/demo",
		Repository: "eshu-hq/demo",
		APIBaseURL: server.URL,
		MaxRuns:    2,
		MaxJobs:    500,
	}
	window, err := (GitLabClient{HTTPClient: server.Client()}).FetchWindow(context.Background(), target, "gl-token")
	if err != nil {
		t.Fatalf("GitLabClient.FetchWindow() error = %v", err)
	}
	if len(window.Evidences) != 2 || len(window.Evidences[0].Jobs) != 2 {
		t.Fatalf("GitLab paginated window = (%d pipelines, %d jobs), want (2, 2)", len(window.Evidences), len(window.Evidences[0].Jobs))
	}
}

func TestBuildWindowResultScopeWarningsWithoutRuns(t *testing.T) {
	t.Parallel()

	cfg := loadSingleTargetConfig(t)
	claim := testClaimForScope(t, cfg, fetchTestScope, "gen-scope-warn")
	window := Window{
		Provider:    ProviderGitHubActions,
		Truncated:   true,
		RateLimited: true,
		Warnings: []WarningEvidence{{
			Key:     "deployments:permission_denied",
			Reason:  "deployment_permission_denied",
			Message: "deployments read refused",
		}},
	}
	res, err := BuildWindowResult(claim, cfg, window, testAuthorizer{})
	if err != nil {
		t.Fatalf("BuildWindowResult(scope warnings) error = %v", err)
	}
	if len(res.Facts) != 3 {
		t.Errorf("len(Facts) = %d, want 3 scope warnings (permission + rate_limited + runs_truncated)", len(res.Facts))
	}
}

func TestPaginationOverflowCrossOriginAndDeploymentErrors(t *testing.T) {
	t.Parallel()

	// Overflow slicing + cross-origin Link header + deployment missing fields + deployment rate limit.
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/example/repo/actions/runs":
			// Return 2 runs when MaxRuns=1 to exercise overflow slice.
			w.Header().Set("Link", `<https://evil.example/next>; rel="next"`)
			_, _ = w.Write([]byte(`{"total_count":3,"workflow_runs":[` + githubRunPayload() + `,` + githubRunPayload() + `]}`))
		case "/repos/example/repo/actions/runs/1001/jobs":
			// Cross-origin link on jobs stops cleanly and marks JobsPartial.
			w.Header().Set("Link", `<https://evil.example/jobs?page=2>; rel="next"`)
			_, _ = w.Write([]byte(`{"total_count":1,"jobs":[{"id":2001,"name":"j1","status":"completed","steps":[]}]}`))
		case "/repos/example/repo/actions/runs/1001/artifacts":
			// Overflow slice on artifacts when MaxArtifacts=1.
			_, _ = w.Write([]byte(`{"total_count":2,"artifacts":[` +
				`{"id":3001,"name":"a1","digest":"sha256:a","workflow_run":{"id":1001,"head_sha":"` + fetchTestSHA + `"}},` +
				`{"id":3002,"name":"a2","digest":"sha256:b","workflow_run":{"id":1001,"head_sha":"` + fetchTestSHA + `"}}]}`))
		case "/repos/example/repo/deployments":
			// Overflow slice on deployments + one missing required field.
			_, _ = w.Write([]byte(`[` +
				`{"id":4001},` +
				`{"id":4002,"sha":"` + fetchTestSHA + `","environment":"prod"},` +
				`{"id":4003,"sha":"` + fetchTestSHA + `","environment":"staging"}]`))
		case "/repos/example/repo/deployments/4002/statuses":
			w.Header().Set("Link", `<https://evil.example/statuses?page=2>; rel="next"`)
			_, _ = w.Write([]byte(`[{"id":5001,"state":"success","environment":"prod"}]`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	target := githubFetchTarget(server.URL)
	target.MaxRuns = 1
	target.MaxJobs = 10
	target.MaxArtifacts = 1
	target.MaxDeployments = 2
	win, err := (GitHubClient{HTTPClient: server.Client()}).FetchWindow(context.Background(), target, "tok")
	if err != nil {
		t.Fatalf("FetchWindow(overflow) error = %v", err)
	}
	if !win.Truncated || len(win.Evidences) != 1 {
		t.Fatalf("win = (truncated=%v, runs=%d), want (true, 1)", win.Truncated, len(win.Evidences))
	}
	if !win.Evidences[0].JobsPartial || !win.Evidences[0].ArtifactsPartial {
		t.Errorf("partial flags = (jobs=%v, artifacts=%v), want (true, true)",
			win.Evidences[0].JobsPartial, win.Evidences[0].ArtifactsPartial)
	}
	if len(win.Evidences[0].Artifacts) != 1 {
		t.Errorf("len(Artifacts) = %d, want 1 after overflow slice", len(win.Evidences[0].Artifacts))
	}

	// Rate limit during deployments commits runs partial with RateLimited=true.
	rlDeploy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/example/repo/actions/runs":
			_, _ = w.Write([]byte(`{"total_count":1,"workflow_runs":[` + githubRunPayload() + `]}`))
		case "/repos/example/repo/actions/runs/1001/jobs":
			_, _ = w.Write([]byte(`{"total_count":0,"jobs":[]}`))
		case "/repos/example/repo/actions/runs/1001/artifacts":
			_, _ = w.Write([]byte(`{"total_count":0,"artifacts":[]}`))
		case "/repos/example/repo/deployments":
			w.Header().Set("Retry-After", "30")
			http.Error(w, "throttled", http.StatusTooManyRequests)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(rlDeploy.Close)
	target.APIBaseURL = rlDeploy.URL
	win, err = (GitHubClient{HTTPClient: rlDeploy.Client()}).FetchWindow(context.Background(), target, "tok")
	if err != nil {
		t.Fatalf("FetchWindow(deploy 429) error = %v", err)
	}
	if !win.RateLimited || len(win.Evidences) != 1 {
		t.Fatalf("deploy 429 = (rateLimited=%v, runs=%d), want (true, 1)", win.RateLimited, len(win.Evidences))
	}

	// GitLab overflow slice + cross-origin Link header.
	glServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/projects/eshu-hq%2Fdemo/pipelines":
			_, _ = w.Write([]byte(`[{"id":41},{"id":42}]`))
		case "/projects/eshu-hq%2Fdemo/pipelines/41":
			_, _ = w.Write([]byte(`{"id":41,"iid":1,"status":"success","source":"push","ref":"main","sha":"` + fetchTestSHA + `","web_url":"https://gitlab.com/eshu-hq/demo/-/pipelines/41"}`))
		case "/projects/eshu-hq%2Fdemo/pipelines/41/jobs":
			w.Header().Set("Link", `<https://evil.example/jobs?page=2>; rel="next"`)
			_, _ = w.Write([]byte(`[{"id":1,"name":"j1","status":"success"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(glServer.Close)
	glTarget := ResolvedTarget{
		Provider:   ProviderGitLabCI,
		ScopeID:    "gitlab-ci://gitlab.com/eshu-hq/demo",
		Repository: "eshu-hq/demo",
		APIBaseURL: glServer.URL,
		MaxRuns:    1,
		MaxJobs:    10,
	}
	glWin, err := (GitLabClient{HTTPClient: glServer.Client()}).FetchWindow(context.Background(), glTarget, "gl-tok")
	if err != nil {
		t.Fatalf("GitLabClient.FetchWindow(overflow) error = %v", err)
	}
	if len(glWin.Evidences) != 1 || !glWin.Evidences[0].JobsPartial {
		t.Errorf("glWin = (runs=%d, jobsPartial=%v), want (1, true)", len(glWin.Evidences), glWin.Evidences[0].JobsPartial)
	}
}

func TestFetchGitHubPaginatesRunsJobsArtifactsAndDeployments(t *testing.T) {
	t.Parallel()

	var serverURL string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if perPage, err := strconv.Atoi(r.URL.Query().Get("per_page")); err == nil && perPage > 100 {
			t.Errorf("endpoint %s sent per_page=%d, must be <= 100", r.URL.Path, perPage)
		}
		page := r.URL.Query().Get("page")
		if page == "" {
			page = "1"
		}
		switch r.URL.Path {
		case "/repos/example/repo/actions/runs":
			if page == "1" {
				w.Header().Set("Link", fmt.Sprintf(`<%s/repos/example/repo/actions/runs?per_page=2&page=2>; rel="next"`, serverURL))
				_, _ = w.Write([]byte(`{"total_count":2,"workflow_runs":[` + githubRunPayload() + `]}`))
				return
			}
			_, _ = w.Write([]byte(`{"total_count":2,"workflow_runs":[` +
				`{"id":1002,"workflow_id":42,"name":"Publish","run_attempt":1,"run_number":8,` +
				`"event":"push","status":"completed","conclusion":"success","head_branch":"main",` +
				`"head_sha":"` + fetchTestSHA + `","run_started_at":"2026-10-27T01:00:00Z","updated_at":"2026-10-27T01:05:00Z",` +
				`"html_url":"https://github.com/example/repo/actions/runs/1002","path":".github/workflows/ci.yml",` +
				`"repository":{"full_name":"example/repo","html_url":"https://github.com/example/repo"},` +
				`"actor":{"login":"octocat"}}]}`))
		case "/repos/example/repo/actions/runs/1001/jobs":
			if page == "1" {
				w.Header().Set("Link", fmt.Sprintf(`<%s/repos/example/repo/actions/runs/1001/jobs?per_page=100&page=2>; rel="next"`, serverURL))
				_, _ = w.Write([]byte(`{"total_count":2,"jobs":[{"id":2001,"name":"build-1","status":"completed","conclusion":"success","steps":[]}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"total_count":2,"jobs":[{"id":2002,"name":"build-2","status":"completed","conclusion":"success","steps":[]}]}`))
		case "/repos/example/repo/actions/runs/1001/artifacts":
			if page == "1" {
				w.Header().Set("Link", fmt.Sprintf(`<%s/repos/example/repo/actions/runs/1001/artifacts?per_page=100&page=2>; rel="next"`, serverURL))
				_, _ = w.Write([]byte(`{"total_count":2,"artifacts":[{"id":3001,"name":"art-1","size_in_bytes":10,"digest":"sha256:a","workflow_run":{"id":1001,"head_sha":"` + fetchTestSHA + `"}}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"total_count":2,"artifacts":[{"id":3002,"name":"art-2","size_in_bytes":20,"digest":"sha256:b","workflow_run":{"id":1001,"head_sha":"` + fetchTestSHA + `"}}]}`))
		case "/repos/example/repo/actions/runs/1002/jobs":
			_, _ = w.Write([]byte(`{"total_count":0,"jobs":[]}`))
		case "/repos/example/repo/actions/runs/1002/artifacts":
			_, _ = w.Write([]byte(`{"total_count":0,"artifacts":[]}`))
		case "/repos/example/repo/deployments":
			if page == "1" {
				w.Header().Set("Link", fmt.Sprintf(`<%s/repos/example/repo/deployments?per_page=10&page=2>; rel="next"`, serverURL))
				_, _ = w.Write([]byte(`[{"id":4001,"sha":"` + fetchTestSHA + `","environment":"staging"}]`))
				return
			}
			_, _ = w.Write([]byte(`[{"id":4002,"sha":"` + fetchTestSHA + `","environment":"production"}]`))
		case "/repos/example/repo/deployments/4001/statuses":
			_, _ = w.Write([]byte(`[{"id":5001,"state":"success","environment":"staging"}]`))
		case "/repos/example/repo/deployments/4002/statuses":
			_, _ = w.Write([]byte(`[{"id":5002,"state":"success","environment":"production"}]`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	serverURL = server.URL
	t.Cleanup(server.Close)

	target := githubFetchTarget(server.URL)
	target.MaxRuns = 2
	target.MaxJobs = 500
	target.MaxArtifacts = 500
	target.MaxDeployments = 10

	window, err := (GitHubClient{HTTPClient: server.Client()}).FetchWindow(context.Background(), target, "fetch-token")
	if err != nil {
		t.Fatalf("FetchWindow() error = %v", err)
	}
	if len(window.Evidences) != 2 {
		t.Fatalf("len(Evidences) = %d, want 2 paginated runs", len(window.Evidences))
	}
	if len(window.Evidences[0].Jobs) != 2 {
		t.Errorf("len(Jobs) = %d, want 2 paginated jobs", len(window.Evidences[0].Jobs))
	}
	if len(window.Evidences[0].Artifacts) != 2 {
		t.Errorf("len(Artifacts) = %d, want 2 paginated artifacts", len(window.Evidences[0].Artifacts))
	}
	if len(window.Evidences[0].Deployments) != 2 {
		t.Errorf("len(Deployments) = %d, want 2 paginated deployments", len(window.Evidences[0].Deployments))
	}
}

func TestFetchGitHubZeroRunsStillFetchesDeployments(t *testing.T) {
	t.Parallel()

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/example/repo/actions/runs":
			_, _ = w.Write([]byte(`{"total_count":0,"workflow_runs":[]}`))
		case "/repos/example/repo/deployments":
			_, _ = w.Write([]byte(githubDeploymentsPayload()))
		case "/repos/example/repo/deployments/4001/statuses":
			_, _ = w.Write([]byte(githubDeploymentStatusesPayload()))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	window, err := (GitHubClient{HTTPClient: server.Client()}).FetchWindow(
		context.Background(), githubFetchTarget(server.URL), "fetch-token")
	if err != nil {
		t.Fatalf("FetchWindow() error = %v", err)
	}
	if len(window.Evidences) != 0 {
		t.Fatalf("len(Evidences) = %d, want 0", len(window.Evidences))
	}
	if len(window.Deployments) != 1 || window.Deployments[0].ID != "4001" {
		t.Fatalf("window.Deployments = %+v, want deployment 4001 even when zero runs returned", window.Deployments)
	}

	// BuildWindowResult must emit ci.deployment_event with canonical repo IDs and FreshnessHint.
	config := loadSingleTargetConfig(t)
	claim := testClaimForScope(t, config, fetchTestScope, "gen-zero-runs-deploy")
	result, err := BuildWindowResult(claim, config, window, testAuthorizer{})
	if err != nil {
		t.Fatalf("BuildWindowResult() error = %v", err)
	}
	if len(result.Facts) != 1 || result.Facts[0].Kind != KindDeploymentEvent {
		t.Fatalf("result.Facts = %+v, want 1 ci.deployment_event", result.Facts)
	}
	if result.Generation.FreshnessHint == "" {
		t.Error("Generation.FreshnessHint is empty for zero-run deployment window")
	}
	if got := result.Facts[0].Payload["repository_id"]; got == "" || got == nil {
		t.Errorf("ci.deployment_event repository_id = %v, want non-empty canonical id", got)
	}
	if got := result.Facts[0].Payload["provider_repository_id"]; got == "" || got == nil {
		t.Errorf("ci.deployment_event provider_repository_id = %v, want non-empty provider locator", got)
	}
}
