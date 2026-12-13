// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"testing"
)

const (
	goldenExampleGHRepoID = "repository:r_58e4261e"
	goldenExampleGLRepoID = "repository:r_c16d023b"
	goldenFallbackRepoID  = "repository:r_00d75b28"
	goldenSourceURIRepoID = "repository:r_49b08cfe"
)

func TestNormalizeRemoteURL(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"https://github.com/Example-Org/Example-Repo.git": "https://github.com/example-org/example-repo",
		"https://github.com/example-org/example-repo/":    "https://github.com/example-org/example-repo",
		"git@github.com:Example-Org/Example-Repo.git":     "https://github.com/example-org/example-repo",
		"ssh://git@gitlab.com/eshu-hq/demo.git":           "https://gitlab.com/eshu-hq/demo",
		"  ":                                              "",
	}
	for input, want := range cases {
		if got := normalizeRemoteURL(input); got != want {
			t.Errorf("normalizeRemoteURL(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestCanonicalRepositoryIDMatchesCoreFormula(t *testing.T) {
	t.Parallel()

	if got := canonicalRepositoryID("https://github.com/Example-Org/Example-Repo.git"); got != goldenExampleGHRepoID {
		t.Errorf("canonicalRepositoryID(github) = %q, want %q", got, goldenExampleGHRepoID)
	}
	if got := canonicalRepositoryID("https://gitlab.com/eshu-hq/demo"); got != goldenExampleGLRepoID {
		t.Errorf("canonicalRepositoryID(gitlab) = %q, want %q", got, goldenExampleGLRepoID)
	}
	if got := canonicalRepositoryID(""); got != "" {
		t.Errorf("canonicalRepositoryID(empty) = %q, want empty", got)
	}
	if got := canonicalRepositoryID("https://github.com"); got != "" {
		t.Errorf("canonicalRepositoryID(bare host) = %q, want empty", got)
	}
	if got := canonicalRepositoryID("not-a-url"); got != "" {
		t.Errorf("canonicalRepositoryID(non-https) = %q, want empty", got)
	}

	// Fallback tiers: HTMLURL absent -> FullName + api.github.com -> SourceURI -> empty.
	ctx := emissionContext{
		target:    ResolvedTarget{Repository: "example-org/fallback-repo"},
		sourceURI: "https://api.github.com/repos/example-org/fallback-repo",
	}
	if got := deploymentRepositoryID(ctx, ProviderGitHubActions, Evidence{}, DeploymentEvidence{}); got != goldenFallbackRepoID {
		t.Errorf("deploymentRepositoryID(fallback target) = %q, want %q", got, goldenFallbackRepoID)
	}
	if got := deploymentProviderRepositoryID(ctx, ProviderGitHubActions, Evidence{}, DeploymentEvidence{}); got != "github.com/example-org/fallback-repo" {
		t.Errorf("deploymentProviderRepositoryID(fallback target) = %q, want github.com/example-org/fallback-repo", got)
	}

	// SourceURI tier when target is org wildcard.
	ctxOrg := emissionContext{
		target:    ResolvedTarget{Repository: "example-org/*"},
		sourceURI: "https://github.com/example-org/uri-repo",
	}
	if got := githubCanonicalURL(ctxOrg, ProviderGitHubActions, RepositoryEvidence{}); got != "https://github.com/example-org/uri-repo" {
		t.Errorf("githubCanonicalURL(sourceURI) = %q", got)
	}
	if got := canonicalRepositoryID(githubCanonicalURL(ctxOrg, ProviderGitHubActions, RepositoryEvidence{})); got != goldenSourceURIRepoID {
		t.Errorf("canonicalRepositoryID(sourceURI) = %q, want %q", got, goldenSourceURIRepoID)
	}
	if got := deploymentProviderRepositoryID(emissionContext{}, ProviderGitHubActions, Evidence{}, DeploymentEvidence{}); got != "" {
		t.Errorf("deploymentProviderRepositoryID(empty) = %q, want empty", got)
	}
}

func TestRepositoryIDAndProviderRepositoryIDPopulatedAcrossKinds(t *testing.T) {
	t.Parallel()

	config := loadSingleTargetConfig(t)
	claim := testClaimForScope(t, config, "ci-cd:github-actions:example-org/example-repo", "gen-repo-id")
	result, err := BuildResult(claim, config, goldenGitHubEvidence(), testAuthorizer{})
	if err != nil {
		t.Fatalf("BuildResult() error = %v", err)
	}

	wantProviderRepoID := "github.com/example-org/example-repo"

	byKind := map[string]map[string]any{}
	for _, fact := range result.Facts {
		byKind[fact.Kind] = fact.Payload
	}
	for _, kind := range []string{KindPipelineDefinition, KindRun, KindDeploymentEvent} {
		payload, ok := byKind[kind]
		if !ok {
			t.Fatalf("missing emitted fact kind %q", kind)
		}
		if got := payload["repository_id"]; got != goldenExampleGHRepoID {
			t.Errorf("%s payload[repository_id] = %v, want %q", kind, got, goldenExampleGHRepoID)
		}
		if got := payload["provider_repository_id"]; got != wantProviderRepoID {
			t.Errorf("%s payload[provider_repository_id] = %v, want %q", kind, got, wantProviderRepoID)
		}
	}
}

func TestGitLabRunPopulatesRepositoryID(t *testing.T) {
	t.Parallel()

	config := loadSingleTargetConfig(t)
	claim := testClaimForScope(t, config, "gitlab-ci://gitlab.com/eshu-hq/demo", "gen-gl-repo-id")
	result, err := BuildResult(claim, config, goldenGitLabEvidence(), testAuthorizer{})
	if err != nil {
		t.Fatalf("BuildResult() error = %v", err)
	}

	for _, fact := range result.Facts {
		if fact.Kind != KindRun {
			continue
		}
		if got := fact.Payload["repository_id"]; got != goldenExampleGLRepoID {
			t.Errorf("gitlab ci.run repository_id = %v, want %q", got, goldenExampleGLRepoID)
		}
		if got := fact.Payload["provider_repository_id"]; got != "gitlab.com/eshu-hq/demo" {
			t.Errorf("gitlab ci.run provider_repository_id = %v, want gitlab.com/eshu-hq/demo", got)
		}
	}
}

// repoIdentityDigest32 must equal the first 32 bits of SHA-1 across padding
// boundaries: inputs of 55 bytes and fewer fit one block, 56+ bytes spill
// into a second block, and long inputs run many blocks. Expected values are
// the RFC 3174 / FIPS 180 published SHA-1 test vectors.
func TestRepoIdentityDigest32MultiBlockVectors(t *testing.T) {
	t.Parallel()

	million := make([]byte, 1_000_000)
	for i := range million {
		million[i] = 'a'
	}
	tests := []struct {
		name  string
		input []byte
		want  uint32
	}{
		{name: "empty", input: nil, want: 0xda39a3ee},
		{name: "abc single block", input: []byte("abc"), want: 0xa9993e36},
		{name: "43 bytes single block", input: []byte("The quick brown fox jumps over the lazy dog"), want: 0x2fd4e1c6},
		{name: "56 bytes two blocks", input: []byte("abcdbcdecdefdefgefghfghighijhijkijkljklmklmnlmnomnopnopq"), want: 0x84983e44},
		{name: "112 bytes two blocks", input: []byte("abcdefghbcdefghicdefghijdefghijkefghijklfghijklmghijklmnhijklmnoijklmnopjklmnopqklmnopqrlmnopqrsmnopqrstnopqrstu"), want: 0xa49b2446},
		{name: "one million bytes", input: million, want: 0x34aa973c},
	}
	for _, tt := range tests {
		if got := repoIdentityDigest32(tt.input); got != tt.want {
			t.Errorf("repoIdentityDigest32(%s, %d bytes) = %08x, want %08x", tt.name, len(tt.input), got, tt.want)
		}
	}
}
