// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-collector-cicd-run/producer"
	sdk "github.com/eshu-hq/eshu-sdk/collector"
	sdkotel "github.com/eshu-hq/eshu-sdk/otel"
	"github.com/eshu-hq/eshu-sdk/runtimecontract/telemetrycontract"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const telemetryTraceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

// slowGitHubServer mirrors handleGitHubServer with a delay on the runs
// list so the measured source latency is observably non-zero.
func slowGitHubServer(t *testing.T, wantToken string, delay time.Duration) *httptest.Server {
	t.Helper()

	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+wantToken {
			t.Errorf("Authorization = %q, want the claim Bearer", got)
		}
		switch r.URL.Path {
		case "/repos/example-org/example-repo/actions/runs":
			time.Sleep(delay)
			_, _ = w.Write([]byte(`{"total_count":1,"workflow_runs":[{` +
				`"id":123456,"workflow_id":42,"name":"CI","run_attempt":1,"run_number":42,` +
				`"event":"push","status":"completed","conclusion":"success",` +
				`"head_branch":"main","head_sha":"0123456789abcdef0123456789abcdef01234567",` +
				`"run_started_at":"2026-10-27T00:00:00Z","updated_at":"2026-10-27T00:05:00Z",` +
				`"html_url":"https://github.com/example-org/example-repo/actions/runs/123456",` +
				`"path":".github/workflows/ci.yml",` +
				`"repository":{"full_name":"example-org/example-repo","html_url":"https://github.com/example-org/example-repo"},` +
				`"actor":{"login":"octocat"}}]}`))
		case "/repos/example-org/example-repo/actions/runs/123456/jobs":
			_, _ = w.Write([]byte(`{"total_count":1,"jobs":[{` +
				`"id":2001,"name":"build","status":"completed","conclusion":"success",` +
				`"started_at":"2026-10-27T00:01:00Z","completed_at":"2026-10-27T00:04:00Z",` +
				`"labels":["ubuntu-latest"],"steps":[]}]}`))
		case "/repos/example-org/example-repo/actions/runs/123456/artifacts":
			_, _ = w.Write([]byte(`{"total_count":0,"artifacts":[]}`))
		case "/repos/example-org/example-repo/deployments":
			_, _ = w.Write([]byte(`[]`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
}

// TestHandleEmitsLiveTelemetry proves one handled claim records the
// eshu_dp_ci_cd_run_* signals onto the wired meter, opens the
// ci_cd_run.observe and ci_cd_run.fetch spans under the host trace,
// and stamps the measured source latency onto the result status.
func TestHandleEmitsLiveTelemetry(t *testing.T) {
	t.Parallel()

	server := slowGitHubServer(t, "token-for-tests-only", 30*time.Millisecond)
	t.Cleanup(server.Close)

	reader := sdkmetric.NewManualReader()
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	recorder := tracetest.NewSpanRecorder()
	tracerProvider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))

	handler := testHandler(handlerEnv(server.URL), server)
	handler.Meter = meterProvider.Meter("test")
	handler.Tracer = tracerProvider.Tracer("test")

	ctx := sdkotel.ExtractTraceContext(context.Background(),
		&sdk.TraceContext{Traceparent: telemetryTraceparent})
	result, err := handler.Handle(ctx, handlerRequest(handlerClaim(), nil))
	if err != nil {
		t.Fatalf("Handle() error = %v, want nil", err)
	}
	if result.State != sdk.ResultComplete {
		t.Fatalf("State = %q, want complete", result.State)
	}
	if len(result.Statuses) != 1 || result.Statuses[0].SourceLatencyMS < 10 {
		t.Errorf("Statuses = %+v, want the slowed fetch stamped as >=10ms latency", result.Statuses)
	}

	spans := map[string]sdktrace.ReadOnlySpan{}
	for _, span := range recorder.Ended() {
		spans[span.Name()] = span
	}
	observe, okObserve := spans[producer.SpanObserve]
	fetch, okFetch := spans[producer.SpanFetch]
	if !okObserve || !okFetch {
		t.Fatalf("ended spans = %v, want %s and %s", recorder.Ended(), producer.SpanObserve, producer.SpanFetch)
	}
	if got := observe.Parent().TraceID().String(); got != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Errorf("observe parent trace = %q, want the host traceparent trace", got)
	}
	if got := observe.Parent().SpanID().String(); got != "00f067aa0ba902b7" {
		t.Errorf("observe parent span = %q, want the host traceparent span", got)
	}
	if fetch.Parent().SpanID() != observe.SpanContext().SpanID() {
		t.Errorf("fetch parent = %v, want the observe span", fetch.Parent())
	}

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("Collect() error = %v, want nil", err)
	}
	telemetry, err := sdkotel.ConvertResourceMetrics(rm)
	if err != nil {
		t.Fatalf("ConvertResourceMetrics() error = %v, want nil", err)
	}
	if telemetry == nil {
		t.Fatal("telemetry = nil, want the recorded claim deltas")
	}
	counters := map[string]float64{}
	for _, counter := range telemetry.Counters {
		counters[counter.Name+"|"+counter.Labels[producer.LabelStatusClass]+"|"+counter.Labels[producer.LabelFactKind]] += counter.Value
	}
	if got := counters[producer.MetricProviderRequests+"|"+producer.StatusClassSuccess+"|"]; got < 4 {
		t.Errorf("provider_requests{success} = %v, want every completed fetch response counted", got)
	}
	if got := counters[producer.MetricFactsEmitted+"||"+producer.KindRun]; got != 1 {
		t.Errorf("facts_emitted{ci.run} = %v, want 1", got)
	}
	foundHistogram := false
	for _, histogram := range telemetry.Histograms {
		if histogram.Name == producer.MetricFetchDuration && histogram.Count == 1 && histogram.Sum > 0 {
			foundHistogram = true
		}
	}
	if !foundHistogram {
		t.Errorf("histograms = %+v, want one fetch-duration observation", telemetry.Histograms)
	}
}

// TestHandleFailureLogsCanonicalJSON proves the wired canonical logger
// receives the bounded failure diagnostic as one structured JSON
// record with the unified keys, and never the credential.
func TestHandleFailureLogsCanonicalJSON(t *testing.T) {
	t.Parallel()

	bootstrap, err := telemetrycontract.NewBootstrap("eshu-collector-cicd-run")
	if err != nil {
		t.Fatalf("NewBootstrap() error = %v, want nil", err)
	}
	var logBuffer bytes.Buffer
	handler := Handler{
		Getenv: func(string) string { return "" },
		Logger: telemetrycontract.NewLoggerWithWriter(bootstrap, "collector", "collector", &logBuffer),
	}
	result, err := handler.Handle(context.Background(), handlerRequest(handlerClaim(), nil))
	if err != nil {
		t.Fatalf("Handle() error = %v, want nil", err)
	}
	if result.State != sdk.ResultTerminal {
		t.Fatalf("State = %q, want terminal for the missing activation", result.State)
	}
	var record map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(logBuffer.Bytes()), &record); err != nil {
		t.Fatalf("log line is not JSON: %v\n%s", err, logBuffer.String())
	}
	for _, key := range []string{"timestamp", "severity_text", "message", "service_name", "component", "runtime_role", "claim", "scope"} {
		if _, ok := record[key]; !ok {
			t.Errorf("log record missing canonical key %q: %v", key, record)
		}
	}
	if record["message"] != "collector claim failed" {
		t.Errorf("message = %v, want the bounded failure diagnostic", record["message"])
	}
	if strings.Contains(logBuffer.String(), "token-for-tests-only") {
		t.Error("log record carries credential material")
	}
}

// TestHandleFetchFailureStampsLatency proves a failed fetch still
// stamps its measured latency onto the retryable status.
func TestHandleFetchFailureStampsLatency(t *testing.T) {
	t.Parallel()

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(30 * time.Millisecond)
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(server.Close)

	handler := testHandler(handlerEnv(server.URL), server)
	result, err := handler.Handle(context.Background(), handlerRequest(handlerClaim(), nil))
	if err != nil {
		t.Fatalf("Handle() error = %v, want nil", err)
	}
	if result.State != sdk.ResultRetryable {
		t.Fatalf("State = %q, want retryable for the provider 502", result.State)
	}
	if len(result.Statuses) != 1 || result.Statuses[0].SourceLatencyMS < 10 {
		t.Errorf("Statuses = %+v, want the failed fetch stamped as >=10ms latency", result.Statuses)
	}
}
