// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-collector-cicd-run/producer"
	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/conformance"
	"github.com/eshu-hq/eshu-sdk/factschema/fixturepack"
)

const (
	producerFixturePath    = "testdata/conformance/producer-fixture.json"
	producerFixturePinPath = "testdata/conformance/producer-fixture.pin.json"
)

// TestProducerFixtureConformance drives the real Handler.Handle collection path
// against an offline local httptest.Server and verifies schema compliance,
// SDK contract compliance, share-safety, placeholder-host discipline,
// cross-run determinism, manifest declaration coverage, and committed
// fixture/pin agreement.
func TestProducerFixtureConformance(t *testing.T) {
	t.Parallel()

	ts := conformanceGitHubServer(t, "conformance-stub-credential")
	t.Cleanup(ts.Close)

	contract := Contract()
	unschematizedKinds := []string{
		producer.KindPipelineDefinition,
		producer.KindJob,
	}
	for _, kind := range unschematizedKinds {
		if _, hasSchema := fixturepack.SchemaFor(kind); hasSchema {
			t.Fatalf("kind %q now ships a fixturepack schema; remove it from AllowUnschematizedKinds", kind)
		}
	}

	handler := testHandler(conformanceHandlerEnv(ts.URL), ts)
	req := conformanceRequest()

	collect := func() (sdk.Result, error) {
		result, err := handler.Handle(context.Background(), req)
		if err != nil {
			return sdk.Result{}, err
		}
		// Zero wall-clock fetch latency after checking it is non-negative so
		// repeated Collect calls remain byte-identical across CPU loads and
		// race runs.
		for i := range result.Statuses {
			if result.Statuses[i].SourceLatencyMS < 0 {
				t.Errorf("status[%d].SourceLatencyMS = %d, want >= 0", i, result.Statuses[i].SourceLatencyMS)
			}
			result.Statuses[i].SourceLatencyMS = 0
		}
		return result, nil
	}

	opts := conformance.VerifyProducerFixtureOptions{
		ProducerFixtureOptions: conformance.ProducerFixtureOptions{
			PayloadSchemas:          fixturepack.Schemas(),
			AllowUnschematizedKinds: unschematizedKinds,
			Contract:                &contract,
			HostRewrites:            map[string]string{ts.URL: "https://cicd.example.test"},
			EnforcePlaceholderHosts: true,
		},
		Collect: collect,
	}

	if os.Getenv("ESHU_UPDATE_PRODUCER_FIXTURE") == "1" {
		artifact, err := conformance.VerifyProducerFixture(opts)
		if err != nil {
			t.Fatalf("VerifyProducerFixture(update) error = %v", err)
		}
		writeConformanceFixtures(t, artifact)
	}

	committedJSON, err := os.ReadFile(producerFixturePath)
	if err != nil {
		t.Fatalf("ReadFile(%s) error = %v", producerFixturePath, err)
	}
	committedPinBytes, err := os.ReadFile(producerFixturePinPath)
	if err != nil {
		t.Fatalf("ReadFile(%s) error = %v", producerFixturePinPath, err)
	}
	var committedPin conformance.ProducerFixturePin
	if err := json.Unmarshal(committedPinBytes, &committedPin); err != nil {
		t.Fatalf("Unmarshal(%s) error = %v", producerFixturePinPath, err)
	}

	opts.CommittedJSON = committedJSON
	opts.CommittedSHA256 = committedPin.SHA256

	artifact, err := conformance.VerifyProducerFixture(opts)
	if err != nil {
		t.Fatalf("VerifyProducerFixture() error = %v", err)
	}

	wantPin := artifact.Pin(producerFixturePath)
	if !reflect.DeepEqual(committedPin, wantPin) {
		t.Errorf("committed pin = %+v, want %+v", committedPin, wantPin)
	}

	manifest := loadManifest(t)
	declared := make(map[string]bool, len(manifest.Spec.EmittedFacts))
	for _, fact := range manifest.Spec.EmittedFacts {
		declared[fact.Kind] = true
	}
	for _, kind := range artifact.FactKinds {
		if !declared[kind] {
			t.Errorf("emitted fact kind %q is not declared in manifest.yaml", kind)
		}
	}

	wantKinds := []string{
		producer.KindArtifact,
		producer.KindDeploymentEvent,
		producer.KindEnvironmentObservation,
		producer.KindJob,
		producer.KindPipelineDefinition,
		producer.KindRun,
		producer.KindStep,
		producer.KindTriggerEdge,
	}
	if !reflect.DeepEqual(artifact.FactKinds, wantKinds) {
		t.Errorf("artifact.FactKinds = %v, want %v", artifact.FactKinds, wantKinds)
	}
}

func conformanceHandlerEnv(apiBaseURL string) func(string) string {
	instances := `[{"instance_id":"cicd-run-primary","collector_kind":"ci_cd_run",` +
		`"mode":"continuous","enabled":true,"claims_enabled":true,` +
		`"configuration":{"targets":[{"provider":"github_actions",` +
		`"scope_id":"ci-cd:github-actions:example-org/example-repo",` +
		`"repository":"example-org/example-repo","token_env":"GITHUB_TOKEN",` +
		`"allowed_repositories":["example-org/example-repo"],` +
		`"api_base_url":"` + apiBaseURL + `",` +
		`"source_uri":"https://cicd.example.test/example-org/example-repo",` +
		`"max_runs":1,"max_jobs":25,"max_artifacts":25,"max_deployments":10}]}}]`
	return func(key string) string {
		switch key {
		case producer.EnvCollectorInstances:
			return instances
		case producer.EnvCollectorInstanceID:
			return "cicd-run-primary"
		case "GITHUB_TOKEN":
			return "conformance-stub-credential"
		default:
			return ""
		}
	}
}

func conformanceRequest() sdk.Request {
	claim := sdk.Claim{
		ComponentID:   ComponentID,
		InstanceID:    "cicd-run-primary",
		CollectorKind: CollectorKind,
		SourceSystem:  SourceSystem,
		Scope:         sdk.Scope{ID: "ci-cd:github-actions:example-org/example-repo", Kind: "ci_cd_run_scope"},
		SourceRunID:   "123456",
		GenerationID:  "gen-conformance-1",
		WorkItemID:    "work-conformance-1",
		FencingToken:  "fence-1",
		Attempt:       1,
		Deadline:      time.Date(2035, 1, 1, 0, 0, 0, 0, time.UTC),
		ConfigHandle:  "component-config:cicd-run",
	}
	return handlerRequest(claim, nil)
}

func conformanceGitHubServer(t *testing.T, wantToken string) *httptest.Server {
	t.Helper()

	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+wantToken {
			t.Errorf("Authorization = %q, want expected claim Bearer", got)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/example-org/example-repo/actions/runs":
			_, _ = w.Write([]byte(`{"total_count":1,"workflow_runs":[{` +
				`"id":123456,"workflow_id":42,"name":"CI","run_attempt":1,"run_number":42,` +
				`"event":"workflow_run","status":"completed","conclusion":"success",` +
				`"head_branch":"main","head_sha":"0123456789abcdef0123456789abcdef01234567",` +
				`"run_started_at":"2026-10-27T00:00:00Z","updated_at":"2026-10-27T00:05:00Z",` +
				`"html_url":"https://cicd.example.test/example-org/example-repo/actions/runs/123456",` +
				`"path":".github/workflows/ci.yml",` +
				`"repository":{"full_name":"example-org/example-repo","html_url":"https://cicd.example.test/example-org/example-repo"},` +
				`"actor":{"login":"octocat"},` +
				`"triggering_workflow_run":{"id":123400}}]}`))
		case "/repos/example-org/example-repo/actions/runs/123456/jobs":
			_, _ = w.Write([]byte(`{"total_count":1,"jobs":[{` +
				`"id":2001,"name":"build-and-deploy","status":"completed","conclusion":"success",` +
				`"started_at":"2026-10-27T00:01:00Z","completed_at":"2026-10-27T00:04:00Z",` +
				`"labels":["ubuntu-latest"],"environment":{"name":"production"},` +
				`"steps":[{"number":1,"name":"actions/checkout@v4","status":"completed","conclusion":"success",` +
				`"started_at":"2026-10-27T00:01:05Z","completed_at":"2026-10-27T00:01:20Z"}]}]}`))
		case "/repos/example-org/example-repo/actions/runs/123456/artifacts":
			_, _ = w.Write([]byte(`{"total_count":1,"artifacts":[{` +
				`"id":3001,"name":"app-linux-amd64","artifact_type":"binary",` +
				`"digest":"sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",` +
				`"size_in_bytes":4096,` +
				`"archive_download_url":"https://cicd.example.test/repos/example-org/example-repo/actions/artifacts/3001/zip",` +
				`"created_at":"2026-10-27T00:03:00Z","expires_at":"2026-11-26T00:03:00Z","expired":false,` +
				`"workflow_run":{"id":123456,"head_sha":"0123456789abcdef0123456789abcdef01234567"}}]}`))
		case "/repos/example-org/example-repo/deployments":
			_, _ = w.Write([]byte(`[{` +
				`"id":4001,"environment":"production","original_environment":"production",` +
				`"sha":"0123456789abcdef0123456789abcdef01234567","ref":"main","task":"deploy",` +
				`"description":"Deploy release build","created_at":"2026-10-27T00:04:00Z",` +
				`"updated_at":"2026-10-27T00:04:30Z","production_environment":true,"transient_environment":false}]`))
		case "/repos/example-org/example-repo/deployments/4001/statuses":
			_, _ = w.Write([]byte(`[{` +
				`"id":5001,"state":"success","environment":"production","description":"Deployment succeeded",` +
				`"environment_url":"https://app.example.test",` +
				`"log_url":"https://cicd.example.test/example-org/example-repo/actions/runs/123456",` +
				`"created_at":"2026-10-27T00:04:30Z","updated_at":"2026-10-27T00:04:30Z"}]`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
}

func writeConformanceFixtures(t *testing.T, artifact conformance.ProducerFixtureArtifact) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(producerFixturePath), 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(producerFixturePath, artifact.CanonicalJSON, 0o644); err != nil {
		t.Fatalf("WriteFile(%s) error = %v", producerFixturePath, err)
	}
	pinBytes, err := json.MarshalIndent(artifact.Pin(producerFixturePath), "", "  ")
	if err != nil {
		t.Fatalf("MarshalIndent(pin) error = %v", err)
	}
	pinBytes = append(pinBytes, '\n')
	if err := os.WriteFile(producerFixturePinPath, pinBytes, 0o644); err != nil {
		t.Fatalf("WriteFile(%s) error = %v", producerFixturePinPath, err)
	}
}
