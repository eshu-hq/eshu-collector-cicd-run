// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/eshu-hq/eshu-sdk/factschema"
	cicdrunv1 "github.com/eshu-hq/eshu-sdk/factschema/cicdrun/v1"
)

// TestTypedAndMapBuiltKindPartition pins Arbiter Decision 5 on
// eshu-collector-cicd-run#30:
//   - All 6 emitted typed ci_cd_run kinds encode through factschema.EncodeCICD*
//     and round-trip cleanly through factschema.DecodeCICD*.
//   - ci.workflow_image_evidence is the 7th typed ci_cd_run kind in factschema,
//     excluded from this collector because it is git-collector-owned.
//   - ci.pipeline_definition, ci.job, and ci.warning are intentionally untyped
//     in factschema/cicdrun/v1 and stay map-built here.
func TestTypedAndMapBuiltKindPartition(t *testing.T) {
	t.Parallel()

	config := loadSingleTargetConfig(t)
	claim := testClaimForScope(t, config, "ci-cd:github-actions:example-org/example-repo", "gen-typed-partition")
	result, err := BuildResult(claim, config, goldenGitHubEvidence(), testAuthorizer{})
	if err != nil {
		t.Fatalf("BuildResult() error = %v", err)
	}

	typedKinds := map[string]bool{
		KindRun:                    false,
		KindArtifact:               false,
		KindEnvironmentObservation: false,
		KindDeploymentEvent:        false,
		KindTriggerEdge:            false,
		KindStep:                   false,
	}
	mapBuiltKinds := map[string]bool{
		KindPipelineDefinition: false,
		KindJob:                false,
		KindWarning:            false,
	}

	for _, fact := range result.Facts {
		env := factschema.Envelope{
			FactKind:      fact.Kind,
			SchemaVersion: fact.SchemaVersion,
			Payload:       fact.Payload,
		}
		switch fact.Kind {
		case KindRun:
			decoded, err := factschema.DecodeCICDRun(env)
			if err != nil {
				t.Fatalf("DecodeCICDRun() error = %v", err)
			}
			if decoded.RunID != "123456" {
				t.Errorf("decoded RunID = %q, want 123456", decoded.RunID)
			}
			typedKinds[fact.Kind] = true
		case KindArtifact:
			if _, err := factschema.DecodeCICDArtifact(env); err != nil {
				t.Fatalf("DecodeCICDArtifact() error = %v", err)
			}
			typedKinds[fact.Kind] = true
		case KindEnvironmentObservation:
			if _, err := factschema.DecodeCICDEnvironmentObservation(env); err != nil {
				t.Fatalf("DecodeCICDEnvironmentObservation() error = %v", err)
			}
			typedKinds[fact.Kind] = true
		case KindDeploymentEvent:
			decoded, err := factschema.DecodeCICDDeploymentEvent(env)
			if err != nil {
				t.Fatalf("DecodeCICDDeploymentEvent() error = %v", err)
			}
			if decoded.RepositoryID == nil || *decoded.RepositoryID == "" {
				t.Error("decoded DeploymentEvent.RepositoryID is empty")
			}
			if decoded.ProviderRepositoryID == nil || *decoded.ProviderRepositoryID == "" {
				t.Error("decoded DeploymentEvent.ProviderRepositoryID is empty")
			}
			typedKinds[fact.Kind] = true
		case KindTriggerEdge:
			if _, err := factschema.DecodeCICDTriggerEdge(env); err != nil {
				t.Fatalf("DecodeCICDTriggerEdge() error = %v", err)
			}
			typedKinds[fact.Kind] = true
		case KindStep:
			if _, err := factschema.DecodeCICDStep(env); err != nil {
				t.Fatalf("DecodeCICDStep() error = %v", err)
			}
			typedKinds[fact.Kind] = true
		case KindPipelineDefinition, KindJob, KindWarning:
			// Explicitly pinned as map-built (untyped in factschema/cicdrun/v1).
			if fact.Payload == nil {
				t.Errorf("map-built kind %q has nil payload", fact.Kind)
			}
			if _, ok := fact.Payload["provider"]; !ok {
				t.Errorf("map-built kind %q missing provider key", fact.Kind)
			}
			mapBuiltKinds[fact.Kind] = true
		default:
			t.Errorf("unexpected emitted kind %q", fact.Kind)
		}
	}

	for kind, seen := range typedKinds {
		if !seen {
			t.Errorf("typed kind %q was not emitted/decoded", kind)
		}
	}
	for kind, seen := range mapBuiltKinds {
		if !seen {
			t.Errorf("map-built kind %q was not emitted", kind)
		}
	}

	// Verify the 7th typed kind (ci.workflow_image_evidence) has an SDK encoder
	// and remains excluded from this collector's contract.
	if _, err := factschema.EncodeCICDWorkflowImageEvidence(cicdrunv1.WorkflowImageEvidence{
		RepositoryID: "repository:r_00000000",
		WorkflowPath: stringPtr(".github/workflows/ci.yml"),
	}); err != nil {
		t.Fatalf("EncodeCICDWorkflowImageEvidence() error = %v", err)
	}
	for _, emitted := range EmittedKinds() {
		if emitted == KindWorkflowImageEvidence {
			t.Fatalf("%s must stay excluded from EmittedKinds()", KindWorkflowImageEvidence)
		}
	}
}

func TestRunFactCapturesExpandedV1RC24Fields(t *testing.T) {
	t.Parallel()

	rawRun := `{
		"id": 9001,
		"workflow_id": 77,
		"name": "Release",
		"path": ".github/workflows/release.yml",
		"run_attempt": 2,
		"run_number": 19,
		"event": "pull_request",
		"status": "completed",
		"conclusion": "success",
		"head_branch": "feat/demo",
		"head_sha": "1111222233334444555566667777888899990000",
		"run_started_at": "2026-10-27T00:00:00Z",
		"updated_at": "2026-10-27T00:05:00Z",
		"html_url": "https://github.com/example-org/example-repo/actions/runs/9001",
		"repository": {
			"full_name": "example-org/example-repo",
			"html_url": "https://github.com/example-org/example-repo"
		},
		"actor": {"login": "octocat"},
		"triggering_actor": {"login": "release-bot"},
		"head_commit": {
			"id": "1111222233334444555566667777888899990000",
			"tree_id": "aaaa22223333444455556666777788889999bbbb",
			"message": "secret free-text message that must not persist",
			"timestamp": "2026-10-26T23:59:00Z",
			"author": {"name": "Alice Author", "email": "alice@example.invalid"},
			"committer": {"name": "GitHub", "email": "noreply@example.invalid"}
		},
		"pull_requests": [{
			"id": 55501,
			"number": 42,
			"url": "https://api.github.com/repos/example-org/example-repo/pulls/42?token=secret",
			"head": {"ref": "feat/demo", "sha": "1111222233334444555566667777888899990000"},
			"base": {"ref": "main", "sha": "0000999988887777666655554444333322221111"}
		}],
		"referenced_workflows": [{
			"path": "example-org/shared/.github/workflows/build.yml@v1",
			"sha": "cccc22223333444455556666777788889999dddd",
			"ref": "v1"
		}]
	}`

	var runMap map[string]any
	dec := json.NewDecoder(strings.NewReader(rawRun))
	dec.UseNumber()
	if err := dec.Decode(&runMap); err != nil {
		t.Fatalf("decode raw run: %v", err)
	}
	evidence, err := normalizeGitHubRun(runMap)
	if err != nil {
		t.Fatalf("normalizeGitHubRun() error = %v", err)
	}

	config := loadSingleTargetConfig(t)
	claim := testClaimForScope(t, config, "ci-cd:github-actions:example-org/example-repo", "gen-run-fields")
	result, err := BuildResult(claim, config, evidence, testAuthorizer{})
	if err != nil {
		t.Fatalf("BuildResult() error = %v", err)
	}

	var runPayload map[string]any
	for _, fact := range result.Facts {
		if fact.Kind == KindRun {
			runPayload = fact.Payload
			break
		}
	}
	if runPayload == nil {
		t.Fatal("missing ci.run fact")
	}

	decoded, err := factschema.DecodeCICDRun(factschema.Envelope{
		FactKind:      KindRun,
		SchemaVersion: SchemaVersion,
		Payload:       runPayload,
	})
	if err != nil {
		t.Fatalf("DecodeCICDRun() error = %v", err)
	}
	if decoded.WorkflowID == nil || *decoded.WorkflowID != "77" {
		t.Errorf("WorkflowID = %v, want 77", decoded.WorkflowID)
	}
	if decoded.WorkflowPath == nil || *decoded.WorkflowPath != ".github/workflows/release.yml" {
		t.Errorf("WorkflowPath = %v, want .github/workflows/release.yml", decoded.WorkflowPath)
	}
	if decoded.TriggeringActor == nil || *decoded.TriggeringActor != "release-bot" {
		t.Errorf("TriggeringActor = %v, want release-bot", decoded.TriggeringActor)
	}
	if decoded.HeadCommit == nil {
		t.Fatal("HeadCommit is nil")
	}
	if decoded.HeadCommit.SHA == nil || *decoded.HeadCommit.SHA != "1111222233334444555566667777888899990000" {
		t.Errorf("HeadCommit.SHA = %v", decoded.HeadCommit.SHA)
	}
	if decoded.HeadCommit.TreeID == nil || *decoded.HeadCommit.TreeID != "aaaa22223333444455556666777788889999bbbb" {
		t.Errorf("HeadCommit.TreeID = %v", decoded.HeadCommit.TreeID)
	}
	if decoded.HeadCommit.Timestamp == nil || *decoded.HeadCommit.Timestamp != "2026-10-26T23:59:00Z" {
		t.Errorf("HeadCommit.Timestamp = %v", decoded.HeadCommit.Timestamp)
	}
	if decoded.HeadCommit.AuthorName == nil || *decoded.HeadCommit.AuthorName != "Alice Author" {
		t.Errorf("HeadCommit.AuthorName = %v", decoded.HeadCommit.AuthorName)
	}
	if decoded.HeadCommit.CommitterName == nil || *decoded.HeadCommit.CommitterName != "GitHub" {
		t.Errorf("HeadCommit.CommitterName = %v", decoded.HeadCommit.CommitterName)
	}
	rawJSON, _ := json.Marshal(runPayload)
	for _, forbidden := range []string{"secret free-text message", "alice@example.invalid", "noreply@example.invalid", "token=secret"} {
		if strings.Contains(string(rawJSON), forbidden) {
			t.Errorf("ci.run payload leaked %q", forbidden)
		}
	}
	if len(decoded.PullRequests) != 1 {
		t.Fatalf("len(PullRequests) = %d, want 1", len(decoded.PullRequests))
	}
	pr := decoded.PullRequests[0]
	if pr.Number == nil || *pr.Number != 42 {
		t.Errorf("PR.Number = %v, want 42", pr.Number)
	}
	if pr.ProviderPullRequestID == nil || *pr.ProviderPullRequestID != "55501" {
		t.Errorf("PR.ProviderPullRequestID = %v, want 55501", pr.ProviderPullRequestID)
	}
	if pr.URL == nil || *pr.URL != "https://api.github.com/repos/example-org/example-repo/pulls/42" {
		t.Errorf("PR.URL = %v, want sanitized URL", pr.URL)
	}
	if pr.HeadRef == nil || *pr.HeadRef != "feat/demo" || pr.BaseRef == nil || *pr.BaseRef != "main" {
		t.Errorf("PR refs = %+v", pr)
	}
	if len(decoded.ReferencedWorkflows) != 1 {
		t.Fatalf("len(ReferencedWorkflows) = %d, want 1", len(decoded.ReferencedWorkflows))
	}
	rw := decoded.ReferencedWorkflows[0]
	if rw.Path == nil || *rw.Path != "example-org/shared/.github/workflows/build.yml@v1" {
		t.Errorf("ReferencedWorkflow.Path = %v", rw.Path)
	}
	if rw.SHA == nil || *rw.SHA != "cccc22223333444455556666777788889999dddd" {
		t.Errorf("ReferencedWorkflow.SHA = %v", rw.SHA)
	}
	if rw.Ref == nil || *rw.Ref != "v1" {
		t.Errorf("ReferencedWorkflow.Ref = %v", rw.Ref)
	}
}
