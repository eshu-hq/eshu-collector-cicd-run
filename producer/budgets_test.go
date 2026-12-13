// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector"
)

func TestLoadConfigFromRequestTargetsArray(t *testing.T) {
	t.Parallel()

	claim := validSDKClaim("ci-cd:github-actions:example-org/example-repo", "gen-req-cfg")
	reqConfig := map[string]any{
		"targets": []any{
			map[string]any{
				"provider":        "github_actions",
				"scope_id":        "ci-cd:github-actions:example-org/example-repo",
				"repository":      "example-org/example-repo",
				"token_env":       "GITHUB_TOKEN",
				"api_base_url":    "https://api.github.com",
				"max_runs":        json.Number("5"),
				"max_jobs":        json.Number("50"),
				"max_artifacts":   json.Number("40"),
				"max_deployments": json.Number("15"),
			},
		},
	}
	getenv := func(key string) string {
		if key == "GITHUB_TOKEN" {
			return "req-token"
		}
		return ""
	}
	cfg, present, err := LoadConfigFromRequest(claim, reqConfig, getenv)
	if err != nil {
		t.Fatalf("LoadConfigFromRequest() error = %v", err)
	}
	if !present {
		t.Fatal("present = false, want true")
	}
	if len(cfg.GitHubTargets) != 1 {
		t.Fatalf("len(GitHubTargets) = %d, want 1", len(cfg.GitHubTargets))
	}
	target := cfg.GitHubTargets[0]
	if target.MaxRuns != 5 || target.MaxJobs != 50 || target.MaxArtifacts != 40 || target.MaxDeployments != 15 {
		t.Errorf("bounds = %+v, want 5/50/40/15", target)
	}
	if target.Token != "req-token" {
		t.Errorf("Token = %q, want req-token", target.Token)
	}
}

func TestLoadConfigFromRequestSingleTargetAndOrgAlias(t *testing.T) {
	t.Parallel()

	claim := validSDKClaim("ci-cd:github-actions:example-org", "gen-req-org")
	reqConfig := map[string]any{
		"provider":             "github_actions",
		"org":                  "example-org",
		"auth_mode":            "host_minted",
		"allowed_repositories": []any{"example-org/repo-a"},
		"max_repositories":     json.Number("25"),
	}
	cfg, present, err := LoadConfigFromRequest(claim, reqConfig, func(string) string { return "" })
	if err != nil {
		t.Fatalf("LoadConfigFromRequest(single org) error = %v", err)
	}
	if !present || len(cfg.GitHubTargets) != 1 {
		t.Fatalf("present=%v targets=%+v, want 1 org target", present, cfg.GitHubTargets)
	}
	target := cfg.GitHubTargets[0]
	if target.ScopeID != claim.Scope.ID || target.Organization != "example-org" || target.MaxRepositories != 25 {
		t.Errorf("target = %+v, want scope=%s org=example-org max_repos=25", target, claim.Scope.ID)
	}

	// Host-token-only config returns present=false so env fallback runs.
	_, present, err = LoadConfigFromRequest(claim, map[string]any{
		HostMintedTokenKey: map[string]any{"token": "tok", "scope_id": claim.Scope.ID},
	}, func(string) string { return "" })
	if err != nil || present {
		t.Errorf("LoadConfigFromRequest(host token only) = (present=%v, err=%v), want (false, nil)", present, err)
	}
}

func TestParseClaimBudgetsAndEnforceResultBudgets(t *testing.T) {
	t.Parallel()

	budgets, err := ParseClaimBudgets(map[string]any{
		"limits": map[string]any{
			"maxRecordsPerClaim":    json.Number("3"),
			"maxResultBytes":        json.Number("1048576"),
			"deadlineMarginSeconds": json.Number("7"),
		},
	})
	if err != nil {
		t.Fatalf("ParseClaimBudgets() error = %v", err)
	}
	if budgets.MaxRecordsPerClaim != 3 || budgets.MaxResultBytes != 1048576 || budgets.DeadlineMargin != 7*time.Second {
		t.Errorf("budgets = %+v, want 3 / 1048576 / 7s", budgets)
	}

	// Negative budget fails closed.
	if _, err := ParseClaimBudgets(map[string]any{"max_records_per_claim": -1}); err == nil {
		t.Error("ParseClaimBudgets(-1) = nil, want rejection")
	}

	// Build full result (> 3 facts) and enforce MaxRecordsPerClaim = 3.
	cfg := loadSingleTargetConfig(t)
	claim := testClaimForScope(t, cfg, fetchTestScope, "gen-budget")
	result, err := BuildResult(claim, cfg, goldenGitHubEvidence(), testAuthorizer{})
	if err != nil {
		t.Fatalf("BuildResult() error = %v", err)
	}
	origHint := result.Generation.FreshnessHint

	bounded, err := EnforceResultBudgets(result, cfg.InstanceID, ProviderGitHubActions, ClaimBudgets{
		MaxRecordsPerClaim: 3,
		MaxResultBytes:     DefaultMaxResultBytes,
	})
	if err != nil {
		t.Fatalf("EnforceResultBudgets(records) error = %v", err)
	}
	if len(bounded.Facts) != 3 {
		t.Fatalf("len(Facts) = %d, want 3", len(bounded.Facts))
	}
	if bounded.State != collector.ResultPartial {
		t.Errorf("State = %q, want partial", bounded.State)
	}
	if bounded.Generation.FreshnessHint == "" || bounded.Generation.FreshnessHint == origHint {
		t.Errorf("FreshnessHint = %q (orig %q), want recomputed non-empty digest", bounded.Generation.FreshnessHint, origHint)
	}
	hasBudgetWarning := false
	for _, fact := range bounded.Facts {
		if fact.Kind == KindWarning && fact.Payload["reason"] == "records_budget_exceeded" {
			hasBudgetWarning = true
		}
	}
	if !hasBudgetWarning {
		t.Error("missing records_budget_exceeded ci.warning fact after truncation")
	}

	// Enforce MaxResultBytes smaller than result: must return ErrResultBudgetExceeded.
	_, err = EnforceResultBudgets(result, cfg.InstanceID, ProviderGitHubActions, ClaimBudgets{
		MaxResultBytes: 64,
	})
	if !errors.Is(err, ErrResultBudgetExceeded) {
		t.Errorf("EnforceResultBudgets(tiny bytes) error = %v, want ErrResultBudgetExceeded", err)
	}

	// MaxRecordsPerClaim = 1 keeps 1 fact and still marks partial.
	oneFact, err := EnforceResultBudgets(result, cfg.InstanceID, ProviderGitHubActions, ClaimBudgets{
		MaxRecordsPerClaim: 1,
		MaxResultBytes:     DefaultMaxResultBytes,
	})
	if err != nil {
		t.Fatalf("EnforceResultBudgets(1) error = %v", err)
	}
	if len(oneFact.Facts) != 1 || oneFact.State != collector.ResultPartial {
		t.Errorf("EnforceResultBudgets(1) = (%d facts, %q), want (1, partial)", len(oneFact.Facts), oneFact.State)
	}
}

func TestRequestConfigAndBudgetErrorPaths(t *testing.T) {
	t.Parallel()

	claim := validSDKClaim("ci-cd:github-actions:example-org/example-repo", "gen-err")
	if _, present, err := LoadConfigFromRequest(claim, nil, func(string) string { return "" }); err != nil || present {
		t.Errorf("LoadConfigFromRequest(nil) = (%v, %v), want (false, nil)", present, err)
	}
	// targets with org alias and gitlab target.
	cfg, present, err := LoadConfigFromRequest(claim, map[string]any{
		"targets": []any{
			map[string]any{"provider": "github_actions", "scope_id": "s1", "org": "acme", "auth_mode": "host_minted"},
			map[string]any{"provider": "gitlab_ci", "scope_id": "s2", "repository": "g/p", "token_env": "GL_TOK"},
		},
	}, func(k string) string {
		if k == "GL_TOK" {
			return "gl-secret"
		}
		return ""
	})
	if err != nil || !present || len(cfg.GitHubTargets) != 1 || len(cfg.GitLabTargets) != 1 {
		t.Fatalf("LoadConfigFromRequest(dual) = (present=%v, gh=%d, gl=%d, err=%v)", present, len(cfg.GitHubTargets), len(cfg.GitLabTargets), err)
	}
	if cfg.GitHubTargets[0].Organization != "acme" {
		t.Errorf("org alias = %q, want acme", cfg.GitHubTargets[0].Organization)
	}

	// Bad targets JSON, blank instance_id, unsupported provider, and out-of-range max_repositories.
	if _, _, err := LoadConfigFromRequest(claim, map[string]any{"targets": "bad"}, func(string) string { return "" }); err == nil {
		t.Error("LoadConfigFromRequest(bad targets) = nil, want error")
	}
	blankClaim := claim
	blankClaim.InstanceID = ""
	if _, _, err := LoadConfigFromRequest(blankClaim, map[string]any{
		"repository": "o/r", "auth_mode": "host_minted",
	}, func(string) string { return "" }); err == nil {
		t.Error("LoadConfigFromRequest(blank instance) = nil, want error")
	}
	if _, _, err := LoadConfigFromRequest(claim, map[string]any{
		"provider": "unknown", "repository": "o/r",
	}, func(string) string { return "" }); err == nil {
		t.Error("LoadConfigFromRequest(unknown provider) = nil, want error")
	}
	if _, err := resolveMaxRepositories(-1); err == nil {
		t.Error("resolveMaxRepositories(-1) = nil, want error")
	}
	if _, err := resolveMaxRepositories(hardMaxOrgRepos + 1); err == nil {
		t.Error("resolveMaxRepositories(over cap) = nil, want error")
	}

	// ParseClaimBudgets scalar variants and invalid inputs.
	if b, err := ParseClaimBudgets(map[string]any{
		"max_records_per_claim":   int(10),
		"max_result_bytes":        int64(2048),
		"deadline_margin_seconds": float64(4),
	}); err != nil || b.MaxRecordsPerClaim != 10 || b.MaxResultBytes != 2048 || b.DeadlineMargin != 4*time.Second {
		t.Errorf("ParseClaimBudgets(scalars) = (%+v, %v)", b, err)
	}
	for _, bad := range []map[string]any{
		{"max_records_per_claim": "ten"},
		{"max_records_per_claim": 1.5},
		{"max_records_per_claim": json.Number("not-a-num")},
		{"max_result_bytes": -10},
		{"deadline_margin_seconds": -1},
	} {
		if _, err := ParseClaimBudgets(bad); err == nil {
			t.Errorf("ParseClaimBudgets(%v) = nil, want error", bad)
		}
	}
}
