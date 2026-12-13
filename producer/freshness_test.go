// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"testing"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector"
)

func TestFreshnessHintStableAcrossPollsAndOrder(t *testing.T) {
	t.Parallel()

	config := loadSingleTargetConfig(t)
	claimA := testClaimForScope(t, config, "ci-cd:github-actions:example-org/example-repo", "gen-fresh-1")
	claimB := testClaimForScope(t, config, "ci-cd:github-actions:example-org/example-repo", "gen-fresh-2")

	evA := goldenGitHubEvidence()
	evB := goldenGitHubEvidence()
	// Mutate volatile timestamps only: digest must stay identical.
	evB.UpdatedAt = "2026-10-25T12:34:56Z"
	evB.Deployments[0].UpdatedAt = "2026-10-25T12:35:00Z"

	resA, err := BuildResult(claimA, config, evA, testAuthorizer{})
	if err != nil {
		t.Fatalf("BuildResult(A) error = %v", err)
	}
	resB, err := BuildResult(claimB, config, evB, testAuthorizer{})
	if err != nil {
		t.Fatalf("BuildResult(B) error = %v", err)
	}
	if resA.Generation.FreshnessHint == "" {
		t.Fatal("resA.Generation.FreshnessHint is empty, want deterministic digest")
	}
	if len(resA.Generation.FreshnessHint) != 64 {
		t.Errorf("FreshnessHint len = %d, want 64-hex SHA-256 digest", len(resA.Generation.FreshnessHint))
	}
	if resA.Generation.FreshnessHint != resB.Generation.FreshnessHint {
		t.Errorf("FreshnessHint drifted on volatile timestamp/generation change: %q vs %q",
			resA.Generation.FreshnessHint, resB.Generation.FreshnessHint)
	}

	// Reordering facts must produce the identical digest.
	reversed := make([]collector.Fact, len(resA.Facts))
	for i := range resA.Facts {
		reversed[len(resA.Facts)-1-i] = resA.Facts[i]
		reversed[len(resA.Facts)-1-i].ObservedAt = time.Now().UTC().Add(2 * time.Hour)
	}
	if got := FreshnessHint(reversed); got != resA.Generation.FreshnessHint {
		t.Errorf("FreshnessHint(reversed) = %q, want %q", got, resA.Generation.FreshnessHint)
	}
}

func TestFreshnessHintChangesOnContentDrift(t *testing.T) {
	t.Parallel()

	config := loadSingleTargetConfig(t)
	claim := testClaimForScope(t, config, "ci-cd:github-actions:example-org/example-repo", "gen-drift")

	base, err := BuildResult(claim, config, goldenGitHubEvidence(), testAuthorizer{})
	if err != nil {
		t.Fatalf("BuildResult(base) error = %v", err)
	}

	drifted := goldenGitHubEvidence()
	drifted.Conclusion = "failure"
	changed, err := BuildResult(claim, config, drifted, testAuthorizer{})
	if err != nil {
		t.Fatalf("BuildResult(drifted) error = %v", err)
	}
	if base.Generation.FreshnessHint == changed.Generation.FreshnessHint {
		t.Errorf("FreshnessHint did not change after run conclusion drift: %q", base.Generation.FreshnessHint)
	}

	// BuildWindowResult must also stamp the identical freshness hint.
	winRes, err := BuildWindowResult(claim, config, Window{
		Provider:  ProviderGitHubActions,
		Evidences: []Evidence{goldenGitHubEvidence()},
	}, testAuthorizer{})
	if err != nil {
		t.Fatalf("BuildWindowResult() error = %v", err)
	}
	if winRes.Generation.FreshnessHint != base.Generation.FreshnessHint {
		t.Errorf("BuildWindowResult FreshnessHint = %q, want %q",
			winRes.Generation.FreshnessHint, base.Generation.FreshnessHint)
	}
}

func TestFreshnessHintStripsNestedVolatileTimestampsAndHandlesEmpty(t *testing.T) {
	t.Parallel()

	if got := FreshnessHint(nil); got != "" {
		t.Errorf("FreshnessHint(nil) = %q, want empty", got)
	}
	f1 := collector.Fact{
		Kind:          KindRun,
		SchemaVersion: SchemaVersion,
		StableKey:     "k1",
		ObservedAt:    time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Payload: map[string]any{
			"run_id":       "1",
			"observed_at":  "2026-01-01T00:00:00Z",
			"collected_at": "2026-01-01T00:00:01Z",
			"fetched_at":   "2026-01-01T00:00:02Z",
			"updated_at":   "2026-01-01T00:00:03Z",
			"nested": map[string]any{
				"updated_at": "2026-01-01T00:00:04Z",
				"value":      "stable",
			},
			"items": []any{
				map[string]any{"observed_at": "2026-01-01T00:00:05Z", "id": "a"},
			},
		},
	}
	f2 := collector.Fact{
		Kind:          KindRun,
		SchemaVersion: SchemaVersion,
		StableKey:     "k1",
		ObservedAt:    time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
		Payload: map[string]any{
			"run_id":       "1",
			"observed_at":  "2026-06-01T00:00:00Z",
			"collected_at": "2026-06-01T00:00:01Z",
			"fetched_at":   "2026-06-01T00:00:02Z",
			"updated_at":   "2026-06-01T00:00:03Z",
			"nested": map[string]any{
				"updated_at": "2026-06-01T00:00:04Z",
				"value":      "stable",
			},
			"items": []any{
				map[string]any{"observed_at": "2026-06-01T00:00:05Z", "id": "a"},
			},
		},
	}
	if FreshnessHint([]collector.Fact{f1}) != FreshnessHint([]collector.Fact{f2}) {
		t.Error("FreshnessHint differed when only volatile timestamp keys changed")
	}
}
