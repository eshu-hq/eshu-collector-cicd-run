// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"math"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector"
)

func TestBuildResultStampsSourceLatencyMS(t *testing.T) {
	t.Parallel()

	config := loadSingleTargetConfig(t)
	claim := windowClaim(config, windowScope())
	evidence := windowRunEvidence("1001")
	evidence.SourceLatencyMS = 137
	result, err := BuildResult(claim, config, evidence, testAuthorizer{})
	if err != nil {
		t.Fatalf("BuildResult() error = %v, want nil", err)
	}
	if len(result.Statuses) != 1 || result.Statuses[0].SourceLatencyMS != 137 {
		t.Errorf("Statuses = %+v, want one status with SourceLatencyMS 137", result.Statuses)
	}
}

func TestBuildResultClampsNegativeSourceLatencyMS(t *testing.T) {
	t.Parallel()

	config := loadSingleTargetConfig(t)
	claim := windowClaim(config, windowScope())
	evidence := windowRunEvidence("1001")
	evidence.SourceLatencyMS = -5
	result, err := BuildResult(claim, config, evidence, testAuthorizer{})
	if err != nil {
		t.Fatalf("BuildResult() error = %v, want nil", err)
	}
	if len(result.Statuses) != 1 || result.Statuses[0].SourceLatencyMS != 0 {
		t.Errorf("Statuses = %+v, want the negative latency clamped to 0", result.Statuses)
	}
}

func TestBuildResultTerminalStampsSourceLatencyMS(t *testing.T) {
	t.Parallel()

	config := loadSingleTargetConfig(t)
	claim := windowClaim(config, windowScope())
	evidence := windowRunEvidence("1001")
	evidence.TerminalReason = "provider refused"
	evidence.SourceLatencyMS = 42
	result, err := BuildResult(claim, config, evidence, testAuthorizer{})
	if err != nil {
		t.Fatalf("BuildResult() error = %v, want nil", err)
	}
	if result.State != collector.ResultTerminal || len(result.Statuses) != 1 ||
		result.Statuses[0].SourceLatencyMS != 42 {
		t.Errorf("result = %+v, want a terminal status stamped with 42ms", result)
	}
}

func TestBuildWindowResultStampsSourceLatencyMS(t *testing.T) {
	t.Parallel()

	config := loadSingleTargetConfig(t)
	claim := windowClaim(config, windowScope())
	result, err := BuildWindowResult(claim, config, Window{
		Provider:        ProviderGitHubActions,
		Evidences:       []Evidence{windowRunEvidence("1001")},
		SourceLatencyMS: 250,
	}, testAuthorizer{})
	if err != nil {
		t.Fatalf("BuildWindowResult() error = %v, want nil", err)
	}
	if len(result.Statuses) != 1 || result.Statuses[0].SourceLatencyMS != 250 {
		t.Errorf("Statuses = %+v, want one status with SourceLatencyMS 250", result.Statuses)
	}
}

func TestEnforceResultBudgetsPreservesSourceLatencyMS(t *testing.T) {
	t.Parallel()

	config := loadSingleTargetConfig(t)
	claim := windowClaim(config, windowScope())
	result, err := BuildWindowResult(claim, config, Window{
		Provider:        ProviderGitHubActions,
		Evidences:       []Evidence{windowRunEvidence("1001"), windowRunEvidence("1002")},
		SourceLatencyMS: 99,
	}, testAuthorizer{})
	if err != nil {
		t.Fatalf("BuildWindowResult() error = %v, want nil", err)
	}
	bounded, err := EnforceResultBudgets(result, config.InstanceID,
		ProviderGitHubActions, ClaimBudgets{MaxRecordsPerClaim: 1})
	if err != nil {
		t.Fatalf("EnforceResultBudgets() error = %v, want nil", err)
	}
	if bounded.State != collector.ResultPartial || len(bounded.Statuses) != 1 ||
		bounded.Statuses[0].SourceLatencyMS != 99 {
		t.Errorf("bounded statuses = %+v (state %q), want partial keeping 99ms",
			bounded.Statuses, bounded.State)
	}
}

func TestLatencyMSCoercion(t *testing.T) {
	t.Parallel()

	if got := clampLatencyMS(-1); got != 0 {
		t.Errorf("clampLatencyMS(-1) = %d, want 0", got)
	}
	if got := clampLatencyMS(7); got != 7 {
		t.Errorf("clampLatencyMS(7) = %d, want 7", got)
	}
	if got := LatencyMS(-time.Second); got != 0 {
		t.Errorf("LatencyMS(-1s) = %d, want 0", got)
	}
	if got := LatencyMS(1500 * time.Millisecond); got != 1500 {
		t.Errorf("LatencyMS(1.5s) = %d, want 1500", got)
	}
	if got := LatencyMS(999 * time.Microsecond); got != 0 {
		t.Errorf("LatencyMS(sub-ms) = %d, want whole-millisecond truncation to 0", got)
	}
	wantMax := int(time.Duration(math.MaxInt64) / time.Millisecond)
	if wantMax > math.MaxInt {
		wantMax = math.MaxInt
	}
	if got := LatencyMS(time.Duration(math.MaxInt64)); got != wantMax || got < 0 {
		t.Errorf("LatencyMS(max) = %d, want clamped %d", got, wantMax)
	}
}
