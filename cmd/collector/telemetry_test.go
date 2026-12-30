// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	collector "github.com/eshu-hq/eshu-collector-cicd-run"
	"github.com/eshu-hq/eshu-collector-cicd-run/producer"
	sdk "github.com/eshu-hq/eshu-sdk/collector"
	sdkotel "github.com/eshu-hq/eshu-sdk/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const testTraceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

// telemetryRequest builds the host_minted claim as a Go struct (the
// same shape stdioRequest marshals) so TraceContext can ride it.
func telemetryRequest(traceparent string) sdk.Request {
	claim := sdk.Claim{
		ComponentID: collector.ComponentID, InstanceID: "cicd-run-primary",
		CollectorKind: collector.CollectorKind, SourceSystem: collector.SourceSystem,
		Scope:        sdk.Scope{ID: "ci-cd:github-actions:example-org/example-repo", Kind: "ci_cd_run_scope"},
		SourceRunID:  "123456",
		GenerationID: "gen-stdio-1", WorkItemID: "work-1",
		FencingToken: "7", Attempt: 1,
		Deadline:     time.Now().UTC().Add(time.Hour),
		ConfigHandle: "component-config:cicd-run",
	}
	req := sdk.Request{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		Claim:           claim,
		Contract:        collector.Contract(),
		Config: map[string]any{
			producer.HostMintedTokenKey: map[string]any{
				"token":    "stdio-minted-token",
				"scope_id": "ci-cd:github-actions:example-org/example-repo",
			},
		},
	}
	if traceparent != "" {
		req.TraceContext = &sdk.TraceContext{Traceparent: traceparent}
	}
	return req
}

// recordSpans installs a span recorder on each bootstrapped runtime
// for the duration of one sequential test.
func recordSpans(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()

	recorder := tracetest.NewSpanRecorder()
	previous := telemetryHook
	telemetryHook = func(runtime *sdkotel.CollectorRuntime) {
		runtime.TracerProvider.RegisterSpanProcessor(recorder)
	}
	t.Cleanup(func() { telemetryHook = previous })
	return recorder
}

func assertClaimSpans(t *testing.T, recorder *tracetest.SpanRecorder, wantTrace, wantParentSpan string) {
	t.Helper()

	names := map[string]bool{}
	for _, span := range recorder.Ended() {
		names[span.Name()] = true
		if span.Name() == producer.SpanObserve {
			if got := span.Parent().TraceID().String(); got != wantTrace {
				t.Errorf("observe parent trace = %q, want %q", got, wantTrace)
			}
			if got := span.Parent().SpanID().String(); got != wantParentSpan {
				t.Errorf("observe parent span = %q, want %q", got, wantParentSpan)
			}
		}
	}
	if !names[producer.SpanObserve] || !names[producer.SpanFetch] {
		t.Errorf("ended span names = %v, want %s and %s after shutdown",
			names, producer.SpanObserve, producer.SpanFetch)
	}
}

func assertTelemetry(t *testing.T, result sdk.Result) {
	t.Helper()

	if result.Telemetry == nil {
		t.Fatal("Result.Telemetry = nil, want the relayed claim deltas")
	}
	names := map[string]bool{}
	for _, counter := range result.Telemetry.Counters {
		names[counter.Name] = true
		if !strings.HasPrefix(counter.Name, collector.MetricsPrefix) {
			t.Errorf("counter %q outside the manifest prefix %q", counter.Name, collector.MetricsPrefix)
		}
	}
	for _, histogram := range result.Telemetry.Histograms {
		names[histogram.Name] = true
	}
	for _, want := range []string{
		producer.MetricProviderRequests, producer.MetricFactsEmitted, producer.MetricFetchDuration,
	} {
		if !names[want] {
			t.Errorf("telemetry series = %v, missing %q", names, want)
		}
	}
}

// TestClaimHandlerJoinsRequestTraceContext proves the bootstrap joins
// the host trace from req.TraceContext and relays Result.Telemetry.
func TestClaimHandlerJoinsRequestTraceContext(t *testing.T) {
	server := stdioServer(t)
	t.Cleanup(server.Close)
	recorder := recordSpans(t)

	var stderr bytes.Buffer
	result, err := claimHandler(&stderr, stdioEnv(server.URL), nil)(
		context.Background(), telemetryRequest(testTraceparent))
	if err != nil {
		t.Fatalf("claimHandler() error = %v, want nil", err)
	}
	if result.State != sdk.ResultComplete {
		t.Fatalf("State = %q, want complete (stderr: %s)", result.State, stderr.String())
	}
	assertTelemetry(t, result)
	// The handler already ran its deferred Shutdown: spans are ended.
	assertClaimSpans(t, recorder, "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7")
}

// TestRunClaimEnvTraceparentFallback proves the TRACEPARENT
// environment fallback joins the host trace over stdio while stdout
// stays one pure JSON result document.
func TestRunClaimEnvTraceparentFallback(t *testing.T) {
	t.Setenv("TRACEPARENT", testTraceparent)
	server := stdioServer(t)
	t.Cleanup(server.Close)
	recorder := recordSpans(t)

	var stdout, stderr bytes.Buffer
	err := run(context.Background(), nil,
		strings.NewReader(stdioRequest(t)), &stdout, &stderr, stdioEnv(server.URL))
	if err != nil {
		t.Fatalf("run() error = %v, want nil", err)
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("stdout lines = %d, want exactly one JSON result document:\n%s", len(lines), stdout.String())
	}
	var result sdk.Result
	if err := json.Unmarshal([]byte(lines[0]), &result); err != nil {
		t.Fatalf("stdout is not pure result JSON: %v", err)
	}
	if result.State != sdk.ResultComplete {
		t.Fatalf("State = %q, want complete (stderr: %s)", result.State, stderr.String())
	}
	assertTelemetry(t, result)
	assertClaimSpans(t, recorder, "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7")
	if strings.Contains(stdout.String(), "stdio-minted-token") {
		t.Error("stdout result carries the claim credential")
	}
	if strings.Contains(stderr.String(), "stdio-minted-token") {
		t.Error("stderr diagnostics carry the claim credential")
	}
}

// TestRunClaimFailureLogsCanonicalStderr proves a failed claim logs
// one canonical JSON record to stderr carrying the joined trace id,
// while stdout still carries only the result.
func TestRunClaimFailureLogsCanonicalStderr(t *testing.T) {
	t.Setenv("TRACEPARENT", testTraceparent)
	server := stdioServer(t)
	t.Cleanup(server.Close)

	req := telemetryRequest("")
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	// Break the activation so the claim terminal-fails before fetching.
	brokenEnv := func(key string) string {
		if key == producer.EnvCollectorInstances {
			return "not-json"
		}
		return stdioEnv(server.URL)(key)
	}
	var stdout, stderr bytes.Buffer
	if err := run(context.Background(), nil,
		strings.NewReader(string(raw)), &stdout, &stderr, brokenEnv); err != nil {
		t.Fatalf("run() error = %v, want nil", err)
	}
	var result sdk.Result
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &result); err != nil {
		t.Fatalf("stdout is not pure result JSON: %v", err)
	}
	if result.State != sdk.ResultTerminal {
		t.Fatalf("State = %q, want terminal", result.State)
	}
	found := false
	for _, line := range strings.Split(strings.TrimSpace(stderr.String()), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil {
			continue
		}
		if record["message"] == "collector claim failed" {
			found = true
			if record["trace_id"] != "4bf92f3577b34da6a3ce929d0e0e4736" {
				t.Errorf("trace_id = %v, want the env traceparent trace", record["trace_id"])
			}
			if record["service_name"] != serviceName {
				t.Errorf("service_name = %v, want %q", record["service_name"], serviceName)
			}
		}
	}
	if !found {
		t.Errorf("stderr carries no canonical failure record:\n%s", stderr.String())
	}
}

// shutdownCtxProcessor records whether Shutdown received a live ctx.
type shutdownCtxProcessor struct {
	mu            sync.Mutex
	ended         []sdktrace.ReadOnlySpan
	shutdownCalls int
	shutdownErr   error
}

func (p *shutdownCtxProcessor) OnStart(context.Context, sdktrace.ReadWriteSpan) {}
func (p *shutdownCtxProcessor) OnEnd(s sdktrace.ReadOnlySpan) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ended = append(p.ended, s)
}

func (p *shutdownCtxProcessor) Shutdown(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.shutdownCalls++
	p.shutdownErr = ctx.Err()
	return nil
}
func (p *shutdownCtxProcessor) ForceFlush(context.Context) error { return nil }
func (p *shutdownCtxProcessor) snapshot() (int, int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.ended), p.shutdownCalls, p.shutdownErr
}

// TestClaimHandlerDropsTelemetryOverResultBudget proves the byte cap
// is enforced after telemetry is attached: facts survive, telemetry
// drops, and a bounded warning lands on stderr.
func TestClaimHandlerDropsTelemetryOverResultBudget(t *testing.T) {
	server := stdioServer(t)
	t.Cleanup(server.Close)

	var probeStderr bytes.Buffer
	probe, err := claimHandler(&probeStderr, stdioEnv(server.URL), nil)(
		context.Background(), telemetryRequest(""))
	if err != nil || probe.Telemetry == nil {
		t.Fatalf("probe = (%v, telemetry=%v), want complete with telemetry", err, probe.Telemetry != nil)
	}
	rawWith, err := json.Marshal(probe)
	if err != nil {
		t.Fatal(err)
	}
	probe.Telemetry = nil
	rawWithout, err := json.Marshal(probe)
	if err != nil {
		t.Fatal(err)
	}
	// Place the cap at the midpoint between the facts-only and telemetry-bearing
	// probe sizes so RFC3339Nano trailing-zero length jitter across timestamps
	// cannot push a valid facts-only response over the budget while still
	// guaranteeing the telemetry-bearing response exceeds it.
	withBytes := int64(len(rawWith) + 1)
	withoutBytes := int64(len(rawWithout) + 1)
	capBytes := withoutBytes + (withBytes-withoutBytes)/2
	if capBytes <= withoutBytes+64 || withBytes <= capBytes {
		t.Fatalf("probe sizes with=%d without=%d (cap=%d) cannot reliably exercise the cap", len(rawWith), len(rawWithout), capBytes)
	}
	req := telemetryRequest("")
	req.Config["max_result_bytes"] = capBytes
	var stderr bytes.Buffer
	result, err := claimHandler(&stderr, stdioEnv(server.URL), nil)(context.Background(), req)
	if err != nil {
		t.Fatalf("claimHandler() error = %v, want nil", err)
	}
	if result.State != sdk.ResultComplete || len(result.Facts) == 0 {
		t.Fatalf("State = %q facts=%d, want facts surviving (stderr: %s)", result.State, len(result.Facts), stderr.String())
	}
	if result.Telemetry != nil {
		t.Errorf("Telemetry = %+v, want nil over the result budget", result.Telemetry)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(raw)+1) > capBytes {
		t.Errorf("result bytes = %d, want within cap %d", len(raw)+1, capBytes)
	}
	if !strings.Contains(stderr.String(), "telemetry") || !strings.Contains(stderr.String(), "WARN") {
		t.Errorf("stderr = %q, want a bounded WARN about dropped telemetry", stderr.String())
	}
	for _, canary := range []string{"stdio-minted-token", "example-org/example-repo"} {
		if strings.Contains(stderr.String(), canary) {
			t.Errorf("stderr carries canary %q", canary)
		}
	}
}

// TestClaimHandlerCanceledContextStillCollectsAndShutsDown proves a
// canceled parent ctx cannot starve metric collection or span flush.
func TestClaimHandlerCanceledContextStillCollectsAndShutsDown(t *testing.T) {
	server := stdioServer(t)
	t.Cleanup(server.Close)

	processor := &shutdownCtxProcessor{}
	previous := telemetryHook
	telemetryHook = func(runtime *sdkotel.CollectorRuntime) {
		runtime.TracerProvider.RegisterSpanProcessor(processor)
	}
	t.Cleanup(func() { telemetryHook = previous })

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var stderr bytes.Buffer
	result, err := claimHandler(&stderr, stdioEnv(server.URL), nil)(ctx, telemetryRequest(testTraceparent))
	if err != nil {
		t.Fatalf("claimHandler() error = %v, want nil", err)
	}
	if result.Telemetry == nil {
		t.Fatalf("Telemetry = nil under canceled ctx, want collected deltas (state %q, stderr: %s)", result.State, stderr.String())
	}
	ended, shutdownCalls, shutdownErr := processor.snapshot()
	if shutdownCalls != 1 || shutdownErr != nil {
		t.Errorf("processor Shutdown calls=%d ctx.Err()=%v, want one live shutdown", shutdownCalls, shutdownErr)
	}
	if ended == 0 {
		t.Error("processor saw no ended spans under canceled ctx")
	}
}

// TestClaimHandlerBootstrapFailureDegrades proves a telemetry config
// fault degrades to the plain handler: the claim still serves, with
// no Result.Telemetry and a bounded stderr note.
func TestClaimHandlerBootstrapFailureDegrades(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "https://user:canary-secret@otlp-canary.invalid:4317")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "bogus-protocol")
	server := stdioServer(t)
	t.Cleanup(server.Close)

	var stderr bytes.Buffer
	result, err := claimHandler(&stderr, stdioEnv(server.URL), nil)(
		context.Background(), telemetryRequest(""))
	if err != nil {
		t.Fatalf("claimHandler() error = %v, want nil", err)
	}
	if result.State != sdk.ResultComplete {
		t.Fatalf("State = %q, want complete despite the telemetry fault", result.State)
	}
	if result.Telemetry != nil {
		t.Errorf("Telemetry = %+v, want nil when bootstrap degrades", result.Telemetry)
	}
	if !strings.Contains(stderr.String(), "telemetry bootstrap unavailable") {
		t.Errorf("stderr = %q, want the bounded degrade note", stderr.String())
	}
	for _, canary := range []string{"canary-secret", "otlp-canary", "user:", "OTEL_EXPORTER_OTLP_ENDPOINT", "bogus-protocol", "stdio-minted-token", "example-org/example-repo"} {
		if strings.Contains(stderr.String(), canary) {
			t.Errorf("stderr carries canary %q:\n%s", canary, stderr.String())
		}
	}
	// The degrade note is canonical JSON, not a formatted error string.
	noteFound := false
	for _, line := range strings.Split(strings.TrimSpace(stderr.String()), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil && record["message"] != nil &&
			strings.Contains(line, "telemetry bootstrap unavailable") {
			noteFound = true
		}
	}
	if !noteFound {
		t.Errorf("stderr carries no JSON degrade note:\n%s", stderr.String())
	}
}
