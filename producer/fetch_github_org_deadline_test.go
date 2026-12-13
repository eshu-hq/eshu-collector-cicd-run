// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Regression: when the claim deadline expires mid-repository during org
// discovery, the partial window reports deadline_margin_reached and stays
// out of the rate_limited classification.
func TestFetchGitHubOrgDeadlineIsNotRateLimited(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/orgs/example-org/repos":
			_, _ = w.Write([]byte(`[
				{"full_name":"example/repo","html_url":"https://github.com/example/repo"},
				{"full_name":"example/slow","html_url":"https://github.com/example/slow"}
			]`))
		case "/repos/example/repo/actions/runs":
			_, _ = w.Write([]byte(`{"total_count":1,"workflow_runs":[` + githubRunPayload() + `]}`))
		case "/repos/example/repo/actions/runs/1001/jobs":
			_, _ = w.Write([]byte(`{"total_count":0,"jobs":[]}`))
		case "/repos/example/repo/actions/runs/1001/artifacts":
			_, _ = w.Write([]byte(`{"total_count":0,"artifacts":[]}`))
		case "/repos/example/repo/deployments":
			_, _ = w.Write([]byte(`[]`))
		case "/repos/example/slow/actions/runs":
			// The claim deadline lapses while this repository is in flight.
			cancel()
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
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
		MaxRuns:         1,
		MaxJobs:         10,
		MaxArtifacts:    10,
		MaxDeployments:  10,
		MaxRepositories: 10,
	}
	window, err := (GitHubClient{HTTPClient: server.Client()}).FetchWindow(ctx, target, "org-token")
	if err != nil {
		t.Fatalf("FetchWindow(org deadline) error = %v, want partial window", err)
	}
	if len(window.Evidences) != 1 {
		t.Fatalf("len(Evidences) = %d, want the committed repository's run", len(window.Evidences))
	}
	if window.RateLimited {
		t.Error("window.RateLimited = true, want false for a deadline-caused stop")
	}
	if !window.Truncated {
		t.Error("window.Truncated = false, want true for a deadline-caused stop")
	}
	found := false
	for _, warning := range window.Warnings {
		if warning.Reason == "deadline_margin_reached" {
			found = true
		}
		if warning.Reason == "rate_limited" {
			t.Errorf("unexpected rate_limited warning %+v", warning)
		}
	}
	if !found {
		t.Errorf("Warnings = %+v, want deadline_margin_reached", window.Warnings)
	}
}
