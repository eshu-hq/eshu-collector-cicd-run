// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"net/url"
	"strings"

	"github.com/eshu-hq/eshu-sdk/collector/urlredact"
)

// stripSensitiveURL drops URLs that carry credentials or query strings
// before they reach a persisted source_ref or redacted free text. It
// mirrors envelope.go's in-tree guard: hierarchical URLs are dropped when
// url.Parse surfaces User or RawQuery; non-hierarchical (opaque) values
// are dropped when the authority spelling carries userinfo.
//
// The opaque-userinfo predicate is the shared SDK urlredact.CarriesUserinfo,
// so the opaque and authority-shaped credential rules cannot drift from the
// host's.
func stripSensitiveURL(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return ""
	}
	if parsed.User != nil || parsed.RawQuery != "" {
		return ""
	}
	if parsed.Host == "" && urlredact.CarriesUserinfo(value) {
		// Not hierarchical, so User can be nil with the credential in plain
		// sight: an opaque `svc:SECRET@host/x` keeps it in Opaque, which a
		// naive check re-emits verbatim.
		return ""
	}
	return value
}

// redactSensitiveText replaces credential- or query-bearing URLs inside
// free text with [redacted_url]. It mirrors the in-tree guard.
func redactSensitiveText(value string) string {
	fields := strings.Fields(value)
	for i, field := range fields {
		trimmed := strings.Trim(field, ".,;")
		if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
			if stripSensitiveURL(trimmed) == "" {
				fields[i] = strings.Replace(field, trimmed, "[redacted_url]", 1)
			}
		}
	}
	return strings.Join(fields, " ")
}

// sanitizeDeploymentURL strips the query string and fragment from a
// provider-supplied deployment URL before it is persisted.
// environment_url and log_url are set by whatever created the deployment,
// so they can carry a signed URL, an access token, or private path
// metadata. An unparseable value yields an empty string rather than being
// passed through unchecked.
func sanitizeDeploymentURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	if parsed.Host == "" && urlredact.CarriesUserinfo(trimmed) {
		// Not hierarchical, so User can be nil with a credential in plain
		// sight (`svc:SECRET@host/x` keeps it in Opaque, which String()
		// round-trips verbatim). Only an authority-shaped credential drops.
		return ""
	}
	parsed.RawQuery = ""
	parsed.Fragment = ""
	parsed.User = nil
	return parsed.String()
}
