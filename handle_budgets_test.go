// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-collector-cicd-run/producer"
	sdk "github.com/eshu-hq/eshu-sdk/collector"
)

func TestHandleLoadsTargetFromRequestConfigWithoutEnv(t *testing.T) {
	t.Parallel()

	server := handleGitHubServer(t, "req-config-token")
	t.Cleanup(server.Close)

	getenv := func(key string) string {
		if key == "GITHUB_TOKEN" {
			return "req-config-token"
		}
		return ""
	}
	handler := testHandler(getenv, server)
	reqConfig := map[string]any{
		"targets": []any{
			map[string]any{
				"provider":        "github_actions",
				"scope_id":        "ci-cd:github-actions:example-org/example-repo",
				"repository":      "example-org/example-repo",
				"token_env":       "GITHUB_TOKEN",
				"api_base_url":    server.URL,
				"max_runs":        json.Number("1"),
				"max_jobs":        json.Number("25"),
				"max_artifacts":   json.Number("25"),
				"max_deployments": json.Number("10"),
			},
		},
	}
	result, err := handler.Handle(context.Background(), handlerRequest(handlerClaim(), reqConfig))
	if err != nil {
		t.Fatalf("Handle() error = %v", err)
	}
	if result.State != sdk.ResultComplete {
		t.Fatalf("State = %q, want complete (statuses=%+v)", result.State, result.Statuses)
	}
	if result.Generation.FreshnessHint == "" {
		t.Error("Generation.FreshnessHint is empty, want deterministic digest")
	}
	if _, err := sdk.NewValidator(Contract()).ValidateResult(result); err != nil {
		t.Errorf("ValidateResult() error = %v", err)
	}
}

func TestHandleEnforcesDeadlineMarginAndBudgets(t *testing.T) {
	t.Parallel()

	calls := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		handleGitHubServer(t, "token-for-tests-only").Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)

	// 1. An already-expired deadline releases retryable without calling provider.
	expiredClaim := handlerClaim()
	expiredClaim.Deadline = time.Now().UTC().Add(-time.Second)
	handler := testHandler(handlerEnv(server.URL), server)
	handler.DeadlineMargin = 5 * time.Second
	res, err := handler.Handle(context.Background(), handlerRequest(expiredClaim, nil))
	if err != nil {
		t.Fatalf("Handle(expired deadline) error = %v", err)
	}
	if res.State != sdk.ResultRetryable {
		t.Errorf("State = %q, want retryable on an expired deadline", res.State)
	}
	if calls != 0 {
		t.Errorf("provider calls = %d, want 0 on an expired deadline", calls)
	}

	// 2. MaxRecordsPerClaim truncates emitted facts and marks partial.
	fullServer := handleGitHubServer(t, "token-for-tests-only")
	t.Cleanup(fullServer.Close)
	hRecords := testHandler(handlerEnv(fullServer.URL), fullServer)
	res, err = hRecords.Handle(context.Background(), handlerRequest(handlerClaim(), map[string]any{
		"limits": map[string]any{"max_records_per_claim": json.Number("2")},
	}))
	if err != nil {
		t.Fatalf("Handle(max_records_per_claim) error = %v", err)
	}
	if res.State != sdk.ResultPartial {
		t.Errorf("State = %q, want partial", res.State)
	}
	if len(res.Facts) != 2 {
		t.Errorf("len(Facts) = %d, want 2", len(res.Facts))
	}
	if _, err := sdk.NewValidator(Contract()).ValidateResult(res); err != nil {
		t.Errorf("ValidateResult(truncated) error = %v", err)
	}

	// 3. MaxResultBytes fails terminal with result_budget_exceeded.
	hBytes := testHandler(handlerEnv(fullServer.URL), fullServer)
	res, err = hBytes.Handle(context.Background(), handlerRequest(handlerClaim(), map[string]any{
		"limits": map[string]any{"maxResultBytes": json.Number("64")},
	}))
	if err != nil {
		t.Fatalf("Handle(maxResultBytes) error = %v", err)
	}
	if res.State != sdk.ResultTerminal {
		t.Fatalf("State = %q, want terminal", res.State)
	}
	if got := failureClass(t, res); got != producer.FailureClassResultBudgetExceeded {
		t.Errorf("FailureClass = %q, want %q", got, producer.FailureClassResultBudgetExceeded)
	}
	if len(res.Facts) != 0 {
		t.Errorf("Facts = %d, want 0 on result_budget_exceeded", len(res.Facts))
	}
}

func TestHandleBudgetErrorsHandlerOverridesAndLogOutput(t *testing.T) {
	t.Parallel()

	var logBuf strings.Builder
	handler := Handler{
		Getenv:             func(string) string { return "" },
		Log:                &logBuf,
		MaxRecordsPerClaim: 5,
		MaxResultBytes:     1024 * 1024,
		DeadlineMargin:     3 * time.Second,
	}

	// Negative budget in request.Config fails terminal with invalid_config.activation and writes a diagnostic log line.
	res, err := handler.Handle(context.Background(), handlerRequest(handlerClaim(), map[string]any{
		"max_records_per_claim": -5,
	}))
	if err != nil {
		t.Fatalf("Handle(bad budget) error = %v", err)
	}
	if res.State != sdk.ResultTerminal || failureClass(t, res) != producer.InvalidConfigClass(producer.ReasonActivation) {
		t.Errorf("Handle(bad budget) = (%q, %q), want terminal activation", res.State, failureClass(t, res))
	}
	if logBuf.Len() == 0 {
		t.Error("logFailure wrote nothing to non-nil Log writer")
	}

	// Invalid request.Config targets fail terminal with invalid_config.activation.
	res, err = handler.Handle(context.Background(), handlerRequest(handlerClaim(), map[string]any{
		"targets": "not-a-slice",
	}))
	if err != nil {
		t.Fatalf("Handle(bad request targets) error = %v", err)
	}
	if res.State != sdk.ResultTerminal || failureClass(t, res) != producer.InvalidConfigClass(producer.ReasonActivation) {
		t.Errorf("Handle(bad request targets) = (%q, %q), want terminal activation", res.State, failureClass(t, res))
	}

	// Handler field overrides apply when request.Config omits limits.
	budgets, err := handler.resolveBudgets(nil)
	if err != nil {
		t.Fatalf("resolveBudgets(nil) error = %v", err)
	}
	if budgets.MaxRecordsPerClaim != 5 || budgets.MaxResultBytes != 1024*1024 || budgets.DeadlineMargin != 3*time.Second {
		t.Errorf("budgets = %+v, want handler overrides", budgets)
	}
}

func TestHandleOrgDiscoveryFromRequestConfig(t *testing.T) {
	t.Parallel()

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/orgs/example-org/repos":
			_, _ = w.Write([]byte(`[{"full_name":"example-org/example-repo","html_url":"https://github.com/example-org/example-repo"}]`))
		case "/repos/example-org/example-repo/actions/runs":
			_, _ = w.Write([]byte(`{"total_count":0,"workflow_runs":[]}`))
		case "/repos/example-org/example-repo/deployments":
			_, _ = w.Write([]byte(`[{"id":4001,"sha":"0123456789abcdef0123456789abcdef01234567","environment":"production"}]`))
		case "/repos/example-org/example-repo/deployments/4001/statuses":
			_, _ = w.Write([]byte(`[{"id":5001,"state":"success","environment":"production"}]`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	claim := handlerClaim()
	claim.Scope.ID = "ci-cd:github-actions:example-org"
	reqConfig := map[string]any{
		"provider":             "github_actions",
		"organization":         "example-org",
		"auth_mode":            "host_minted",
		"allowed_repositories": []any{"example-org/example-repo"},
		"api_base_url":         server.URL,
		producer.HostMintedTokenKey: map[string]any{
			"token":    "org-host-token",
			"scope_id": claim.Scope.ID,
		},
	}
	handler := testHandler(func(string) string { return "" }, server)
	res, err := handler.Handle(context.Background(), handlerRequest(claim, reqConfig))
	if err != nil {
		t.Fatalf("Handle(org) error = %v", err)
	}
	if res.State != sdk.ResultComplete || len(res.Facts) != 1 || res.Facts[0].Kind != producer.KindDeploymentEvent {
		t.Fatalf("Handle(org) = (%q, %d facts), want complete with 1 deployment event", res.State, len(res.Facts))
	}
	if res.Generation.FreshnessHint == "" {
		t.Error("Handle(org) FreshnessHint is empty")
	}
	if _, err := sdk.NewValidator(Contract()).ValidateResult(res); err != nil {
		t.Errorf("ValidateResult(org) error = %v", err)
	}
}

// deadlineRecorder captures the context deadline of the first provider
// request, which is the fetch bound fetchWindow derived from the claim.
type deadlineRecorder struct {
	next     http.RoundTripper
	mu       sync.Mutex
	deadline time.Time
}

func (d *deadlineRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	d.mu.Lock()
	if deadline, ok := req.Context().Deadline(); ok && d.deadline.IsZero() {
		d.deadline = deadline
	}
	d.mu.Unlock()
	return d.next.RoundTrip(req)
}

func TestHandleClampsDeadlineMarginToRemainingTime(t *testing.T) {
	t.Parallel()

	const margin = 5 * time.Second
	tests := []struct {
		name      string
		remaining time.Duration
		reserved  time.Duration
	}{
		{name: "tight claim fetches up to the claim deadline", remaining: 2 * time.Second, reserved: 0},
		{name: "ample claim reserves the margin", remaining: time.Hour, reserved: margin},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			server := handleGitHubServer(t, "token-for-tests-only")
			t.Cleanup(server.Close)
			client := server.Client()
			recorder := &deadlineRecorder{next: client.Transport}
			client.Transport = recorder

			claim := handlerClaim()
			claim.Deadline = time.Now().UTC().Add(tt.remaining)
			handler := testHandler(handlerEnv(server.URL), server)
			handler.HTTPClient = client
			handler.DeadlineMargin = margin

			res, err := handler.Handle(context.Background(), handlerRequest(claim, nil))
			if err != nil {
				t.Fatalf("Handle() error = %v", err)
			}
			if res.State != sdk.ResultComplete {
				t.Fatalf("State = %q, want complete (statuses=%+v)", res.State, res.Statuses)
			}
			if want := claim.Deadline.Add(-tt.reserved); !recorder.deadline.Equal(want) {
				t.Errorf("fetch deadline = %v, want %v", recorder.deadline, want)
			}
		})
	}
}
