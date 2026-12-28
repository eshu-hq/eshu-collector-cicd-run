// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestREADMEQuickstartRequestDecodesAndRuns(t *testing.T) {
	t.Parallel()

	requestJSON := extractREADMERequestJSON(t)

	// Run the verbatim, unpatched README request.json with GITHUB_TOKEN set,
	// intercepting https://api.github.com at the transport layer so no field
	// of request.json is modified.
	var sawGitHubAPIHost bool
	stubClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Scheme != "https" || r.URL.Host != "api.github.com" {
				t.Errorf("unexpected outbound URL %q, want https://api.github.com/...", r.URL.String())
			}
			sawGitHubAPIHost = true
			var body string
			switch r.URL.Path {
			case "/repos/octocat/hello-world/actions/runs":
				body = `{"total_count":1,"workflow_runs":[{` +
					`"id":123456,"workflow_id":42,"name":"CI","run_attempt":1,"run_number":42,` +
					`"event":"push","status":"completed","conclusion":"success",` +
					`"head_branch":"main","head_sha":"0123456789abcdef0123456789abcdef01234567",` +
					`"run_started_at":"2026-10-27T00:00:00Z","updated_at":"2026-10-27T00:05:00Z",` +
					`"html_url":"https://github.com/octocat/hello-world/actions/runs/123456",` +
					`"path":".github/workflows/ci.yml",` +
					`"repository":{"full_name":"octocat/hello-world","html_url":"https://github.com/octocat/hello-world"},` +
					`"actor":{"login":"octocat"}}]}`
			case "/repos/octocat/hello-world/actions/runs/123456/jobs":
				body = `{"total_count":1,"jobs":[{` +
					`"id":2001,"name":"build","status":"completed","conclusion":"success",` +
					`"started_at":"2026-10-27T00:01:00Z","completed_at":"2026-10-27T00:04:00Z",` +
					`"labels":["ubuntu-latest"],"steps":[]}]}`
			case "/repos/octocat/hello-world/actions/runs/123456/artifacts":
				body = `{"total_count":0,"artifacts":[]}`
			case "/repos/octocat/hello-world/deployments":
				body = `[]`
			default:
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"message":"not found"}`)),
					Request:    r,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    r,
			}, nil
		}),
	}

	var stdout, stderr bytes.Buffer
	getenv := func(key string) string {
		if key == "GITHUB_TOKEN" {
			return "readme-test-token"
		}
		return ""
	}
	if err := runClaimWithClient(context.Background(), nil, strings.NewReader(requestJSON), &stdout, &stderr, getenv, stubClient); err != nil {
		t.Fatalf("runClaimWithClient(README request.json verbatim) error = %v (stderr: %s)", err, stderr.String())
	}
	var verbatimResult sdk.Result
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &verbatimResult); err != nil {
		t.Fatalf("decode verbatim result: %v\n%s", err, stdout.String())
	}
	if verbatimResult.Claim.GenerationID != "gen-example" {
		t.Errorf("verbatim result generation_id = %q, want gen-example", verbatimResult.Claim.GenerationID)
	}
	if !sawGitHubAPIHost {
		t.Fatal("verbatim README request never reached https://api.github.com")
	}
	if verbatimResult.State != sdk.ResultComplete {
		t.Fatalf("verbatim result state = %q, want %q (stderr: %s)", verbatimResult.State, sdk.ResultComplete, stderr.String())
	}
	if len(verbatimResult.Facts) == 0 {
		t.Fatal("verbatim result emitted 0 facts, want > 0")
	}
	if _, err := sdk.NewValidator(collector.Contract()).ValidateResult(verbatimResult); err != nil {
		t.Fatalf("ValidateResult(README quickstart verbatim result) error = %v", err)
	}
}
