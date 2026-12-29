// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"context"
	"net/http"

	"github.com/eshu-hq/eshu-sdk/collector"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Instruments holds the live eshu_dp_ci_cd_run_* instruments for one
// claim. Every field may be nil (no meter wired, or an instrument the
// meter refused); every Record method is nil-safe so library callers
// without telemetry pay no branching cost at call sites. Label values
// come only from the bounded vocabularies in telemetry.go: provider,
// status_class, fact_kind, and partial reason. Instance IDs,
// repository names, target URLs, token values, and raw API payloads
// never appear in labels.
type Instruments struct {
	fetchDuration      metric.Float64Histogram
	providerRequests   metric.Int64Counter
	factsEmitted       metric.Int64Counter
	rateLimited        metric.Int64Counter
	partialGenerations metric.Int64Counter
}

// NewInstruments builds the claim instruments on meter. A nil meter
// returns nil (telemetry off). An instrument the meter refuses stays
// nil and its Record path becomes a no-op rather than failing the
// claim.
func NewInstruments(meter metric.Meter) *Instruments {
	if meter == nil {
		return nil
	}
	inst := &Instruments{}
	if histogram, err := meter.Float64Histogram(MetricFetchDuration,
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60)); err == nil {
		inst.fetchDuration = histogram
	}
	if counter, err := meter.Int64Counter(MetricProviderRequests); err == nil {
		inst.providerRequests = counter
	}
	if counter, err := meter.Int64Counter(MetricFactsEmitted); err == nil {
		inst.factsEmitted = counter
	}
	if counter, err := meter.Int64Counter(MetricRateLimited); err == nil {
		inst.rateLimited = counter
	}
	if counter, err := meter.Int64Counter(MetricPartialGenerations); err == nil {
		inst.partialGenerations = counter
	}
	return inst
}

// ProviderLabel maps a provider onto the closed metric-label set:
// only the two known providers keep their names, and every other
// (untrusted) value clamps to "unknown" so operator- or
// payload-supplied strings never become label values.
func ProviderLabel(p Provider) string {
	switch p {
	case ProviderGitHubActions:
		return "github_actions"
	case ProviderGitLabCI:
		return "gitlab_ci"
	default:
		return "unknown"
	}
}

// RecordFetchDuration records one provider fetch onto the duration
// histogram, labelled by provider only.
func (i *Instruments) RecordFetchDuration(ctx context.Context, provider Provider, seconds float64) {
	if i == nil || i.fetchDuration == nil {
		return
	}
	i.fetchDuration.Record(ctx, seconds, metric.WithAttributes(
		attribute.String(LabelProvider, ProviderLabel(provider))))
}

// RecordProviderRequest counts one provider HTTP response under its
// bounded status_class for the target's auth mode.
func (i *Instruments) RecordProviderRequest(ctx context.Context, provider Provider, statusCode int, authMode string) {
	if i == nil || i.providerRequests == nil {
		return
	}
	i.providerRequests.Add(ctx, 1, metric.WithAttributes(
		attribute.String(LabelProvider, ProviderLabel(provider)),
		attribute.String(LabelStatusClass, ClassifyProviderStatusCode(statusCode, authMode))))
}

// RecordResult counts the emitted facts by kind, the mid-window
// throttling signal, and the partial-generation outcome for one
// composed result.
func (i *Instruments) RecordResult(ctx context.Context, provider Provider, window Window, result collector.Result) {
	if i == nil {
		return
	}
	if i.factsEmitted != nil {
		counts := map[string]int64{}
		for _, fact := range result.Facts {
			counts[fact.Kind]++
		}
		for _, kind := range EmittedKinds() {
			if counts[kind] > 0 {
				i.factsEmitted.Add(ctx, counts[kind], metric.WithAttributes(
					attribute.String(LabelProvider, ProviderLabel(provider)),
					attribute.String(LabelFactKind, kind)))
			}
		}
	}
	if window.RateLimited && i.rateLimited != nil {
		i.rateLimited.Add(ctx, 1, metric.WithAttributes(
			attribute.String(LabelProvider, ProviderLabel(provider))))
	}
	if result.State == collector.ResultPartial && i.partialGenerations != nil {
		i.partialGenerations.Add(ctx, 1, metric.WithAttributes(
			attribute.String(LabelProvider, ProviderLabel(provider)),
			attribute.String(LabelReason, PartialReason(window))))
	}
}

// PartialReason maps one degraded window onto the bounded
// MetricPartialGenerations reason vocabulary. Window truncation wins
// over sub-page truncation, which wins over the generic provider
// warning.
func PartialReason(window Window) string {
	if window.Truncated {
		return ReasonRunsTruncated
	}
	for _, evidence := range window.Evidences {
		if evidence.JobsPartial {
			return ReasonJobsTruncated
		}
	}
	for _, evidence := range window.Evidences {
		if evidence.ArtifactsPartial {
			return ReasonArtifactsTruncated
		}
	}
	return ReasonProviderWarning
}

// countingTransport counts every completed provider response through
// record. Transport failures (no response) stay uncounted: the
// status_class vocabulary describes provider responses, and the
// retryable outcome is already the claim-level signal for them.
type countingTransport struct {
	base   http.RoundTripper
	record func(statusCode int)
}

func (t *countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	if err == nil && resp != nil {
		t.record(resp.StatusCode)
	}
	return resp, err
}

// InstrumentedClient wraps base so every completed provider response
// counts through record. A nil base starts from the bounded default
// client, matching the fetch path's own default.
func InstrumentedClient(base *http.Client, record func(statusCode int)) *http.Client {
	client := defaultHTTPClient()
	if base != nil {
		clone := *base
		client = &clone
	}
	client.Transport = &countingTransport{base: client.Transport, record: record}
	return client
}
