// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"net/url"
	"strings"
)

// normalizeRemoteURL normalizes SSH and HTTPS git remotes into canonical
// lowercase HTTPS ("https://<host>/<path>") without trailing slashes or
// ".git", matching repositoryidentity.NormalizeRemoteURL in Eshu core.
func normalizeRemoteURL(remoteURL string) string {
	candidate := strings.TrimSpace(remoteURL)
	if candidate == "" {
		return ""
	}
	host := ""
	path := ""
	switch {
	case strings.HasPrefix(candidate, "git@") && strings.Contains(candidate, ":"):
		remainder := strings.TrimPrefix(candidate, "git@")
		parts := strings.SplitN(remainder, ":", 2)
		if len(parts) == 2 {
			host = parts[0]
			path = parts[1]
		}
	case strings.HasPrefix(candidate, "ssh://"), strings.Contains(candidate, "://"):
		parsed, err := url.Parse(candidate)
		if err == nil {
			host = parsed.Hostname()
			path = parsed.Path
		}
	}
	if host == "" || path == "" {
		return strings.TrimRight(candidate, "/")
	}
	cleanPath := strings.Trim(path, "/")
	cleanPath = strings.TrimSuffix(cleanPath, ".git")
	cleanPath = strings.ToLower(strings.Join(strings.FieldsFunc(cleanPath, func(r rune) bool {
		return r == '/'
	}), "/"))
	if cleanPath == "" {
		return ""
	}
	return fmt.Sprintf("https://%s/%s", strings.ToLower(host), cleanPath)
}

// canonicalRepositoryID derives the canonical repository identifier
// ("repository:r_<8-hex>") from a repository remote URL, matching
// repositoryidentity.CanonicalRepositoryID in Eshu core so CI/CD facts join
// the git collector backbone identically. Returns "" when remoteURL cannot
// yield a valid host/path remote key.
func canonicalRepositoryID(remoteURL string) string {
	normalized := normalizeRemoteURL(remoteURL)
	lowered := strings.ToLower(normalized)
	if !strings.HasPrefix(lowered, "https://") {
		return ""
	}
	key := strings.TrimPrefix(lowered, "https://")
	host, pathPart, hasSlash := strings.Cut(key, "/")
	if !hasSlash || host == "" || pathPart == "" || strings.ContainsAny(host, "%@ ") {
		return ""
	}
	return fmt.Sprintf("repository:r_%08x", repoIdentityDigest32([]byte(normalized)))
}

// repoIdentityDigest32 computes the first 32 bits of the RFC 3174 SHA-1 digest
// used as a non-cryptographic repository identity fingerprint matching
// repositoryidentity.CanonicalRepositoryID in Eshu core.
func repoIdentityDigest32(data []byte) uint32 {
	h0 := uint32(0x67452301)
	h1 := uint32(0xefcdab89)
	h2 := uint32(0x98badcfe)
	h3 := uint32(0x10325476)
	h4 := uint32(0xc3d2e1f0)

	bitLen := uint64(len(data)) * 8
	padded := make([]byte, len(data), ((len(data)+9+63)/64)*64)
	copy(padded, data)
	padded = append(padded, 0x80)
	for len(padded)%64 != 56 {
		padded = append(padded, 0)
	}
	var lenBuf [8]byte
	binary.BigEndian.PutUint64(lenBuf[:], bitLen)
	padded = append(padded, lenBuf[:]...)

	var w [80]uint32
	for offset := 0; offset < len(padded); offset += 64 {
		for i := 0; i < 16; i++ {
			w[i] = binary.BigEndian.Uint32(padded[offset+i*4:])
		}
		for i := 16; i < 80; i++ {
			w[i] = bits.RotateLeft32(w[i-3]^w[i-8]^w[i-14]^w[i-16], 1)
		}
		a, b, c, d, e := h0, h1, h2, h3, h4
		for i := 0; i < 80; i++ {
			var f, k uint32
			switch {
			case i < 20:
				f = (b & c) | ((^b) & d)
				k = 0x5a827999
			case i < 40:
				f = b ^ c ^ d
				k = 0x6ed9eba1
			case i < 60:
				f = (b & c) | (b & d) | (c & d)
				k = 0x8f1bbcdc
			default:
				f = b ^ c ^ d
				k = 0xca62c1d6
			}
			temp := bits.RotateLeft32(a, 5) + f + e + k + w[i]
			e, d, c, b, a = d, c, bits.RotateLeft32(b, 30), a, temp
		}
		h0 += a
		h1 += b
		h2 += c
		h3 += d
		h4 += e
	}
	return h0
}

func githubCanonicalURL(ctx emissionContext, provider Provider, repo RepositoryEvidence) string {
	if trimmed := strings.TrimSpace(repo.HTMLURL); trimmed != "" {
		if parsed, err := url.Parse(trimmed); err == nil && parsed.Host != "" && parsed.Scheme != "" {
			return trimmed
		}
	}
	fullName := strings.Trim(strings.TrimSpace(repo.FullName), "/")
	if fullName == "" {
		fullName = strings.Trim(strings.TrimSpace(ctx.target.Repository), "/")
	}
	if fullName != "" && !strings.HasSuffix(fullName, "/*") {
		host := canonicalProviderHost(provider, repositoryHost(ctx, provider, Evidence{Repository: repo}))
		return "https://" + host + "/" + fullName
	}
	if trimmed := strings.TrimSpace(ctx.sourceURI); trimmed != "" {
		if parsed, err := url.Parse(trimmed); err == nil && parsed.Host != "" && parsed.Scheme != "" && strings.Trim(parsed.Path, "/") != "" {
			return trimmed
		}
	}
	return ""
}

// repositoryCanonicalURL returns the canonical repository HTTPS URL for a run
// or workflow definition without ever hashing a per-run URL.
func repositoryCanonicalURL(ctx emissionContext, provider Provider, evidence Evidence) string {
	if provider == ProviderGitLabCI {
		return gitLabProjectURL(ctx.claim.Scope.ID, evidence.Repository.WebURL)
	}
	return githubCanonicalURL(ctx, provider, evidence.Repository)
}

// repositoryID returns the canonical repository_id for run and pipeline
// definition facts.
func repositoryID(ctx emissionContext, provider Provider, evidence Evidence) string {
	return canonicalRepositoryID(repositoryCanonicalURL(ctx, provider, evidence))
}

func selectDeploymentRepo(evidence Evidence, deployment DeploymentEvidence) RepositoryEvidence {
	if strings.TrimSpace(deployment.Repository.HTMLURL) != "" || strings.TrimSpace(deployment.Repository.FullName) != "" {
		return deployment.Repository
	}
	return evidence.Repository
}

// deploymentRepositoryID returns the canonical repository_id for a deployment
// event.
func deploymentRepositoryID(ctx emissionContext, provider Provider, evidence Evidence, deployment DeploymentEvidence) string {
	return canonicalRepositoryID(githubCanonicalURL(ctx, provider, selectDeploymentRepo(evidence, deployment)))
}

// deploymentProviderRepositoryID returns the provider-level repository locator
// (e.g. "github.com/owner/repo") for a deployment event.
func deploymentProviderRepositoryID(ctx emissionContext, provider Provider, evidence Evidence, deployment DeploymentEvidence) string {
	repo := selectDeploymentRepo(evidence, deployment)
	if id := providerRepositoryID(ctx, provider, Evidence{Repository: repo}); id != "" {
		return id
	}
	canonicalURL := githubCanonicalURL(ctx, provider, repo)
	if canonicalURL == "" {
		return ""
	}
	hostPath, err := parseURLHostPath(canonicalURL)
	if err != nil {
		return ""
	}
	return strings.TrimRight(hostPath, "/")
}
