// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

// Package producer implements CI/CD run fetching and fact emission for
// eshu-collector-cicd-run: the targetJSON operator shape, provider-scope
// routing, the ci-cd-run-claim- namespace, the nine emitted ci.* kinds at
// schema 1.0.0, deterministic stable keys, canonical repository IDs,
// URL/text sanitizers, the bounded provider fetch (GitHub Actions plus
// GitLab CI windows, caps, and outcome signals), and the claim-outcome
// table (complete / partial+warning / unchanged / retryable / terminal /
// cancelled). SDK pins live in go.mod, with no replace directives.
//
// Core-owned concerns stay in Eshu core:
//
//   - Grant issuance, storage, and revocation. Process mode relies on host
//     grant admission (see the root handler); library callers must supply
//     an Authorizer, and a nil or DenyAll authorizer denies every emission.
//   - Claim control (lease, heartbeat, supervision) and the commit
//     boundary (admission, projection, persistence, fencing). The producer
//     receives a bounded claim and returns a result.
//   - Durable watermark state and cross-cycle gap detection. This package
//     keeps no watermark.
//
// Telemetry names are locked in telemetry.go; the binary records them
// live per claim through instruments.go and relays the deltas to the
// host as Result.Telemetry.
package producer
