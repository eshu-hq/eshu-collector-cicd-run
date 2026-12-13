// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/eshu-hq/eshu-sdk/factschema"
)

func TestFetchGitHubLiveTriggersAndEnvironmentObservations(t *testing.T) {
	t.Parallel()

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/example/repo/actions/runs":
			// Two runs on the same SHA: run 1002 is triggered by workflow_run
			// from upstream run 1001, and run 1001 calls a reusable workflow.
			_, _ = w.Write([]byte(`{"total_count":2,"workflow_runs":[` +
				`{"id":1002,"workflow_id":43,"name":"Deploy","run_attempt":1,"run_number":9,` +
				`"event":"workflow_run","status":"completed","conclusion":"success","head_branch":"main",` +
				`"head_sha":"` + fetchTestSHA + `","run_started_at":"2026-10-27T00:06:00Z","updated_at":"2026-10-27T00:10:00Z",` +
				`"html_url":"https://github.com/example/repo/actions/runs/1002","path":".github/workflows/deploy.yml",` +
				`"repository":{"full_name":"example/repo","html_url":"https://github.com/example/repo"},` +
				`"actor":{"login":"octocat"}},` +
				`{"id":1001,"workflow_id":42,"name":"Build","run_attempt":1,"run_number":8,` +
				`"event":"push","status":"completed","conclusion":"success","head_branch":"main",` +
				`"head_sha":"` + fetchTestSHA + `","run_started_at":"2026-10-27T00:00:00Z","updated_at":"2026-10-27T00:05:00Z",` +
				`"html_url":"https://github.com/example/repo/actions/runs/1001","path":".github/workflows/build.yml",` +
				`"repository":{"full_name":"example/repo","html_url":"https://github.com/example/repo"},` +
				`"actor":{"login":"octocat"},` +
				`"referenced_workflows":[{"path":"example/shared/.github/workflows/reusable.yml@v1","sha":"deadbeef","ref":"v1"}]}]}`))
		case "/repos/example/repo/actions/runs/1002/jobs":
			_, _ = w.Write([]byte(`{"total_count":2,"jobs":[` +
				`{"id":2002,"name":"deploy-prod","status":"completed","conclusion":"success","steps":[]},` +
				`{"id":2003,"name":"verify-staging","status":"completed","conclusion":"success","environment":{"name":"staging"},"steps":[]}]}`))
		case "/repos/example/repo/actions/runs/1002/artifacts":
			_, _ = w.Write([]byte(`{"total_count":0,"artifacts":[]}`))
		case "/repos/example/repo/actions/runs/1001/jobs":
			_, _ = w.Write([]byte(`{"total_count":1,"jobs":[{"id":2001,"name":"build","status":"completed","conclusion":"success","steps":[]}]}`))
		case "/repos/example/repo/actions/runs/1001/artifacts":
			_, _ = w.Write([]byte(`{"total_count":0,"artifacts":[]}`))
		case "/repos/example/repo/deployments":
			_, _ = w.Write([]byte(`[` +
				`{"id":4001,"sha":"` + fetchTestSHA + `","ref":"main","environment":"production","production_environment":true},` +
				`{"id":4002,"sha":"` + fetchTestSHA + `","ref":"main","environment":"canary"}]`))
		case "/repos/example/repo/deployments/4001/statuses":
			// log_url links directly to run 1002 / job 2002.
			_, _ = w.Write([]byte(`[{"id":5001,"state":"success","environment":"production","log_url":"https://github.com/example/repo/actions/runs/1002/job/2002"}]`))
		case "/repos/example/repo/deployments/4002/statuses":
			// log_url links to run 1001 without a job id.
			_, _ = w.Write([]byte(`[{"id":5002,"state":"in_progress","environment":"canary","log_url":"https://github.com/example/repo/actions/runs/1001"}]`))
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

	cfg := loadSingleTargetConfig(t)
	claim := testClaimForScope(t, cfg, fetchTestScope, "gen-live-triggers-env")
	result, err := BuildWindowResult(claim, cfg, window, testAuthorizer{})
	if err != nil {
		t.Fatalf("BuildWindowResult() error = %v", err)
	}

	triggers := map[string]string{}
	referenced := map[string]string{}
	environments := map[string]string{}
	for _, fact := range result.Facts {
		env := factschema.Envelope{FactKind: fact.Kind, SchemaVersion: fact.SchemaVersion, Payload: fact.Payload}
		switch fact.Kind {
		case KindTriggerEdge:
			decoded, err := factschema.DecodeCICDTriggerEdge(env)
			if err != nil {
				t.Fatalf("DecodeCICDTriggerEdge() error = %v", err)
			}
			triggers[decoded.RunID+":"+*decoded.TriggerKind] = *decoded.SourceRunID
		case KindRun:
			decoded, err := factschema.DecodeCICDRun(env)
			if err != nil {
				t.Fatalf("DecodeCICDRun() error = %v", err)
			}
			for _, ref := range decoded.ReferencedWorkflows {
				if ref.Path != nil {
					referenced[decoded.RunID] = *ref.Path
				}
			}
		case KindEnvironmentObservation:
			decoded, err := factschema.DecodeCICDEnvironmentObservation(env)
			if err != nil {
				t.Fatalf("DecodeCICDEnvironmentObservation() error = %v", err)
			}
			jobID := ""
			if decoded.JobID != nil {
				jobID = *decoded.JobID
			}
			status := ""
			if decoded.DeploymentStatus != nil {
				status = *decoded.DeploymentStatus
			}
			environments[decoded.RunID+":"+jobID+":"+*decoded.Environment] = status
		}
	}

	if got := triggers["1002:workflow_run"]; got != "1001" {
		t.Errorf("workflow_run trigger for run 1002 = %q, want upstream 1001 (triggers=%v)", got, triggers)
	}
	if got, ok := triggers["1001:workflow_call"]; ok {
		t.Errorf("workflow_call trigger for run 1001 = %q, want none: referenced_workflows stay on ci.run (triggers=%v)", got, triggers)
	}
	if got := referenced["1001"]; got != "example/shared/.github/workflows/reusable.yml@v1" {
		t.Errorf("ci.run 1001 referenced_workflows path = %q, want the reusable workflow reference", got)
	}
	if got := environments["1002:2002:production"]; got != "success" {
		t.Errorf("job-linked production env = %q, want success (envs=%v)", got, environments)
	}
	if got := environments["1002:2003:staging"]; got != "success" {
		t.Errorf("job-reported staging env = %q, want success (envs=%v)", got, environments)
	}
	if got := environments["1001::canary"]; got != "in_progress" {
		t.Errorf("run-linked canary env = %q, want in_progress (envs=%v)", got, environments)
	}
}

func TestNormalizeGitHubExplicitTriggerFields(t *testing.T) {
	t.Parallel()

	run := map[string]any{
		"id":          1005,
		"run_number":  5,
		"run_attempt": 1,
		"name":        "Downstream",
		"repository":  map[string]any{"full_name": "example/repo", "html_url": "https://github.com/example/repo"},
		"head_sha":    fetchTestSHA,
		"triggering_workflow_run": map[string]any{
			"id": 1004,
		},
		"triggers": []any{
			map[string]any{
				"trigger_kind":    "workflow_dispatch",
				"source_provider": "github_actions",
				"source_run_id":   1003,
			},
		},
	}
	ev, err := normalizeGitHubRun(run)
	if err != nil {
		t.Fatalf("normalizeGitHubRun() error = %v", err)
	}
	if len(ev.Triggers) != 2 {
		t.Fatalf("len(Triggers) = %d, want 2 (%+v)", len(ev.Triggers), ev.Triggers)
	}
	if got := normalizeGitHubJobEnvironment("production"); got != "production" {
		t.Errorf("normalizeGitHubJobEnvironment(string) = %q, want production", got)
	}
	if got := normalizeGitHubJobEnvironment(123); got != "" {
		t.Errorf("normalizeGitHubJobEnvironment(int) = %q, want empty", got)
	}
	if got := encodeHeadCommit(&HeadCommitEvidence{}); got != nil {
		t.Errorf("encodeHeadCommit(empty) = %+v, want nil", got)
	}
	if got, _ := encodePullRequests([]PullRequestEvidence{{}}); len(got) != 0 {
		t.Errorf("encodePullRequests(empty) = %+v, want empty", got)
	}
	if got := encodeReferencedWorkflows([]ReferencedWorkflowEvidence{{}}); len(got) != 0 {
		t.Errorf("encodeReferencedWorkflows(empty) = %+v, want empty", got)
	}
	if got := normalizeGitHubHeadCommit(map[string]any{}); got != nil {
		t.Errorf("normalizeGitHubHeadCommit(empty) = %+v, want nil", got)
	}
	if got := normalizeGitHubPullRequests([]any{"not-a-map", map[string]any{}}); len(got) != 0 {
		t.Errorf("normalizeGitHubPullRequests(empty) = %+v, want empty", got)
	}
	if got := normalizeGitHubReferencedWorkflows([]any{"not-a-map", map[string]any{}}); len(got) != 0 {
		t.Errorf("normalizeGitHubReferencedWorkflows(empty) = %+v, want empty", got)
	}

	// SHA-matched deployment deduplicates against existing job environment and run environment.
	evs := []Evidence{{
		RunID:      "10",
		CommitSHA:  fetchTestSHA,
		Repository: RepositoryEvidence{FullName: "example/repo"},
		Jobs:       []JobEvidence{{ID: "1", Environment: "staging"}},
	}}
	attachDeploymentEnvironments(evs, []DeploymentEvidence{
		{ID: "d1", SHA: fetchTestSHA, Environment: "staging", State: "success", Repository: RepositoryEvidence{FullName: "example/repo"}},
		{ID: "d2", SHA: fetchTestSHA, Environment: "production", State: "success", Repository: RepositoryEvidence{FullName: "example/repo"}},
		{ID: "d3", SHA: fetchTestSHA, Environment: "production", State: "in_progress", Repository: RepositoryEvidence{FullName: "example/repo"}},
	})
	if len(evs[0].Environments) != 1 || evs[0].Environments[0].Environment != "production" {
		t.Errorf("Environments = %+v, want single deduplicated production entry", evs[0].Environments)
	}

	// Trigger normalization edge cases: non-map trigger items are skipped
	// and referenced workflows never become trigger edges.
	trigs := normalizeGitHubRunTriggers(map[string]any{
		"triggers": []any{"bad-item"},
		"referenced_workflows": []any{
			map[string]any{"path": "org/repo/.github/workflows/ci.yml", "sha": "abc123"},
		},
	})
	if len(trigs) != 0 {
		t.Errorf("normalizeGitHubRunTriggers(edges) = %+v, want none", trigs)
	}

	// correlateGitHubRunTriggers skips empty SHA and same workflow, and links
	// the single remaining earlier non-workflow_run same-SHA candidate.
	corrEvs := []Evidence{
		{RunID: "1", Event: "workflow_run", CommitSHA: "", StartedAt: "2026-10-27T00:06:00Z"},
		{RunID: "2", Event: "workflow_run", WorkflowID: "w1", CommitSHA: fetchTestSHA, StartedAt: "2026-10-27T00:06:00Z", Repository: RepositoryEvidence{FullName: "o/r"}},
		{RunID: "3", Event: "push", WorkflowID: "w1", CommitSHA: fetchTestSHA, StartedAt: "2026-10-27T00:00:00Z", Repository: RepositoryEvidence{FullName: "o/r"}},
		{RunID: "4", Event: "push", WorkflowID: "w2", CommitSHA: fetchTestSHA, StartedAt: "2026-10-27T00:00:00Z", Repository: RepositoryEvidence{FullName: "o/r"}},
	}
	correlateGitHubRunTriggers(corrEvs, false)
	if len(corrEvs[1].Triggers) != 1 || corrEvs[1].Triggers[0].SourceRunID != "4" {
		t.Errorf("correlateGitHubRunTriggers(fallback) = %+v, want upstream 4", corrEvs[1].Triggers)
	}
}
