// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"encoding/json"
	"sort"

	"github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/factschema/identity"
)

// volatileTimestampKeys lists payload keys whose values churn across polls
// without representing meaningful CI/CD state drift. Fact.ObservedAt and
// Fact.SourceRef.GenerationID are also excluded from the digest.
var volatileTimestampKeys = map[string]bool{
	"observed_at":  true,
	"collected_at": true,
	"fetched_at":   true,
	"updated_at":   true,
}

// FreshnessHint computes a deterministic SHA-256 content digest across all
// emitted CI/CD facts, excluding volatile timestamps and generation IDs, so
// identical CI/CD state produces the identical Generation.FreshnessHint across
// polls regardless of wall-clock time or emission order. Returns "" for an
// empty fact slice.
func FreshnessHint(facts []collector.Fact) string {
	if len(facts) == 0 {
		return ""
	}
	encoded := make([]string, 0, len(facts))
	for _, fact := range facts {
		entry := map[string]any{
			"kind":           fact.Kind,
			"schema_version": fact.SchemaVersion,
			"stable_key":     fact.StableKey,
			"payload":        stripVolatileTimestamps(fact.Payload),
		}
		raw, err := json.Marshal(entry)
		if err != nil {
			return ""
		}
		encoded = append(encoded, string(raw))
	}
	sort.Strings(encoded)
	return identity.StableID("ci_cd_run.collection.freshness", map[string]any{"facts": encoded})
}

func stripVolatileTimestamps(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		cleaned := make(map[string]any, len(typed))
		for k, v := range typed {
			if volatileTimestampKeys[k] {
				continue
			}
			cleaned[k] = stripVolatileTimestamps(v)
		}
		return cleaned
	case []map[string]any:
		cleaned := make([]any, len(typed))
		for i, item := range typed {
			cleaned[i] = stripVolatileTimestamps(item)
		}
		return cleaned
	case []any:
		cleaned := make([]any, len(typed))
		for i, item := range typed {
			cleaned[i] = stripVolatileTimestamps(item)
		}
		return cleaned
	default:
		return typed
	}
}
