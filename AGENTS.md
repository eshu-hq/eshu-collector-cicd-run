# Agent rules for eshu-collector-cicd-run

This repository is a standalone Eshu satellite collector: it fetches a
bounded GitHub Actions or GitLab CI window per claim and emits `ci.*`
facts over the `collector-sdk/v1alpha1` stdio protocol. Keep changes
inside that boundary.

## Hard rules

- Published modules only: never add a `replace` directive to `go.mod`,
  and never import Eshu core or another collector's internals. The
  boundary test (`boundary_test.go`) is the gate; extend its allowlist
  only for published SDK or OpenTelemetry modules, never to weaken the
  core and cross-collector bans.
- Never lower `COVERAGE_FLOOR` in `Makefile` or `.github/workflows/ci.yml`,
  and never weaken redaction, conformance, manifest, or boundary tests
  to make a change pass.
- Every `.go` file carries the MIT SPDX header and stays at or under
  500 lines. Every non-test Go package has a `doc.go`.
- No attribution footers of any kind in commits, comments, or docs.
- Credentials arrive only as environment references or per-claim host
  token objects. Never log, persist, or embed credential values, and
  never place instance IDs, repository names, target URLs, token
  values, or raw provider payloads in metric labels, span attributes,
  or log records.

## How work flows

- Entry point: `cmd/collector` serves one claim from stdin and writes
  one result to stdout; `seed` installs the binary and manifest.
- Claim order: budgets, config, target binding, credential, bounded
  fetch, result composition, budget enforcement, SDK validation.
  Read the handler and the producer seam before changing either.
- Telemetry starts per claim in `cmd/collector` through the SDK otel
  bootstrap and relays as `Result.Telemetry`; the signal names and
  label vocabularies live in `producer/telemetry.go`. Stderr is the
  only log destination; stdout stays pure result JSON.
- `manifest.yaml` is the contract mirror for fact kinds, versions, and
  the telemetry `metricsPrefix`. Update it and the docs in the same
  change as any contract change.

## Verification

- Prove changes with `make ci` (lint, test, race, coverage floor)
  before committing. A change without a passing local run is not done.
- Write the failing test first for behavior changes, and cover error
  and boundary paths, not only the happy path.
- Keep commit subjects and bodies plain and factual.
