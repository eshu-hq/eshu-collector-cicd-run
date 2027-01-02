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

## Shared Dependencies & Anti-Duplication (eshu-sdk & eshu-parser)

- **Current shared modules in `go.mod`:** `github.com/eshu-hq/eshu-sdk/collector`, `github.com/eshu-hq/eshu-sdk/factschema`, `github.com/eshu-hq/eshu-sdk/otel`, `github.com/eshu-hq/eshu-sdk/runtimecontract`.
- **Pull as needed — never add unused deps, never reinvent:** only add a module to `go.mod` when this repository actually needs that capability, and consume the canonical module instead of writing local substitutes:
  - OpenTelemetry, Prometheus, W3C trace propagation, canonical stderr JSON logs (sanitized OTEL SDK errors): `github.com/eshu-hq/eshu-sdk/otel` (`BootstrapService`, `BootstrapCollector`)
  - Collector stdio protocol, `command`, `entrypoints`, `cli` (`collector/v0.7.0+`), `result`, paging, streaming, scope cursors, SSRF HTTP transport, URL/value redaction (`collector/redact`, `collector/urlredact`), conformance: `github.com/eshu-hq/eshu-sdk/collector` (and `eshu-sdk/collectorpack` for declarative HTTP packs)
  - Typed fact payloads, JSON Schemas, `StableID`, `docfacts`, fixtures: `github.com/eshu-hq/eshu-sdk/factschema`
  - Shared runtime/auth, truth, scope, query contracts, telemetry constants, `exactdeadcode` (and `redact` starting in `runtimecontract/v0.7.0+`): `github.com/eshu-hq/eshu-sdk/runtimecontract`
  - `{data, truth, error}` wire envelopes, `httpwire.EnvelopeMIME`, `resultshape`, `codegraph` DTOs: `github.com/eshu-hq/eshu-sdk/wirecontract` (never deprecated `eshu-sdk/apicontract`)
  - Pure-Go analysis engines (`cfg`, `taint`, `summary`, `valueflow`), fingerprints, TOML/manifest/Terraform classifiers & provider schemas: `github.com/eshu-hq/eshu-sdk/parsercontract`, `github.com/eshu-hq/eshu-sdk/terraformschema`
  - Full tree-sitter/HCL/IaC/Dockerfile/lockfile/SCIP parsing (requires CGO): `github.com/eshu-hq/eshu-parser`
  - Rule packs, extension registry index, alpha reducer plugins, `workflow.v1` protocol: `eshu-sdk/rulepack`, `eshu-sdk/registry`, `eshu-sdk/reducer`, `eshu-sdk/workflowv1`
- **Repo boundaries & enforcement:** Pure-Go (`CGO_ENABLED=0`) boundary: never import CGO `github.com/eshu-hq/eshu-parser`, `github.com/tree-sitter/*`, or `go-sitter-forest` directly; use pure-Go `eshu-sdk/parsercontract` / `eshu-sdk/terraformschema` when parser contracts or provider schemas are needed. Pulling any unlisted `eshu-sdk/*` module also requires updating this repo's existing import allowlist test where present; `github.com/eshu-hq/eshu-mcp/localmcp` is outside standalone collector/service boundaries. Enforced mechanically by `shared_deps_boundary_test.go` (non-test Go files only; stdlib AST check banning deprecated `eshu-sdk/apicontract`, direct `go.opentelemetry.io/otel/exporters/*` or `sdk{metric,trace}.New*Provider` setup outside `eshu-sdk/otel`, direct `tree-sitter` / `go-sitter-forest` imports, and CGO `github.com/eshu-hq/eshu-parser` imports).
