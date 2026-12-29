// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/eshu-hq/eshu-collector-cicd-run/producer"
	sdk "github.com/eshu-hq/eshu-sdk/collector"
	sdkotel "github.com/eshu-hq/eshu-sdk/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"gopkg.in/yaml.v3"
)

// TestTelemetryContractLiteralPins pins every telemetry contract
// literal directly against raw string/numeric literals rather than
// comparing constants to themselves, so a rename typo in code,
// manifest, or reference docs cannot pass silently.
func TestTelemetryContractLiteralPins(t *testing.T) {
	t.Parallel()

	t.Run("PrefixAndManifest", func(t *testing.T) {
		t.Parallel()
		const wantPrefix = "eshu_dp_ci_cd_run_"
		assertLiteral(t, "MetricsPrefix", MetricsPrefix, wantPrefix)
		assertLiteral(t, "manifest.yaml spec.telemetry.metricsPrefix", loadManifest(t).Spec.Telemetry.MetricsPrefix, wantPrefix)
		var embedded componentManifest
		if err := yaml.Unmarshal(ManifestYAML, &embedded); err != nil {
			t.Fatalf("yaml.Unmarshal(ManifestYAML) error = %v", err)
		}
		assertLiteral(t, "embedded ManifestYAML spec.telemetry.metricsPrefix", embedded.Spec.Telemetry.MetricsPrefix, wantPrefix)
	})

	t.Run("MetricAndSpanConstants", func(t *testing.T) {
		t.Parallel()
		for _, pin := range []struct{ label, got, want string }{
			{"MetricFetchDuration", producer.MetricFetchDuration, "eshu_dp_ci_cd_run_fetch_duration_seconds"},
			{"MetricProviderRequests", producer.MetricProviderRequests, "eshu_dp_ci_cd_run_provider_requests_total"},
			{"MetricFactsEmitted", producer.MetricFactsEmitted, "eshu_dp_ci_cd_run_facts_emitted_total"},
			{"MetricRateLimited", producer.MetricRateLimited, "eshu_dp_ci_cd_run_rate_limited_total"},
			{"MetricPartialGenerations", producer.MetricPartialGenerations, "eshu_dp_ci_cd_run_partial_generations_total"},
		} {
			assertLiteral(t, pin.label, pin.got, pin.want)
			if !strings.HasPrefix(pin.got, "eshu_dp_ci_cd_run_") {
				t.Errorf("%s = %q does not start with literal prefix %q", pin.label, pin.got, "eshu_dp_ci_cd_run_")
			}
		}
		assertLiteral(t, "SpanObserve", producer.SpanObserve, "ci_cd_run.observe")
		assertLiteral(t, "SpanFetch", producer.SpanFetch, "ci_cd_run.fetch")
	})

	t.Run("LabelAndVocabularyConstants", func(t *testing.T) {
		t.Parallel()
		for _, pin := range []struct{ name, got, want string }{
			{"LabelProvider", producer.LabelProvider, "provider"},
			{"LabelStatusClass", producer.LabelStatusClass, "status_class"},
			{"LabelFactKind", producer.LabelFactKind, "fact_kind"},
			{"LabelReason", producer.LabelReason, "reason"},
			{"ProviderGitHubActions", string(producer.ProviderGitHubActions), "github_actions"},
			{"ProviderGitLabCI", string(producer.ProviderGitLabCI), "gitlab_ci"},
			{"ProviderLabel(github_actions)", producer.ProviderLabel(producer.ProviderGitHubActions), "github_actions"},
			{"ProviderLabel(gitlab_ci)", producer.ProviderLabel(producer.ProviderGitLabCI), "gitlab_ci"},
			{"ProviderLabel(untrusted)", producer.ProviderLabel(producer.Provider("untrusted-provider")), "unknown"},
			{"StatusClassSuccess", producer.StatusClassSuccess, "success"},
			{"StatusClassRateLimited", producer.StatusClassRateLimited, "rate_limited"},
			{"StatusClassError", producer.StatusClassError, "error"},
			{"StatusClassAuthError", producer.StatusClassAuthError, "auth_error"},
			{"StatusClassAuthDenied", producer.StatusClassAuthDenied, "auth_denied"},
			{"Classify(200,token_env)", producer.ClassifyProviderStatusCode(http.StatusOK, "token_env"), "success"},
			{"Classify(429,token_env)", producer.ClassifyProviderStatusCode(http.StatusTooManyRequests, "token_env"), "rate_limited"},
			{"Classify(401,github_app)", producer.ClassifyProviderStatusCode(http.StatusUnauthorized, "github_app"), "auth_error"},
			{"Classify(403,github_app)", producer.ClassifyProviderStatusCode(http.StatusForbidden, "github_app"), "auth_error"},
			{"Classify(404,github_app)", producer.ClassifyProviderStatusCode(http.StatusNotFound, "github_app"), "auth_error"},
			{"Classify(401,host_minted)", producer.ClassifyProviderStatusCode(http.StatusUnauthorized, "host_minted"), "auth_denied"},
			{"Classify(500,token_env)", producer.ClassifyProviderStatusCode(http.StatusInternalServerError, "token_env"), "error"},
			{"ReasonRunsTruncated", producer.ReasonRunsTruncated, "runs_truncated"},
			{"ReasonJobsTruncated", producer.ReasonJobsTruncated, "jobs_truncated"},
			{"ReasonArtifactsTruncated", producer.ReasonArtifactsTruncated, "artifacts_truncated"},
			{"ReasonProviderWarning", producer.ReasonProviderWarning, "provider_warning"},
			{"ReasonRunsBackfillGap", producer.ReasonRunsBackfillGap, "runs_backfill_gap"},
			{"ReasonDeploymentsTruncated", producer.ReasonDeploymentsTruncated, "deployments_truncated"},
			{"PartialReason(truncated)", producer.PartialReason(producer.Window{Truncated: true}), "runs_truncated"},
			{"PartialReason(jobs)", producer.PartialReason(producer.Window{Evidences: []producer.Evidence{{JobsPartial: true}}}), "jobs_truncated"},
			{"PartialReason(artifacts)", producer.PartialReason(producer.Window{Evidences: []producer.Evidence{{ArtifactsPartial: true}}}), "artifacts_truncated"},
			{"PartialReason(warning)", producer.PartialReason(producer.Window{RateLimited: true}), "provider_warning"},
		} {
			assertLiteral(t, pin.name, pin.got, pin.want)
		}
		wantFactKinds := []string{
			"ci.pipeline_definition", "ci.run", "ci.job",
			"ci.step", "ci.artifact", "ci.trigger_edge",
			"ci.environment_observation", "ci.deployment_event", "ci.warning",
		}
		if got := producer.EmittedKinds(); !slices.Equal(got, wantFactKinds) {
			t.Errorf("EmittedKinds() = %v, want literal %v", got, wantFactKinds)
		}
	})

	t.Run("LiveEmittedTelemetryAndSpans", func(t *testing.T) {
		t.Parallel()
		server := partialRateLimitedGitHubServer(t, "token-for-tests-only")
		t.Cleanup(server.Close)

		reader := sdkmetric.NewManualReader()
		meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
		recorder := tracetest.NewSpanRecorder()
		tracerProvider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))

		handler := testHandler(handlerEnv(server.URL), server)
		handler.Meter = meterProvider.Meter("contract-pin")
		handler.Tracer = tracerProvider.Tracer("contract-pin")

		result, err := handler.Handle(context.Background(), handlerRequest(handlerClaim(), nil))
		if err != nil {
			t.Fatalf("Handle() error = %v, want nil", err)
		}
		if result.State != sdk.ResultPartial {
			t.Fatalf("State = %q, want partial", result.State)
		}
		var rm metricdata.ResourceMetrics
		if err := reader.Collect(context.Background(), &rm); err != nil {
			t.Fatalf("Collect() error = %v, want nil", err)
		}
		telemetry, err := sdkotel.ConvertResourceMetrics(rm)
		if err != nil || telemetry == nil {
			t.Fatalf("ConvertResourceMetrics() = (%v, %v), want live telemetry", telemetry, err)
		}
		assertLiveHistogramsPinned(t, telemetry.Histograms)
		assertLiveCountersPinned(t, telemetry.Counters)
		assertLiveSpansPinned(t, recorder.Ended())
	})

	t.Run("DocsReferenceBidirectionalMatch", func(t *testing.T) {
		t.Parallel()
		assertTelemetryDocsMatchLiterals(t)
		assertFactsDocMatchesLiterals(t)
	})
}

func assertLiteral(t *testing.T, name, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %q, want literal %q", name, got, want)
	}
}

// partialRateLimitedGitHubServer returns one workflow run on the runs
// endpoint and HTTP 429 on jobs so a single real claim exercises all
// five eshu_dp_ci_cd_run_* instruments and both ci_cd_run.* spans.
func partialRateLimitedGitHubServer(t *testing.T, wantToken string) *httptest.Server {
	t.Helper()
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+wantToken {
			t.Errorf("Authorization = %q, want claim Bearer", got)
		}
		switch r.URL.Path {
		case "/repos/example-org/example-repo/actions/runs":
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
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
}

func assertLiveHistogramsPinned(t *testing.T, histograms []sdk.HistogramDelta) {
	t.Helper()
	gotNames := make([]string, 0, len(histograms))
	for _, h := range histograms {
		gotNames = append(gotNames, h.Name)
	}
	slices.Sort(gotNames)
	if want := []string{"eshu_dp_ci_cd_run_fetch_duration_seconds"}; !slices.Equal(gotNames, want) {
		t.Fatalf("emitted histogram names = %v, want exact %v", gotNames, want)
	}
	h := histograms[0]
	if h.Unit != "s" || h.Count != 1 {
		t.Errorf("fetch_duration unit=%q count=%d, want unit=%q count=1", h.Unit, h.Count, "s")
	}
	wantBounds := []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}
	if !slices.Equal(h.Bounds, wantBounds) {
		t.Errorf("fetch_duration bounds = %v, want exact %v", h.Bounds, wantBounds)
	}
	if want := map[string]string{"provider": "github_actions"}; !reflect.DeepEqual(h.Labels, want) {
		t.Errorf("fetch_duration labels = %v, want exact %v", h.Labels, want)
	}
}

func assertLiveCountersPinned(t *testing.T, counters []sdk.CounterDelta) {
	t.Helper()
	wantLabelKeys := map[string][]string{
		"eshu_dp_ci_cd_run_provider_requests_total":   {"provider", "status_class"},
		"eshu_dp_ci_cd_run_facts_emitted_total":       {"fact_kind", "provider"},
		"eshu_dp_ci_cd_run_rate_limited_total":        {"provider"},
		"eshu_dp_ci_cd_run_partial_generations_total": {"provider", "reason"},
	}
	seen := map[string]bool{}
	for _, c := range counters {
		seen[c.Name] = true
		wantKeys, ok := wantLabelKeys[c.Name]
		if !ok {
			t.Errorf("unexpected emitted counter %q", c.Name)
			continue
		}
		if gotKeys := slices.Sorted(maps.Keys(c.Labels)); !slices.Equal(gotKeys, wantKeys) {
			t.Errorf("counter %q label keys = %v, want exact %v", c.Name, gotKeys, wantKeys)
		}
	}
	wantNames := []string{
		"eshu_dp_ci_cd_run_facts_emitted_total",
		"eshu_dp_ci_cd_run_partial_generations_total",
		"eshu_dp_ci_cd_run_provider_requests_total",
		"eshu_dp_ci_cd_run_rate_limited_total",
	}
	if gotNames := slices.Sorted(maps.Keys(seen)); !slices.Equal(gotNames, wantNames) {
		t.Fatalf("emitted counter names = %v, want exact %v", gotNames, wantNames)
	}
	for _, want := range []struct {
		name   string
		labels map[string]string
		min    float64
	}{
		{"eshu_dp_ci_cd_run_provider_requests_total", map[string]string{"provider": "github_actions", "status_class": "success"}, 1},
		{"eshu_dp_ci_cd_run_provider_requests_total", map[string]string{"provider": "github_actions", "status_class": "rate_limited"}, 1},
		{"eshu_dp_ci_cd_run_facts_emitted_total", map[string]string{"provider": "github_actions", "fact_kind": "ci.run"}, 1},
		{"eshu_dp_ci_cd_run_facts_emitted_total", map[string]string{"provider": "github_actions", "fact_kind": "ci.pipeline_definition"}, 1},
		{"eshu_dp_ci_cd_run_facts_emitted_total", map[string]string{"provider": "github_actions", "fact_kind": "ci.warning"}, 1},
		{"eshu_dp_ci_cd_run_rate_limited_total", map[string]string{"provider": "github_actions"}, 1},
		{"eshu_dp_ci_cd_run_partial_generations_total", map[string]string{"provider": "github_actions", "reason": "jobs_truncated"}, 1},
	} {
		var total float64
		found := false
		for _, c := range counters {
			if c.Name == want.name && reflect.DeepEqual(c.Labels, want.labels) {
				total += c.Value
				found = true
			}
		}
		if !found || total < want.min {
			t.Errorf("counter %q labels=%v total=%v found=%v, want >= %v", want.name, want.labels, total, found, want.min)
		}
	}
}

func assertLiveSpansPinned(t *testing.T, spans []sdktrace.ReadOnlySpan) {
	t.Helper()
	byName := map[string]sdktrace.ReadOnlySpan{}
	for _, span := range spans {
		byName[span.Name()] = span
	}
	wantNames := []string{"ci_cd_run.fetch", "ci_cd_run.observe"}
	if gotNames := slices.Sorted(maps.Keys(byName)); !slices.Equal(gotNames, wantNames) || len(spans) != 2 {
		t.Fatalf("emitted span names = %v (count %d), want exact %v", gotNames, len(spans), wantNames)
	}
	if attrs := byName["ci_cd_run.observe"].Attributes(); len(attrs) != 0 {
		t.Errorf("span ci_cd_run.observe attributes = %v, want none", attrs)
	}
	fetchAttrs := map[string]string{}
	for _, attr := range byName["ci_cd_run.fetch"].Attributes() {
		fetchAttrs[string(attr.Key)] = attr.Value.AsString()
	}
	if want := map[string]string{"provider": "github_actions"}; !reflect.DeepEqual(fetchAttrs, want) {
		t.Errorf("span ci_cd_run.fetch attributes = %v, want exact %v", fetchAttrs, want)
	}
}

type docMetricSpec struct {
	kind   string
	labels []string
}

func assertTelemetryDocsMatchLiterals(t *testing.T) {
	t.Helper()
	raw, err := os.ReadFile("docs/reference/telemetry.md")
	if err != nil {
		t.Fatalf("read docs/reference/telemetry.md: %v", err)
	}
	doc := string(raw)

	metricsSection := markdownSection(t, doc, "## Metrics")
	gotPrefix := ""
	for _, line := range strings.Split(metricsSection, "\n") {
		if strings.Contains(line, "manifest prefix") {
			if tokens := backtickTokens(line); len(tokens) > 0 {
				gotPrefix = tokens[0]
			}
			break
		}
	}
	assertLiteral(t, "docs/reference/telemetry.md manifest prefix", gotPrefix, "eshu_dp_ci_cd_run_")

	gotMetrics := map[string]docMetricSpec{}
	for _, cells := range markdownTableRows(metricsSection) {
		names := backtickTokens(cells[0])
		if len(names) != 1 || len(cells) < 3 {
			t.Fatalf("docs/reference/telemetry.md unexpected metric row %v", cells)
		}
		labels := backtickTokens(cells[2])
		slices.Sort(labels)
		gotMetrics[names[0]] = docMetricSpec{kind: cells[1], labels: labels}
	}
	wantMetrics := map[string]docMetricSpec{
		"eshu_dp_ci_cd_run_fetch_duration_seconds":    {kind: "histogram (seconds)", labels: []string{"provider"}},
		"eshu_dp_ci_cd_run_provider_requests_total":   {kind: "counter", labels: []string{"provider", "status_class"}},
		"eshu_dp_ci_cd_run_facts_emitted_total":       {kind: "counter", labels: []string{"fact_kind", "provider"}},
		"eshu_dp_ci_cd_run_rate_limited_total":        {kind: "counter", labels: []string{"provider"}},
		"eshu_dp_ci_cd_run_partial_generations_total": {kind: "counter", labels: []string{"provider", "reason"}},
	}
	if !reflect.DeepEqual(gotMetrics, wantMetrics) {
		t.Errorf("docs/reference/telemetry.md metrics table = %+v, want exact %+v", gotMetrics, wantMetrics)
	}

	gotVocab := map[string][]string{}
	factKindLinksFacts := false
	for _, line := range strings.Split(metricsSection, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "- `") {
			continue
		}
		tokens := backtickTokens(trimmed)
		if len(tokens) == 0 {
			continue
		}
		vals := tokens[1:]
		slices.Sort(vals)
		if len(vals) == 0 {
			vals = nil
		}
		gotVocab[tokens[0]] = vals
		if tokens[0] == "fact_kind" && strings.Contains(trimmed, "(facts.md)") {
			factKindLinksFacts = true
		}
	}
	wantVocab := map[string][]string{
		"provider":     {"github_actions", "gitlab_ci", "unknown"},
		"status_class": {"auth_denied", "auth_error", "error", "rate_limited", "success"},
		"fact_kind":    nil,
		"reason":       {"artifacts_truncated", "jobs_truncated", "provider_warning", "runs_truncated"},
	}
	if !reflect.DeepEqual(gotVocab, wantVocab) {
		t.Errorf("docs/reference/telemetry.md label vocabularies = %+v, want exact %+v", gotVocab, wantVocab)
	}
	if !factKindLinksFacts {
		t.Error("docs/reference/telemetry.md fact_kind bullet no longer links to facts.md")
	}

	gotSpans := map[string][]string{}
	for _, cells := range markdownTableRows(markdownSection(t, doc, "## Spans")) {
		names := backtickTokens(cells[0])
		if len(names) != 1 || len(cells) < 3 {
			t.Fatalf("docs/reference/telemetry.md unexpected span row %v", cells)
		}
		attrs := backtickTokens(cells[2])
		slices.Sort(attrs)
		if len(attrs) == 0 {
			attrs = nil
		}
		gotSpans[names[0]] = attrs
	}
	wantSpans := map[string][]string{"ci_cd_run.observe": nil, "ci_cd_run.fetch": {"provider"}}
	if !reflect.DeepEqual(gotSpans, wantSpans) {
		t.Errorf("docs/reference/telemetry.md spans table = %+v, want exact %+v", gotSpans, wantSpans)
	}
}

func assertFactsDocMatchesLiterals(t *testing.T) {
	t.Helper()
	raw, err := os.ReadFile("docs/reference/facts.md")
	if err != nil {
		t.Fatalf("read docs/reference/facts.md: %v", err)
	}
	var gotKinds []string
	for _, cells := range markdownTableRows(string(raw)) {
		if len(cells) > 0 {
			if tokens := backtickTokens(cells[0]); len(tokens) == 1 {
				gotKinds = append(gotKinds, tokens[0])
			}
		}
	}
	wantKinds := []string{
		"ci.pipeline_definition", "ci.run", "ci.job",
		"ci.step", "ci.artifact", "ci.trigger_edge",
		"ci.environment_observation", "ci.deployment_event", "ci.warning",
	}
	if !slices.Equal(gotKinds, wantKinds) {
		t.Errorf("docs/reference/facts.md kinds table = %v, want exact %v", gotKinds, wantKinds)
	}
}

func markdownSection(t *testing.T, doc, heading string) string {
	t.Helper()
	lines := strings.Split(doc, "\n")
	start := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == heading {
			start = i + 1
			break
		}
	}
	if start < 0 {
		t.Fatalf("heading %q not found in markdown", heading)
	}
	end := len(lines)
	for i := start; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "## ") {
			end = i
			break
		}
	}
	return strings.Join(lines[start:end], "\n")
}

func markdownTableRows(section string) [][]string {
	var rows [][]string
	inTable, seenSep := false, false
	for _, line := range strings.Split(section, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "|") || !strings.HasSuffix(trimmed, "|") {
			if inTable {
				break
			}
			continue
		}
		inTable = true
		parts := strings.Split(strings.TrimSuffix(strings.TrimPrefix(trimmed, "|"), "|"), "|")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		if !seenSep {
			seenSep = len(parts) > 0 && strings.Trim(parts[0], "-: ") == ""
			continue
		}
		rows = append(rows, parts)
	}
	return rows
}

func backtickTokens(s string) []string {
	var tokens []string
	for {
		start := strings.IndexByte(s, '`')
		if start < 0 {
			break
		}
		s = s[start+1:]
		end := strings.IndexByte(s, '`')
		if end < 0 {
			break
		}
		tokens = append(tokens, s[:end])
		s = s[end+1:]
	}
	return tokens
}
