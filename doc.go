// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

// Package collector is the standalone CI/CD run collector. It fetches a
// bounded GitHub Actions or GitLab CI window and emits ci.* facts on the
// published SDK modules in go.mod (collector v0.6.1, factschema v0.4.0,
// otel v0.1.0, runtimecontract v0.6.1).
//
// With no arguments (or --sdk-stdio) the cmd/collector binary serves one
// claim: it reads one collector-sdk/v1alpha1 request from stdin and writes
// one result to stdout. The host owns admission, grants, claim identity,
// fact validation, and process supervision; the handler binds the claim to
// its provider target, resolves the claim credential (static, host-minted
// request token, or a fresh in-satellite App mint), fetches the bounded
// provider window under the claim deadline, and composes the producer
// result. With the seed subcommand it writes its own binary and manifest
// into a directory so an init container can install the component without
// a shell.
//
// Grant issuance, claim control, the commit boundary, and durable
// watermark state stay core-owned in eshu-hq/eshu. Claim telemetry is
// emitted in-process: the binary bootstraps it per claim and relays
// metric deltas as Result.Telemetry (see docs/reference/telemetry.md).
package collector
