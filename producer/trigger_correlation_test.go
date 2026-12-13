// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Regression: an explicit triggering_workflow_run edge is authoritative; the
// same-SHA heuristic must never append a second, guessed upstream.
func TestCorrelateGitHubRunTriggersKeepsExplicitEdge(t *testing.T) {
	t.Parallel()

	evidences := []Evidence{
		{
			RunID: "20", Event: "workflow_run", WorkflowID: "deploy", CommitSHA: fetchTestSHA,
			StartedAt:  "2026-10-27T00:06:00Z",
			Repository: RepositoryEvidence{FullName: "o/r"},
			Triggers:   []TriggerEvidence{{Kind: "workflow_run", SourceProvider: "github_actions", SourceRunID: "900"}},
		},
		{RunID: "10", Event: "push", WorkflowID: "build", CommitSHA: fetchTestSHA, StartedAt: "2026-10-27T00:00:00Z", Repository: RepositoryEvidence{FullName: "o/r"}},
	}
	correlateGitHubRunTriggers(evidences, false)
	if len(evidences[0].Triggers) != 1 || evidences[0].Triggers[0].SourceRunID != "900" {
		t.Errorf("Triggers = %+v, want only the explicit upstream 900", evidences[0].Triggers)
	}
}

// Regression: more than one same-SHA upstream candidate is ambiguous; the
// heuristic fails closed and fabricates no edge.
func TestCorrelateGitHubRunTriggersAmbiguousCandidatesEmitNothing(t *testing.T) {
	t.Parallel()

	evidences := []Evidence{
		{RunID: "30", Event: "workflow_run", WorkflowID: "deploy", CommitSHA: fetchTestSHA, StartedAt: "2026-10-27T00:06:00Z", Repository: RepositoryEvidence{FullName: "o/r"}},
		{RunID: "10", Event: "push", WorkflowID: "build", CommitSHA: fetchTestSHA, StartedAt: "2026-10-27T00:00:00Z", Repository: RepositoryEvidence{FullName: "o/r"}},
		{RunID: "11", Event: "push", WorkflowID: "lint", CommitSHA: fetchTestSHA, StartedAt: "2026-10-27T00:01:00Z", Repository: RepositoryEvidence{FullName: "o/r"}},
	}
	correlateGitHubRunTriggers(evidences, false)
	for _, ev := range evidences {
		if len(ev.Triggers) != 0 {
			t.Errorf("run %s Triggers = %+v, want none for an ambiguous SHA", ev.RunID, ev.Triggers)
		}
	}
}

func TestCorrelateGitHubRunTriggersSingleCandidate(t *testing.T) {
	t.Parallel()

	evidences := []Evidence{
		{RunID: "30", Event: "workflow_run", WorkflowID: "deploy", CommitSHA: fetchTestSHA, StartedAt: "2026-10-27T00:06:00Z", Repository: RepositoryEvidence{FullName: "o/r"}},
		// Same workflow and different SHA / repository never qualify.
		{RunID: "31", Event: "push", WorkflowID: "deploy", CommitSHA: fetchTestSHA, StartedAt: "2026-10-27T00:00:00Z", Repository: RepositoryEvidence{FullName: "o/r"}},
		{RunID: "12", Event: "push", WorkflowID: "lint", CommitSHA: "other", StartedAt: "2026-10-27T00:00:00Z", Repository: RepositoryEvidence{FullName: "o/r"}},
		{RunID: "13", Event: "push", WorkflowID: "lint", CommitSHA: fetchTestSHA, StartedAt: "2026-10-27T00:00:00Z", Repository: RepositoryEvidence{FullName: "o/other"}},
		{RunID: "10", Event: "push", WorkflowID: "build", CommitSHA: fetchTestSHA, StartedAt: "2026-10-27T00:00:00Z", Repository: RepositoryEvidence{FullName: "o/r"}},
	}
	correlateGitHubRunTriggers(evidences, false)
	if len(evidences[0].Triggers) != 1 || evidences[0].Triggers[0].SourceRunID != "10" {
		t.Errorf("Triggers = %+v, want the single upstream 10", evidences[0].Triggers)
	}
	if got := evidences[0].Triggers[0]; got.Kind != "workflow_run" || got.SourceProvider != string(ProviderGitHubActions) {
		t.Errorf("Trigger = %+v, want workflow_run from github_actions", got)
	}
}

func TestCorrelateGitHubRunTriggersRequiresWorkflowIdentity(t *testing.T) {
	t.Parallel()

	// Without a workflow ID the run cannot exclude its own workflow, so the
	// heuristic refuses to guess; empty SHAs never correlate either.
	evidences := []Evidence{
		{RunID: "1", Event: "workflow_run", CommitSHA: fetchTestSHA, StartedAt: "2026-10-27T00:06:00Z"},
		{RunID: "2", Event: "workflow_run", WorkflowID: "w1", CommitSHA: "", StartedAt: "2026-10-27T00:06:00Z"},
		{RunID: "3", Event: "push", WorkflowID: "w2", CommitSHA: fetchTestSHA, StartedAt: "2026-10-27T00:00:00Z"},
	}
	correlateGitHubRunTriggers(evidences, false)
	for _, ev := range evidences {
		if len(ev.Triggers) != 0 {
			t.Errorf("run %s Triggers = %+v, want none", ev.RunID, ev.Triggers)
		}
	}
}

// Regression: referenced_workflows are workflow references (path@sha), not
// upstream run identifiers; they stay on ci.run and never become
// ci.trigger_edge facts with a bogus source_run_id.
func TestNormalizeGitHubReferencedWorkflowsStayOnRun(t *testing.T) {
	t.Parallel()

	ev, err := normalizeGitHubRun(map[string]any{
		"id":          1001,
		"run_number":  8,
		"run_attempt": 1,
		"name":        "Build",
		"event":       "push",
		"head_sha":    fetchTestSHA,
		"repository":  map[string]any{"full_name": "example/repo", "html_url": "https://github.com/example/repo"},
		"referenced_workflows": []any{
			map[string]any{"path": "example/shared/.github/workflows/reusable.yml@v1", "sha": "deadbeef", "ref": "v1"},
		},
	})
	if err != nil {
		t.Fatalf("normalizeGitHubRun() error = %v", err)
	}
	if len(ev.ReferencedWorkflows) != 1 || ev.ReferencedWorkflows[0].SHA != "deadbeef" {
		t.Errorf("ReferencedWorkflows = %+v, want the reusable workflow reference", ev.ReferencedWorkflows)
	}
	if len(ev.Triggers) != 0 {
		t.Errorf("Triggers = %+v, want none derived from referenced_workflows", ev.Triggers)
	}
}

// Regression: two sibling workflow_run runs on the same SHA whose real upstream
// is absent from the window must never infer each other as upstream.
func TestCorrelateGitHubRunTriggersSiblingWorkflowRunsEmitNothing(t *testing.T) {
	t.Parallel()

	evidences := []Evidence{
		{
			RunID: "40", Event: "workflow_run", WorkflowID: "deploy", CommitSHA: fetchTestSHA,
			StartedAt:  "2026-10-27T00:05:00Z",
			Repository: RepositoryEvidence{FullName: "o/r"},
		},
		{
			RunID: "41", Event: "workflow_run", WorkflowID: "notify", CommitSHA: fetchTestSHA,
			StartedAt:  "2026-10-27T00:06:00Z",
			Repository: RepositoryEvidence{FullName: "o/r"},
		},
	}
	correlateGitHubRunTriggers(evidences, false)
	for _, ev := range evidences {
		if len(ev.Triggers) != 0 {
			t.Errorf("sibling workflow_run %s Triggers = %+v, want none", ev.RunID, ev.Triggers)
		}
	}
}

// Regression: a candidate run that started at or after the workflow_run run
// cannot be its upstream trigger.
func TestCorrelateGitHubRunTriggersCandidateNotBeforeCurrentEmitsNothing(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name               string
		currentStartedAt   string
		candidateStartedAt string
	}{
		{
			name:               "candidate started after current",
			currentStartedAt:   "2026-10-27T00:05:00Z",
			candidateStartedAt: "2026-10-27T00:06:00Z",
		},
		{
			name:               "candidate started simultaneously with current",
			currentStartedAt:   "2026-10-27T00:05:00Z",
			candidateStartedAt: "2026-10-27T00:05:00Z",
		},
		{
			name:               "current missing timestamp",
			currentStartedAt:   "",
			candidateStartedAt: "2026-10-27T00:00:00Z",
		},
		{
			name:               "candidate missing timestamp",
			currentStartedAt:   "2026-10-27T00:05:00Z",
			candidateStartedAt: "",
		},
		{
			name:               "candidate invalid timestamp",
			currentStartedAt:   "2026-10-27T00:05:00Z",
			candidateStartedAt: "not-a-timestamp",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			evidences := []Evidence{
				{
					RunID: "40", Event: "workflow_run", WorkflowID: "deploy", CommitSHA: fetchTestSHA,
					StartedAt:  tc.currentStartedAt,
					Repository: RepositoryEvidence{FullName: "o/r"},
				},
				{
					RunID: "10", Event: "push", WorkflowID: "build", CommitSHA: fetchTestSHA,
					StartedAt:  tc.candidateStartedAt,
					Repository: RepositoryEvidence{FullName: "o/r"},
				},
			}
			correlateGitHubRunTriggers(evidences, false)
			if len(evidences[0].Triggers) != 0 {
				t.Errorf("Triggers = %+v, want none", evidences[0].Triggers)
			}
		})
	}
}

// Regression: direct call with runsTruncated=true skips heuristic inference.
func TestCorrelateGitHubRunTriggersTruncatedFlagEmitsNothing(t *testing.T) {
	t.Parallel()

	evidences := []Evidence{
		{RunID: "40", Event: "workflow_run", WorkflowID: "deploy", CommitSHA: fetchTestSHA, StartedAt: "2026-10-27T00:06:00Z", Repository: RepositoryEvidence{FullName: "o/r"}},
		{RunID: "10", Event: "push", WorkflowID: "lint", CommitSHA: fetchTestSHA, StartedAt: "2026-10-27T00:00:00Z", Repository: RepositoryEvidence{FullName: "o/r"}},
	}
	correlateGitHubRunTriggers(evidences, true)
	if len(evidences[0].Triggers) != 0 {
		t.Errorf("Triggers = %+v, want none when runsTruncated=true", evidences[0].Triggers)
	}
}

// Regression: when the repository's runs window is truncated by max_runs or
// pagination, the real upstream may have fallen outside the window; heuristic
// trigger inference must fail closed and emit no edge to an unrelated push run.
func TestCorrelateGitHubRunTriggersTruncatedWindowEmitsNothing(t *testing.T) {
	t.Parallel()

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/example/repo/actions/runs":
			// total_count=3 exceeds MaxRuns=2, so the runs window is truncated.
			_, _ = w.Write([]byte(`{"total_count":3,"workflow_runs":[` +
				`{"id":1002,"workflow_id":43,"name":"Deploy","run_attempt":1,"run_number":9,` +
				`"event":"workflow_run","status":"completed","conclusion":"success","head_branch":"main",` +
				`"head_sha":"` + fetchTestSHA + `","run_started_at":"2026-10-27T00:06:00Z","updated_at":"2026-10-27T00:10:00Z",` +
				`"html_url":"https://github.com/example/repo/actions/runs/1002","path":".github/workflows/deploy.yml",` +
				`"repository":{"full_name":"example/repo","html_url":"https://github.com/example/repo"}},` +
				`{"id":1001,"workflow_id":42,"name":"Lint","run_attempt":1,"run_number":8,` +
				`"event":"push","status":"completed","conclusion":"success","head_branch":"main",` +
				`"head_sha":"` + fetchTestSHA + `","run_started_at":"2026-10-27T00:00:00Z","updated_at":"2026-10-27T00:01:00Z",` +
				`"html_url":"https://github.com/example/repo/actions/runs/1001","path":".github/workflows/lint.yml",` +
				`"repository":{"full_name":"example/repo","html_url":"https://github.com/example/repo"}}]}`))
		case "/repos/example/repo/actions/runs/1002/jobs",
			"/repos/example/repo/actions/runs/1001/jobs":
			_, _ = w.Write([]byte(`{"total_count":0,"jobs":[]}`))
		case "/repos/example/repo/actions/runs/1002/artifacts",
			"/repos/example/repo/actions/runs/1001/artifacts":
			_, _ = w.Write([]byte(`{"total_count":0,"artifacts":[]}`))
		case "/repos/example/repo/deployments":
			_, _ = w.Write([]byte(`[]`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	target := githubFetchTarget(server.URL)
	target.MaxRuns = 2
	window, err := (GitHubClient{HTTPClient: server.Client()}).FetchWindow(context.Background(), target, "fetch-token")
	if err != nil {
		t.Fatalf("FetchWindow() error = %v", err)
	}
	if !window.Truncated {
		t.Fatal("window.Truncated = false, want true")
	}
	for _, ev := range window.Evidences {
		if len(ev.Triggers) != 0 {
			t.Errorf("run %s Triggers = %+v, want none on truncated runs window", ev.RunID, ev.Triggers)
		}
	}
}

func TestCorrelateGitHubRunTriggersUntimestampedCandidateBlocksValidEarlierCandidate(t *testing.T) {
	evidences := []Evidence{
		{
			Provider:   "github_actions",
			RunID:      "500",
			WorkflowID: "50",
			Event:      "workflow_run",
			CommitSHA:  fetchTestSHA,
			StartedAt:  "2026-10-27T01:00:00Z",
			Repository: RepositoryEvidence{FullName: "example/repo"},
		},
		{
			Provider:   "github_actions",
			RunID:      "498",
			WorkflowID: "41",
			Event:      "push",
			CommitSHA:  fetchTestSHA,
			StartedAt:  "2026-10-27T00:30:00Z",
			Repository: RepositoryEvidence{FullName: "example/repo"},
		},
		{
			Provider:   "github_actions",
			RunID:      "499",
			WorkflowID: "42",
			Event:      "push",
			CommitSHA:  fetchTestSHA,
			StartedAt:  "",
			Repository: RepositoryEvidence{FullName: "example/repo"},
		},
	}

	correlateGitHubRunTriggers(evidences, false)
	if len(evidences[0].Triggers) != 0 {
		t.Fatalf("evidences[0].Triggers = %+v, want none when an untimestamped candidate coexists with a valid earlier candidate", evidences[0].Triggers)
	}
}
