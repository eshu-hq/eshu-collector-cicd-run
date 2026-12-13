// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const (
	// maxProviderPerPage is the per_page hard ceiling enforced by GitHub and
	// GitLab REST APIs. Sending values above 100 causes silent truncation.
	maxProviderPerPage = 100
	// maxPaginationPages bounds Link-header pagination loops so a hostile or
	// malformed Link header can never spin unboundedly.
	maxPaginationPages = 20
)

// pageResult is the outcome of one bounded Link-header pagination walk.
type pageResult struct {
	// Items holds at most the requested bound of decoded list entries.
	Items []map[string]any
	// TotalCount is the largest provider-reported total_count seen (wrapped
	// list endpoints only; zero for bare-array endpoints).
	TotalCount int
	// Truncated reports that more entries exist beyond Items: a remaining
	// rel="next" link, an overfull page, the page cap, a deadline, or a
	// refused Link target.
	Truncated bool
	// LinkRejected reports that a rel="next" target failed same-origin
	// validation and pagination stopped early. Callers surface it as a
	// pagination_link_rejected warning rather than stopping silently.
	LinkRejected bool
}

// paginationLinkRejectedReason is the ci.warning reason for a refused
// cross-origin or credential-bearing pagination Link target.
const paginationLinkRejectedReason = "pagination_link_rejected"

// linkRejectedWarning builds the warning for a refused pagination Link on the
// list identified by scope (for example "runs" or "run:1001:jobs"). The
// message never carries the refused URL.
func linkRejectedWarning(scope string) WarningEvidence {
	return WarningEvidence{
		Key:     scope + ":link_rejected",
		Reason:  paginationLinkRejectedReason,
		Message: "provider pagination Link target failed same-origin validation; list truncated at the last trusted page",
	}
}

// clampPerPage bounds a provider per_page parameter to [1, maxProviderPerPage].
func clampPerPage(bound int) int {
	if bound <= 0 {
		return 1
	}
	if bound > maxProviderPerPage {
		return maxProviderPerPage
	}
	return bound
}

// parseNextLink extracts the rel="next" target URL from an RFC 8288 Link
// header. Returns "" when no next link is present.
func parseNextLink(header string) string {
	for _, part := range strings.Split(header, ",") {
		segments := strings.Split(strings.TrimSpace(part), ";")
		if len(segments) < 2 {
			continue
		}
		target := strings.TrimSpace(segments[0])
		if !strings.HasPrefix(target, "<") || !strings.HasSuffix(target, ">") {
			continue
		}
		linkURL := strings.TrimSpace(target[1 : len(target)-1])
		if linkURL == "" {
			continue
		}
		for _, param := range segments[1:] {
			key, val, ok := strings.Cut(strings.TrimSpace(param), "=")
			if !ok {
				continue
			}
			if !strings.EqualFold(strings.TrimSpace(key), "rel") {
				continue
			}
			rel := strings.Trim(strings.TrimSpace(val), `"`)
			for _, token := range strings.Fields(rel) {
				if strings.EqualFold(token, "next") {
					return linkURL
				}
			}
		}
	}
	return ""
}

// validateSameOriginLink ensures a pagination Link target shares the exact
// scheme and host as baseURL and carries no embedded credentials, preventing
// credential leakage or cross-origin redirects.
func validateSameOriginLink(baseURL, nextURL string) (string, error) {
	base, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || base.Host == "" {
		return "", fmt.Errorf("invalid base url for pagination link")
	}
	parsed, err := url.Parse(strings.TrimSpace(nextURL))
	if err != nil {
		return "", fmt.Errorf("invalid pagination next link: %w", err)
	}
	resolved := base.ResolveReference(parsed)
	if resolved.User != nil {
		return "", fmt.Errorf("pagination link must not carry credentials")
	}
	if !strings.EqualFold(resolved.Scheme, base.Scheme) || !strings.EqualFold(resolved.Host, base.Host) {
		return "", fmt.Errorf("pagination link origin differs from api_base_url")
	}
	return resolved.String(), nil
}

// nextPageURL returns the validated next-page URL from an HTTP response's
// Link header, stopping on cycles or missing links.
func nextPageURL(baseURL string, headers http.Header, visited map[string]bool) (string, error) {
	raw := parseNextLink(headers.Get("Link"))
	if raw == "" {
		return "", nil
	}
	validated, err := validateSameOriginLink(baseURL, raw)
	if err != nil {
		return "", err
	}
	if visited[validated] {
		return "", nil
	}
	visited[validated] = true
	return validated, nil
}
