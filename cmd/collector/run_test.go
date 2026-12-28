// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	collector "github.com/eshu-hq/eshu-collector-cicd-run"
	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/seed"
)

func TestRunDispatchesSeedSubcommand(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	err := run(context.Background(), []string{"seed", "--bad-flag"},
		strings.NewReader(""), &stdout, &stderr, func(string) string { return "" })
	if err == nil {
		t.Error("run(seed --bad-flag) = nil, want the seed flag failure through the dispatch")
	}
}

func TestRunClaimRejectsUnknownFlag(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	err := run(context.Background(), []string{"--no-such-flag"},
		strings.NewReader(""), &stdout, &stderr, func(string) string { return "" })
	if err == nil {
		t.Error("run(--no-such-flag) = nil, want the claim flag parse failure")
	}
}

func TestRunSeedFailsWhenDestIsAFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	blocker := filepath.Join(dir, "file")
	writeFile(t, blocker, "x", 0o600)
	var stdout bytes.Buffer
	if err := runSeed([]string{"--dest", blocker}, &stdout, func(string) string { return "" }); err == nil {
		t.Error("runSeed(dest is a file) = nil, want the seed failure")
	}
}

func TestSelectImageRefMatrix(t *testing.T) {
	t.Parallel()

	if got := seed.SelectImageRef("", ""); got != "" {
		t.Errorf("SelectImageRef(unset) = %q, want empty", got)
	}
	if got := seed.SelectImageRef("flag-ref\n", "env-ref"); got != "flag-ref" {
		t.Errorf("SelectImageRef() = %q, want the flag value with one newline trimmed", got)
	}
	if got := seed.SelectImageRef("", "env-ref\n"); got != "env-ref" {
		t.Errorf("SelectImageRef() = %q, want the environment value with one newline trimmed", got)
	}
}

func extractREADMERequestJSON(t *testing.T) string {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	const startMarker = "cat <<'EOF' > request.json\n"
	content := string(raw)
	start := strings.Index(content, startMarker)
	if start < 0 {
		t.Fatal("README.md missing request.json quickstart heredoc")
	}
	body := content[start+len(startMarker):]
	end := strings.Index(body, "\nEOF")
	if end < 0 {
		t.Fatal("README.md request.json heredoc missing closing EOF")
	}
	return body[:end]
}

func TestREADMEQuickstartRequestDecodesAndRuns(t *testing.T) {
	t.Parallel()

	requestJSON := extractREADMERequestJSON(t)

	// Verbatim run without GITHUB_TOKEN must decode and validate cleanly
	// through command.Run and return a structured SDK result (never a decode error).
	var stdout, stderr bytes.Buffer
	err := run(context.Background(), nil, strings.NewReader(requestJSON), &stdout, &stderr, func(string) string { return "" })
	if err != nil {
		t.Fatalf("run(README request.json verbatim) error = %v (stderr: %s)", err, stderr.String())
	}
	var verbatimResult sdk.Result
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &verbatimResult); err != nil {
		t.Fatalf("decode verbatim result: %v\n%s", err, stdout.String())
	}
	if verbatimResult.Claim.GenerationID != "gen-example" {
		t.Errorf("verbatim result generation_id = %q, want gen-example", verbatimResult.Claim.GenerationID)
	}

	// Same README request with a stubbed GitHub API and GITHUB_TOKEN must
	// complete and emit SDK-valid facts.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/octocat/hello-world/actions/runs":
			_, _ = w.Write([]byte(`{"total_count":1,"workflow_runs":[{` +
				`"id":123456,"workflow_id":42,"name":"CI","run_attempt":1,"run_number":42,` +
				`"event":"push","status":"completed","conclusion":"success",` +
				`"head_branch":"main","head_sha":"0123456789abcdef0123456789abcdef01234567",` +
				`"run_started_at":"2026-10-27T00:00:00Z","updated_at":"2026-10-27T00:05:00Z",` +
				`"html_url":"https://github.com/octocat/hello-world/actions/runs/123456",` +
				`"path":".github/workflows/ci.yml",` +
				`"repository":{"full_name":"octocat/hello-world","html_url":"https://github.com/octocat/hello-world"},` +
				`"actor":{"login":"octocat"}}]}`))
		case "/repos/octocat/hello-world/actions/runs/123456/jobs":
			_, _ = w.Write([]byte(`{"total_count":1,"jobs":[{` +
				`"id":2001,"name":"build","status":"completed","conclusion":"success",` +
				`"started_at":"2026-10-27T00:01:00Z","completed_at":"2026-10-27T00:04:00Z",` +
				`"labels":["ubuntu-latest"],"steps":[]}]}`))
		case "/repos/octocat/hello-world/actions/runs/123456/artifacts":
			_, _ = w.Write([]byte(`{"total_count":0,"artifacts":[]}`))
		case "/repos/octocat/hello-world/deployments":
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	var reqMap map[string]any
	if err := json.Unmarshal([]byte(requestJSON), &reqMap); err != nil {
		t.Fatalf("unmarshal README request: %v", err)
	}
	cfg, ok := reqMap["config"].(map[string]any)
	if !ok {
		t.Fatalf("README request config missing or not object")
	}
	cfg["api_base_url"] = server.URL
	patched, err := json.Marshal(reqMap)
	if err != nil {
		t.Fatalf("marshal patched README request: %v", err)
	}

	stdout.Reset()
	stderr.Reset()
	getenv := func(key string) string {
		if key == "GITHUB_TOKEN" {
			return "readme-test-token"
		}
		return ""
	}
	if err := run(context.Background(), nil, bytes.NewReader(patched), &stdout, &stderr, getenv); err != nil {
		t.Fatalf("run(README request with stub API) error = %v (stderr: %s)", err, stderr.String())
	}
	var completeResult sdk.Result
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &completeResult); err != nil {
		t.Fatalf("decode complete result: %v\n%s", err, stdout.String())
	}
	if completeResult.State != sdk.ResultComplete {
		t.Fatalf("complete result state = %q, want %q (stderr: %s)", completeResult.State, sdk.ResultComplete, stderr.String())
	}
	if len(completeResult.Facts) == 0 {
		t.Fatal("complete result emitted 0 facts, want > 0")
	}
	if _, err := sdk.NewValidator(collector.Contract()).ValidateResult(completeResult); err != nil {
		t.Fatalf("ValidateResult(README quickstart result) error = %v", err)
	}
}
