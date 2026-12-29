// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

// Telemetry signal names this producer emits live. Instance IDs,
// repository names, target URLs,
// token values, and raw API payloads must never appear in metric labels.
//
// The cmd/collector binary bootstraps these signals per claim through
// eshu-sdk/otel BootstrapCollector: the eshu_dp_ci_cd_run_* counters and
// the fetch duration histogram record onto the runtime's in-process
// meter and relay to the host as collector.Result.Telemetry, while the
// ci_cd_run.observe and ci_cd_run.fetch spans join the host trace
// through W3C traceparent propagation. Span names match the canonical
// telemetrycontract vocabulary; this package locks the metric and
// label names so emission cannot drift from that contract.
const (
	// SpanObserve is emitted per claim observation.
	SpanObserve = "ci_cd_run.observe"
	// SpanFetch is emitted per provider fetch.
	SpanFetch = "ci_cd_run.fetch"
	// MetricFetchDuration is the fetch-duration histogram.
	MetricFetchDuration = "eshu_dp_ci_cd_run_fetch_duration_seconds"
	// MetricProviderRequests counts provider requests.
	MetricProviderRequests = "eshu_dp_ci_cd_run_provider_requests_total"
	// MetricFactsEmitted counts emitted facts.
	MetricFactsEmitted = "eshu_dp_ci_cd_run_facts_emitted_total"
	// MetricRateLimited counts claims whose window hit provider throttling.
	MetricRateLimited = "eshu_dp_ci_cd_run_rate_limited_total"
	// MetricPartialGenerations counts partial generations by reason.
	MetricPartialGenerations = "eshu_dp_ci_cd_run_partial_generations_total"
)

// Metric label names. Provider values are "github_actions" |
// "gitlab_ci" | "unknown" (see ProviderLabel); status_class and
// fact_kind carry only the bounded vocabularies locked by this package.
const (
	// LabelProvider is the provider dimension.
	LabelProvider = "provider"
	// LabelStatusClass is the outcome-class dimension.
	LabelStatusClass = "status_class"
	// LabelFactKind is the fact-kind dimension.
	LabelFactKind = "fact_kind"
	// LabelReason is the partial-generation reason dimension.
	LabelReason = "reason"
)

// Partial-reason vocabulary for MetricPartialGenerations.
const (
	// ReasonJobsTruncated marks truncated job pages.
	ReasonJobsTruncated = "jobs_truncated"
	// ReasonArtifactsTruncated marks truncated artifact pages.
	ReasonArtifactsTruncated = "artifacts_truncated"
	// ReasonProviderWarning marks provider-attached warnings.
	ReasonProviderWarning = "provider_warning"
	// ReasonRunsTruncated marks a full runs window.
	ReasonRunsTruncated = "runs_truncated"
	// ReasonRunsBackfillGap marks a cross-cycle gap.
	ReasonRunsBackfillGap = "runs_backfill_gap"
	// ReasonDeploymentsTruncated marks a full Deployments API window.
	ReasonDeploymentsTruncated = "deployments_truncated"
)

// Provider status-class vocabulary for MetricProviderRequests:
// 2xx responses use success; direct-App credential/mint errors and
// provider-read 401/403/404 use auth_error; host-token or mandatory
// authentication refusals use auth_denied; static-token errors retain
// error. See ClassifyProviderStatusCode.
const (
	// StatusClassSuccess marks 2xx provider responses.
	StatusClassSuccess = "success"
	// StatusClassRateLimited marks provider throttling.
	StatusClassRateLimited = "rate_limited"
	// StatusClassError marks provider errors.
	StatusClassError = "error"
	// StatusClassAuthError marks direct-App auth failures.
	StatusClassAuthError = "auth_error"
	// StatusClassAuthDenied marks host-token refusals.
	StatusClassAuthDenied = "auth_denied"
)
