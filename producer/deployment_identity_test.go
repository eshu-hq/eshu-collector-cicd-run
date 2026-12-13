// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// gheRunPayload is a single GitHub Enterprise Server workflow run whose
// repository lives on ghe.example.com, not github.com.
func gheRunPayload() string {
	return `{"total_count":1,"workflow_runs":[{"id":1001,"workflow_id":42,"name":"Publish","run_attempt":1,` +
		`"run_number":7,"event":"push","status":"completed","conclusion":"success",` +
		`"head_branch":"main","head_sha":"` + fetchTestSHA + `",` +
		`"run_started_at":"2026-10-27T00:00:00Z","updated_at":"2026-10-27T00:05:00Z",` +
		`"html_url":"https://ghe.example.com/example/repo/actions/runs/1001",` +
		`"path":".github/workflows/ci.yml",` +
		`"repository":{"full_name":"example/repo","html_url":"https://ghe.example.com/example/repo"},` +
		`"actor":{"login":"octocat"}}]}`
}

// gheDeploymentServer serves a GitHub Enterprise Server REST API under the
// /api/v3 prefix with an optional single run and one deployment.
func gheDeploymentServer(t *testing.T, withRun bool) *httptest.Server {
	t.Helper()
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/api/v3")
		switch path {
		case "/repos/example/repo/actions/runs":
			if withRun {
				_, _ = w.Write([]byte(gheRunPayload()))
				return
			}
			_, _ = w.Write([]byte(`{"total_count":0,"workflow_runs":[]}`))
		case "/repos/example/repo/actions/runs/1001/jobs":
			_, _ = w.Write([]byte(`{"total_count":0,"jobs":[]}`))
		case "/repos/example/repo/actions/runs/1001/artifacts":
			_, _ = w.Write([]byte(`{"total_count":0,"artifacts":[]}`))
		case "/repos/example/repo/deployments":
			_, _ = w.Write([]byte(`[{"id":4001,"sha":"` + fetchTestSHA + `","ref":"main","environment":"production"}]`))
		case "/repos/example/repo/deployments/4001/statuses":
			_, _ = w.Write([]byte(`[{"id":5001,"state":"success","environment":"production"}]`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
}

// Regression: on a single-repo GitHub Enterprise target whose source_uri
// defaults to https://github.com/<repo>, ci.deployment_event must carry the
// exact repository_id and provider_repository_id that ci.run and
// ci.pipeline_definition carry, so all three join the same repository.
func TestFetchGitHubEnterpriseDeploymentIdentityMatchesRuns(t *testing.T) {
	t.Parallel()

	server := gheDeploymentServer(t, true)
	t.Cleanup(server.Close)

	target := githubFetchTarget(server.URL + "/api/v3")
	window, err := (GitHubClient{HTTPClient: server.Client()}).FetchWindow(context.Background(), target, "fetch-token")
	if err != nil {
		t.Fatalf("FetchWindow() error = %v", err)
	}
	cfg := loadSingleTargetConfig(t)
	claim := testClaimForScope(t, cfg, fetchTestScope, "gen-ghe-identity")
	result, err := BuildWindowResult(claim, cfg, window, testAuthorizer{})
	if err != nil {
		t.Fatalf("BuildWindowResult() error = %v", err)
	}

	wantRepoID := canonicalRepositoryID("https://ghe.example.com/example/repo")
	const wantProviderRepoID = "ghe.example.com/example/repo"
	seen := map[string]bool{}
	for _, fact := range result.Facts {
		switch fact.Kind {
		case KindRun, KindPipelineDefinition, KindDeploymentEvent:
		default:
			continue
		}
		seen[fact.Kind] = true
		if got := fact.Payload["repository_id"]; got != wantRepoID {
			t.Errorf("%s repository_id = %v, want %s", fact.Kind, got, wantRepoID)
		}
		if got := fact.Payload["provider_repository_id"]; got != wantProviderRepoID {
			t.Errorf("%s provider_repository_id = %v, want %s", fact.Kind, got, wantProviderRepoID)
		}
	}
	for _, kind := range []string{KindRun, KindPipelineDefinition, KindDeploymentEvent} {
		if !seen[kind] {
			t.Errorf("missing %s fact; kinds seen = %v", kind, seen)
		}
	}
}

// Regression: with zero runs, a GitHub Enterprise deployment derives its
// repository host from api_base_url, never from the github.com source_uri
// default, so it joins the same repository_id later runs will carry.
func TestFetchGitHubEnterpriseZeroRunDeploymentIdentity(t *testing.T) {
	t.Parallel()

	server := gheDeploymentServer(t, false)
	t.Cleanup(server.Close)

	target := githubFetchTarget(server.URL + "/api/v3")
	window, err := (GitHubClient{HTTPClient: server.Client()}).FetchWindow(context.Background(), target, "fetch-token")
	if err != nil {
		t.Fatalf("FetchWindow() error = %v", err)
	}
	if len(window.Deployments) != 1 {
		t.Fatalf("len(window.Deployments) = %d, want 1", len(window.Deployments))
	}
	cfg := loadSingleTargetConfig(t)
	claim := testClaimForScope(t, cfg, fetchTestScope, "gen-ghe-zero-run")
	result, err := BuildWindowResult(claim, cfg, window, testAuthorizer{})
	if err != nil {
		t.Fatalf("BuildWindowResult() error = %v", err)
	}
	wantRepoID := canonicalRepositoryID("https://127.0.0.1/example/repo")
	found := false
	for _, fact := range result.Facts {
		if fact.Kind != KindDeploymentEvent {
			continue
		}
		found = true
		if got := fact.Payload["repository_id"]; got != wantRepoID {
			t.Errorf("deployment repository_id = %v, want %s (api_base_url host)", got, wantRepoID)
		}
		if got := fact.Payload["provider_repository_id"]; got != "127.0.0.1/example/repo" {
			t.Errorf("deployment provider_repository_id = %v, want 127.0.0.1/example/repo", got)
		}
	}
	if !found {
		t.Fatal("no ci.deployment_event fact emitted")
	}
}

func TestDeploymentRepositoryEvidence(t *testing.T) {
	t.Parallel()

	runRepo := RepositoryEvidence{FullName: "example/repo", HTMLURL: "https://ghe.example.com/example/repo"}
	tests := []struct {
		name        string
		target      ResolvedTarget
		repoHTMLURL string
		window      Window
		want        RepositoryEvidence
	}{
		{
			name:   "runs present reuse the run repository verbatim",
			target: ResolvedTarget{Repository: "example/repo", APIBaseURL: "https://api.github.com", SourceURI: "https://github.com/example/repo"},
			window: Window{Evidences: []Evidence{{RunID: "1", Repository: runRepo}}},
			want:   runRepo,
		},
		{
			name:   "github.com api host maps to github.com",
			target: ResolvedTarget{Repository: "example/repo", APIBaseURL: "https://api.github.com"},
			want:   RepositoryEvidence{FullName: "example/repo", HTMLURL: "https://github.com/example/repo"},
		},
		{
			name:   "ghe cloud api host maps to tenant host",
			target: ResolvedTarget{Repository: "example/repo", APIBaseURL: "https://api.tenant.ghe.com", SourceURI: "https://github.com/example/repo"},
			want:   RepositoryEvidence{FullName: "example/repo", HTMLURL: "https://tenant.ghe.com/example/repo"},
		},
		{
			name:   "ghe server api prefix keeps the server host",
			target: ResolvedTarget{Repository: "/example/repo/", APIBaseURL: "https://ghe.example.com/api/v3", SourceURI: "https://github.com/example/repo"},
			want:   RepositoryEvidence{FullName: "example/repo", HTMLURL: "https://ghe.example.com/example/repo"},
		},
		{
			name:        "zero runs prefer the org-discovered repository url",
			target:      ResolvedTarget{Repository: "example/repo", APIBaseURL: "https://ghe.example.com/api/v3"},
			repoHTMLURL: "https://ghe.example.com/example/repo",
			want:        RepositoryEvidence{FullName: "example/repo", HTMLURL: "https://ghe.example.com/example/repo"},
		},
		{
			name:   "unparseable api base falls back to github.com",
			target: ResolvedTarget{Repository: "example/repo", APIBaseURL: ""},
			want:   RepositoryEvidence{FullName: "example/repo", HTMLURL: "https://github.com/example/repo"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			window := tt.window
			if got := deploymentRepositoryEvidence(tt.target, tt.repoHTMLURL, &window); got != tt.want {
				t.Errorf("deploymentRepositoryEvidence() = %+v, want %+v", got, tt.want)
			}
		})
	}
}
