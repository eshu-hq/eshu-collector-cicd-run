// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector"
)

const (
	// DefaultDeadlineMargin reserves time before Claim.Deadline so the
	// satellite finishes marshaling and writing its SDK result before the
	// host terminates the process.
	DefaultDeadlineMargin = 5 * time.Second
	// DefaultMaxResultBytes caps the serialized JSON result (including its
	// trailing newline), matching cmd/collector's stdout ceiling.
	DefaultMaxResultBytes int64 = 64 << 20
	// FailureClassResultBudgetExceeded is the terminal failure class
	// returned when a serialized result exceeds MaxResultBytes.
	FailureClassResultBudgetExceeded = "result_budget_exceeded"
)

// ErrResultBudgetExceeded signals that the encoded SDK result exceeded
// ClaimBudgets.MaxResultBytes.
var ErrResultBudgetExceeded = errors.New("result exceeds max_result_bytes budget")

// ClaimBudgets holds per-claim execution and output bounds parsed from
// request.Config or handler defaults.
type ClaimBudgets struct {
	MaxRecordsPerClaim int
	MaxResultBytes     int64
	DeadlineMargin     time.Duration
}

// LoadConfigFromRequest parses target configuration directly from
// request.Config when present ("targets" array or single-target fields like
// "repository"/"organization"/"org"). Credentials still resolve exclusively
// through getenv (token_env / github_app_*_env) or per-claim host_minted
// token objects. Returns present=false when request.Config carries no target
// configuration so callers can fall back to process-env activation.
func LoadConfigFromRequest(claim collector.Claim, reqConfig map[string]any, getenv func(string) string) (Config, bool, error) {
	if len(reqConfig) == 0 {
		return Config{}, false, nil
	}
	rawTargets, hasTargets := reqConfig["targets"]
	hasSingle := hasNonBlankKey(reqConfig, "repository", "organization", "org")
	if !hasTargets && !hasSingle {
		return Config{}, false, nil
	}

	var decodedTargets []targetJSON
	if hasTargets {
		rawBytes, err := json.Marshal(rawTargets)
		if err != nil {
			return Config{}, true, fmt.Errorf("encode request.config targets: %w", err)
		}
		if err := json.Unmarshal(rawBytes, &decodedTargets); err != nil {
			return Config{}, true, fmt.Errorf("decode request.config targets: %w", err)
		}
		// Normalize any "org" alias entries alongside "organization".
		if rawList, ok := rawTargets.([]any); ok {
			for i := 0; i < len(rawList) && i < len(decodedTargets); i++ {
				if item, ok := rawList[i].(map[string]any); ok && strings.TrimSpace(decodedTargets[i].Organization) == "" {
					decodedTargets[i].Organization = anyString(item["org"])
				}
			}
		}
	} else {
		rawBytes, err := json.Marshal(reqConfig)
		if err != nil {
			return Config{}, true, fmt.Errorf("encode request.config target: %w", err)
		}
		var single targetJSON
		if err := json.Unmarshal(rawBytes, &single); err != nil {
			return Config{}, true, fmt.Errorf("decode request.config target: %w", err)
		}
		if strings.TrimSpace(single.Organization) == "" {
			single.Organization = anyString(reqConfig["org"])
		}
		if strings.TrimSpace(single.ScopeID) == "" {
			single.ScopeID = strings.TrimSpace(claim.Scope.ID)
		}
		decodedTargets = []targetJSON{single}
	}

	githubTargets, gitlabTargets, err := resolveTargetSlice(decodedTargets, getenv)
	if err != nil {
		return Config{}, true, err
	}
	instanceID := strings.TrimSpace(claim.InstanceID)
	if instanceID == "" {
		return Config{}, true, errors.New("ci/cd run collector requires a non-blank instance_id")
	}
	collectorKind := strings.TrimSpace(claim.CollectorKind)
	if collectorKind == "" {
		collectorKind = CollectorKind
	}
	return Config{
		InstanceID:        instanceID,
		CollectorKind:     collectorKind,
		OwnerID:           ownerID(getenv),
		PollInterval:      time.Second,
		ClaimLeaseTTL:     60 * time.Second,
		HeartbeatInterval: 20 * time.Second,
		GitHubTargets:     githubTargets,
		GitLabTargets:     gitlabTargets,
	}, true, nil
}

func resolveTargetSlice(targets []targetJSON, getenv func(string) string) ([]ResolvedTarget, []ResolvedTarget, error) {
	githubTargets := make([]ResolvedTarget, 0, len(targets))
	gitlabTargets := make([]ResolvedTarget, 0, len(targets))
	for i, target := range targets {
		switch provider := strings.TrimSpace(target.Provider); provider {
		case "", string(ProviderGitHubActions):
			mapped, err := mapGitHubTarget(target, getenv)
			if err != nil {
				return nil, nil, fmt.Errorf("targets[%d]: %w", i, err)
			}
			githubTargets = append(githubTargets, mapped)
		case string(ProviderGitLabCI):
			mapped, err := mapGitLabTarget(target, getenv)
			if err != nil {
				return nil, nil, fmt.Errorf("targets[%d]: %w", i, err)
			}
			gitlabTargets = append(gitlabTargets, mapped)
		default:
			return nil, nil, fmt.Errorf("targets[%d]: unsupported ci/cd run provider %q", i, target.Provider)
		}
	}
	return githubTargets, gitlabTargets, nil
}

func hasNonBlankKey(m map[string]any, keys ...string) bool {
	for _, key := range keys {
		if strings.TrimSpace(anyString(m[key])) != "" {
			return true
		}
	}
	return false
}

// ParseClaimBudgets extracts MaxRecordsPerClaim, MaxResultBytes, and
// DeadlineMargin from request.Config (checking nested "limits" and top-level
// keys in both snake_case and camelCase). Negative values fail closed.
func ParseClaimBudgets(reqConfig map[string]any) (ClaimBudgets, error) {
	if len(reqConfig) == 0 {
		return ClaimBudgets{}, nil
	}
	sources := []map[string]any{reqConfig}
	if nested, ok := reqConfig["limits"].(map[string]any); ok {
		sources = append([]map[string]any{nested}, sources...)
	}
	var budgets ClaimBudgets
	if raw, ok := firstMapValue(sources, "max_records_per_claim", "maxRecordsPerClaim"); ok {
		v, err := parseNonNegativeInt64("max_records_per_claim", raw)
		if err != nil {
			return ClaimBudgets{}, err
		}
		if v > math.MaxInt {
			return ClaimBudgets{}, fmt.Errorf("max_records_per_claim overflows int")
		}
		budgets.MaxRecordsPerClaim = int(v)
	}
	if raw, ok := firstMapValue(sources, "max_result_bytes", "maxResultBytes"); ok {
		v, err := parseNonNegativeInt64("max_result_bytes", raw)
		if err != nil {
			return ClaimBudgets{}, err
		}
		budgets.MaxResultBytes = v
	}
	if raw, ok := firstMapValue(sources, "deadline_margin_seconds", "deadlineMarginSeconds"); ok {
		v, err := parseNonNegativeInt64("deadline_margin_seconds", raw)
		if err != nil {
			return ClaimBudgets{}, err
		}
		budgets.DeadlineMargin = time.Duration(v) * time.Second
	}
	return budgets, nil
}

func firstMapValue(sources []map[string]any, keys ...string) (any, bool) {
	for _, src := range sources {
		for _, key := range keys {
			if val, ok := src[key]; ok && val != nil {
				return val, true
			}
		}
	}
	return nil, false
}

func parseNonNegativeInt64(field string, raw any) (int64, error) {
	var parsed int64
	switch v := raw.(type) {
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			return 0, fmt.Errorf("%s must be an integer", field)
		}
		parsed = n
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v {
			return 0, fmt.Errorf("%s must be an integer", field)
		}
		parsed = int64(v)
	case int:
		parsed = int64(v)
	case int64:
		parsed = v
	default:
		return 0, fmt.Errorf("%s must be an integer", field)
	}
	if parsed < 0 {
		return 0, fmt.Errorf("%s must be non-negative", field)
	}
	return parsed, nil
}

// EnforceResultBudgets applies MaxRecordsPerClaim (truncating excess facts to
// a partial generation with a records_budget_exceeded ci.warning and
// recomputing FreshnessHint) and MaxResultBytes (returning
// ErrResultBudgetExceeded if the encoded wire JSON exceeds the byte budget).
func EnforceResultBudgets(result collector.Result, instanceID string, provider Provider, budgets ClaimBudgets) (collector.Result, error) {
	if budgets.MaxRecordsPerClaim > 0 && len(result.Facts) > budgets.MaxRecordsPerClaim {
		keep := budgets.MaxRecordsPerClaim
		truncated := make([]collector.Fact, 0, keep)
		if keep >= 2 {
			truncated = append(truncated, result.Facts[:keep-1]...)
			ctx := emissionContext{
				claim:             result.Claim,
				collectorInstance: instanceID,
				observedAt:        result.Generation.ObservedAt,
				sourceURI:         result.Facts[0].SourceRef.URI,
			}
			truncated = append(truncated, scopeWarningFact(ctx, provider, WarningEvidence{
				Key:     "claim:records_budget",
				Reason:  "records_budget_exceeded",
				Message: "collected facts exceeded max_records_per_claim budget; truncated to budget",
			}))
		} else {
			truncated = append(truncated, result.Facts[:1]...)
		}
		result.Facts = truncated
		result.State = collector.ResultPartial
		result.Generation.FreshnessHint = FreshnessHint(result.Facts)
		latencyMS := 0
		if len(result.Statuses) > 0 {
			latencyMS = clampLatencyMS(result.Statuses[0].SourceLatencyMS)
		}
		result.Statuses = []collector.Status{{
			Class:           collector.StatusWarning,
			Partial:         true,
			WarningCount:    countKind(result.Facts, KindWarning),
			FactCount:       len(result.Facts),
			SourceLatencyMS: latencyMS,
		}}
	}
	if budgets.MaxResultBytes > 0 {
		raw, err := json.Marshal(result)
		if err != nil {
			return collector.Result{}, fmt.Errorf("marshal result for byte budget check: %w", err)
		}
		// Account for the trailing newline written by command.Run.
		if int64(len(raw)+1) > budgets.MaxResultBytes {
			return collector.Result{}, ErrResultBudgetExceeded
		}
	}
	return result, nil
}
