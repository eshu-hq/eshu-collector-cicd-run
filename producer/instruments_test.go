// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/eshu-hq/eshu-sdk/collector"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func collectMetrics(t *testing.T, reader *sdkmetric.ManualReader) map[string]metricdata.Metrics {
	t.Helper()

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("Collect() error = %v, want nil", err)
	}
	out := map[string]metricdata.Metrics{}
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			out[m.Name] = m
		}
	}
	return out
}

func counterValue(t *testing.T, metrics map[string]metricdata.Metrics, name string, labels map[string]string) int64 {
	t.Helper()

	m, ok := metrics[name]
	if !ok {
		t.Fatalf("metric %q absent from the ManualReader snapshot", name)
	}
	sum, ok := m.Data.(metricdata.Sum[int64])
	if !ok {
		t.Fatalf("metric %q data = %T, want an int64 sum", name, m.Data)
	}
	for _, point := range sum.DataPoints {
		match := true
		for key, want := range labels {
			got, present := point.Attributes.Value(attribute.Key(key))
			if !present || got.AsString() != want {
				match = false
			}
		}
		if match {
			return point.Value
		}
	}
	t.Fatalf("metric %q has no series with labels %v", name, labels)
	return 0
}

func TestInstrumentsRecordLiveSignals(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	provider0 := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	inst := NewInstruments(provider0.Meter("test"))
	ctx := context.Background()
	inst.RecordFetchDuration(ctx, ProviderGitHubActions, 0.25)
	inst.RecordProviderRequest(ctx, ProviderGitHubActions, http.StatusOK, AuthModeTokenEnv)
	inst.RecordProviderRequest(ctx, ProviderGitHubActions, http.StatusTooManyRequests, AuthModeTokenEnv)
	result := collector.Result{
		State: collector.ResultPartial,
		Facts: []collector.Fact{
			{Kind: KindRun}, {Kind: KindRun}, {Kind: KindWarning},
		},
	}
	window := Window{RateLimited: true, Truncated: true}
	inst.RecordResult(ctx, ProviderGitHubActions, window, result)

	metrics := collectMetrics(t, reader)
	histogram, ok := metrics[MetricFetchDuration].Data.(metricdata.Histogram[float64])
	if !ok || len(histogram.DataPoints) != 1 || histogram.DataPoints[0].Count != 1 {
		t.Fatalf("fetch duration = %+v, want one recorded observation", metrics[MetricFetchDuration].Data)
	}
	wantBounds := []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}
	if got := histogram.DataPoints[0].Bounds; !slices.Equal(got, wantBounds) {
		t.Errorf("fetch duration Bounds = %v, want %v", got, wantBounds)
	}
	if got := counterValue(t, metrics, MetricProviderRequests, map[string]string{
		LabelProvider: "github_actions", LabelStatusClass: StatusClassSuccess,
	}); got != 1 {
		t.Errorf("provider_requests{success} = %d, want 1", got)
	}
	if got := counterValue(t, metrics, MetricProviderRequests, map[string]string{
		LabelProvider: "github_actions", LabelStatusClass: StatusClassRateLimited,
	}); got != 1 {
		t.Errorf("provider_requests{rate_limited} = %d, want 1", got)
	}
	if got := counterValue(t, metrics, MetricFactsEmitted, map[string]string{
		LabelProvider: "github_actions", LabelFactKind: KindRun,
	}); got != 2 {
		t.Errorf("facts_emitted{ci.run} = %d, want 2", got)
	}
	if got := counterValue(t, metrics, MetricFactsEmitted, map[string]string{
		LabelProvider: "github_actions", LabelFactKind: KindWarning,
	}); got != 1 {
		t.Errorf("facts_emitted{ci.warning} = %d, want 1", got)
	}
	if got := counterValue(t, metrics, MetricRateLimited, map[string]string{
		LabelProvider: "github_actions",
	}); got != 1 {
		t.Errorf("rate_limited = %d, want 1", got)
	}
	if got := counterValue(t, metrics, MetricPartialGenerations, map[string]string{
		LabelProvider: "github_actions", LabelReason: ReasonRunsTruncated,
	}); got != 1 {
		t.Errorf("partial_generations{runs_truncated} = %d, want 1", got)
	}
}

func TestProviderLabelClosedSet(t *testing.T) {
	t.Parallel()

	if got := ProviderLabel(ProviderGitHubActions); got != "github_actions" {
		t.Errorf("ProviderLabel(github) = %q, want github_actions", got)
	}
	if got := ProviderLabel(ProviderGitLabCI); got != "gitlab_ci" {
		t.Errorf("ProviderLabel(gitlab) = %q, want gitlab_ci", got)
	}
	for _, untrusted := range []Provider{"", "github", "https://evil.invalid/org/repo", "GITHUB_ACTIONS"} {
		if got := ProviderLabel(untrusted); got != "unknown" {
			t.Errorf("ProviderLabel(%q) = %q, want unknown", untrusted, got)
		}
	}

	reader := sdkmetric.NewManualReader()
	provider0 := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	inst := NewInstruments(provider0.Meter("test"))
	ctx := context.Background()
	raw := Provider("https://evil.invalid/canary-org/canary-repo")
	inst.RecordFetchDuration(ctx, raw, 0.1)
	inst.RecordProviderRequest(ctx, raw, http.StatusOK, AuthModeTokenEnv)
	inst.RecordResult(ctx, raw, Window{RateLimited: true, Truncated: true},
		collector.Result{State: collector.ResultPartial, Facts: []collector.Fact{{Kind: KindRun}}})
	metrics := collectMetrics(t, reader)
	if got := counterValue(t, metrics, MetricProviderRequests, map[string]string{
		LabelProvider: "unknown", LabelStatusClass: StatusClassSuccess,
	}); got != 1 {
		t.Errorf("provider_requests{unknown} = %d, want 1", got)
	}
	if got := counterValue(t, metrics, MetricFactsEmitted, map[string]string{
		LabelProvider: "unknown", LabelFactKind: KindRun,
	}); got != 1 {
		t.Errorf("facts_emitted{unknown} = %d, want 1", got)
	}
	histogram, ok := metrics[MetricFetchDuration].Data.(metricdata.Histogram[float64])
	if !ok || len(histogram.DataPoints) != 1 {
		t.Fatalf("fetch duration = %+v, want one point", metrics[MetricFetchDuration].Data)
	}
	if v, present := histogram.DataPoints[0].Attributes.Value(attribute.Key(LabelProvider)); !present || v.AsString() != "unknown" {
		t.Errorf("fetch duration provider label = %v present=%v, want unknown", v, present)
	}
}

func TestInstrumentsNilMeterIsNoOp(t *testing.T) {
	t.Parallel()

	if inst := NewInstruments(nil); inst != nil {
		t.Fatalf("NewInstruments(nil) = %+v, want nil", inst)
	}
	var inst *Instruments
	inst.RecordFetchDuration(context.Background(), ProviderGitLabCI, 1)
	inst.RecordProviderRequest(context.Background(), ProviderGitLabCI, 500, AuthModeTokenEnv)
	inst.RecordResult(context.Background(), ProviderGitLabCI, Window{}, collector.Result{})
}

// failingMeter refuses every instrument so the no-op fallback paths
// stay exercised.
type failingMeter struct {
	metric.Meter
}

func (failingMeter) Float64Histogram(string, ...metric.Float64HistogramOption) (metric.Float64Histogram, error) {
	return nil, errors.New("refused")
}

func (failingMeter) Int64Counter(string, ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	return nil, errors.New("refused")
}

func TestInstrumentsRefusedInstrumentsAreNoOps(t *testing.T) {
	t.Parallel()

	inst := NewInstruments(failingMeter{Meter: noop.NewMeterProvider().Meter("test")})
	ctx := context.Background()
	inst.RecordFetchDuration(ctx, ProviderGitHubActions, 0.1)
	inst.RecordProviderRequest(ctx, ProviderGitHubActions, 200, AuthModeTokenEnv)
	inst.RecordResult(ctx, ProviderGitHubActions,
		Window{RateLimited: true},
		collector.Result{State: collector.ResultPartial, Facts: []collector.Fact{{Kind: KindRun}}})
}

func TestPartialReasonMatrix(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		window Window
		want   string
	}{
		"window truncated":  {Window{Truncated: true}, ReasonRunsTruncated},
		"jobs partial":      {Window{Evidences: []Evidence{{JobsPartial: true}}}, ReasonJobsTruncated},
		"artifacts partial": {Window{Evidences: []Evidence{{ArtifactsPartial: true}}}, ReasonArtifactsTruncated},
		"fallback warning":  {Window{RateLimited: true}, ReasonProviderWarning},
	}
	for name, tc := range cases {
		if got := PartialReason(tc.window); got != tc.want {
			t.Errorf("%s: PartialReason() = %q, want %q", name, got, tc.want)
		}
	}
}

type stubTransport struct {
	status int
	err    error
}

func (s stubTransport) RoundTrip(*http.Request) (*http.Response, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &http.Response{
		StatusCode: s.status,
		Body:       io.NopCloser(strings.NewReader("{}")),
		Header:     make(http.Header),
	}, nil
}

func TestInstrumentedClientCountsCompletedResponses(t *testing.T) {
	t.Parallel()

	var counted []int
	record := func(code int) { counted = append(counted, code) }

	base := &http.Client{Transport: stubTransport{status: http.StatusTeapot}}
	resp, err := InstrumentedClient(base, record).Get("https://provider.invalid/x")
	if err != nil {
		t.Fatalf("Get() error = %v, want nil", err)
	}
	_ = resp.Body.Close()
	if len(counted) != 1 || counted[0] != http.StatusTeapot {
		t.Errorf("counted = %v, want the one completed 418 response", counted)
	}

	counted = nil
	failing := &http.Client{Transport: stubTransport{err: errors.New("dial failed")}}
	if _, err := InstrumentedClient(failing, record).Get("https://provider.invalid/x"); err == nil {
		t.Error("Get(transport failure) = nil, want the dial error")
	}
	if len(counted) != 0 {
		t.Errorf("counted = %v, want transport failures uncounted", counted)
	}

	if client := InstrumentedClient(nil, record); client == nil || client.Timeout == 0 {
		t.Error("InstrumentedClient(nil) did not start from the bounded default client")
	}
}

// TestCountingTransportNilBaseUsesDefaultTransport proves a client
// built from no base still round-trips (the production cmd path,
// where the fetch transport is left nil).
func TestCountingTransportNilBaseUsesDefaultTransport(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	var counted []int
	client := InstrumentedClient(nil, func(code int) { counted = append(counted, code) })
	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("Get() error = %v, want nil through the default transport", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent || len(counted) != 1 || counted[0] != http.StatusNoContent {
		t.Errorf("status = %d counted = %v, want the 204 counted once", resp.StatusCode, counted)
	}
}
