// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"testing"
)

// Regression: an explicit triggering_workflow_run edge is authoritative; the
// same-SHA heuristic must never append a second, guessed upstream.
func TestCorrelateGitHubRunTriggersKeepsExplicitEdge(t *testing.T) {
	t.Parallel()

	evidences := []Evidence{
		{
			RunID: "20", Event: "workflow_run", WorkflowID: "deploy", CommitSHA: fetchTestSHA,
			Repository: RepositoryEvidence{FullName: "o/r"},
			Triggers:   []TriggerEvidence{{Kind: "workflow_run", SourceProvider: "github_actions", SourceRunID: "900"}},
		},
		{RunID: "10", Event: "push", WorkflowID: "build", CommitSHA: fetchTestSHA, Repository: RepositoryEvidence{FullName: "o/r"}},
	}
	correlateGitHubRunTriggers(evidences)
	if len(evidences[0].Triggers) != 1 || evidences[0].Triggers[0].SourceRunID != "900" {
		t.Errorf("Triggers = %+v, want only the explicit upstream 900", evidences[0].Triggers)
	}
}

// Regression: more than one same-SHA upstream candidate is ambiguous; the
// heuristic fails closed and fabricates no edge.
func TestCorrelateGitHubRunTriggersAmbiguousCandidatesEmitNothing(t *testing.T) {
	t.Parallel()

	evidences := []Evidence{
		{RunID: "30", Event: "workflow_run", WorkflowID: "deploy", CommitSHA: fetchTestSHA, Repository: RepositoryEvidence{FullName: "o/r"}},
		{RunID: "10", Event: "push", WorkflowID: "build", CommitSHA: fetchTestSHA, Repository: RepositoryEvidence{FullName: "o/r"}},
		{RunID: "11", Event: "push", WorkflowID: "lint", CommitSHA: fetchTestSHA, Repository: RepositoryEvidence{FullName: "o/r"}},
	}
	correlateGitHubRunTriggers(evidences)
	for _, ev := range evidences {
		if len(ev.Triggers) != 0 {
			t.Errorf("run %s Triggers = %+v, want none for an ambiguous SHA", ev.RunID, ev.Triggers)
		}
	}
}

func TestCorrelateGitHubRunTriggersSingleCandidate(t *testing.T) {
	t.Parallel()

	evidences := []Evidence{
		{RunID: "30", Event: "workflow_run", WorkflowID: "deploy", CommitSHA: fetchTestSHA, Repository: RepositoryEvidence{FullName: "o/r"}},
		// Same workflow and different SHA / repository never qualify.
		{RunID: "31", Event: "push", WorkflowID: "deploy", CommitSHA: fetchTestSHA, Repository: RepositoryEvidence{FullName: "o/r"}},
		{RunID: "12", Event: "push", WorkflowID: "lint", CommitSHA: "other", Repository: RepositoryEvidence{FullName: "o/r"}},
		{RunID: "13", Event: "push", WorkflowID: "lint", CommitSHA: fetchTestSHA, Repository: RepositoryEvidence{FullName: "o/other"}},
		{RunID: "10", Event: "push", WorkflowID: "build", CommitSHA: fetchTestSHA, Repository: RepositoryEvidence{FullName: "o/r"}},
	}
	correlateGitHubRunTriggers(evidences)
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
		{RunID: "1", Event: "workflow_run", CommitSHA: fetchTestSHA},
		{RunID: "2", Event: "workflow_run", WorkflowID: "w1", CommitSHA: ""},
		{RunID: "3", Event: "push", WorkflowID: "w2", CommitSHA: fetchTestSHA},
	}
	correlateGitHubRunTriggers(evidences)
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
