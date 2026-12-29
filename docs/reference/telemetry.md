# Telemetry

Every claim this collector serves records its own telemetry in-process and hands it to the host with the result. This page is the reference for what it emits, how it joins the host trace, and the rules that keep credentials and other sensitive values out of every signal.

## How it starts: `BootstrapCollector`

The binary serves one claim per process, so telemetry starts per claim too. In `cmd/collector`, the claim handler calls `BootstrapCollector` from `github.com/eshu-hq/eshu-sdk/otel` with service name `eshu-collector-cicd-run`, the producer version, and stderr as the log destination. That one call:

- Extracts the host W3C trace context (see [Trace propagation](#trace-propagation) below) so claim spans join the host trace.
- Creates an in-process meter. The claim's counters and histogram record onto it, and after the claim the binary snapshots them into `Result.Telemetry` for the host to replay cumulatively.
- Creates the tracer behind the claim spans, with optional OTLP span export when the endpoint environment variables are set.
- Creates the canonical structured logger (`telemetrycontract.NewLogger` inside the runtime) writing JSON to stderr.

Telemetry never fails a claim. If the bootstrap itself fails (for example, a malformed OTLP setting), the claim still serves through the plain handler, with a bounded note on stderr and no `Result.Telemetry`. OTLP export problems and shutdown timeouts are likewise non-fatal: shutdown flushes within a bounded timeout (500 ms by default) and the process exits with its result either way.

## Metrics

All metrics carry the manifest prefix `eshu_dp_ci_cd_run_` (see `telemetry.metricsPrefix` in [manifest.yaml](../../manifest.yaml)) and reach the host as counter and histogram deltas inside `Result.Telemetry`. The producer code that owns the names and instruments lives in `producer/telemetry.go` and `producer/instruments.go`.

| Metric | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `eshu_dp_ci_cd_run_fetch_duration_seconds` | histogram (seconds) | `provider` | Wall-clock duration of one claim's bounded provider fetch |
| `eshu_dp_ci_cd_run_provider_requests_total` | counter | `provider`, `status_class` | Completed provider HTTP responses, one per response |
| `eshu_dp_ci_cd_run_facts_emitted_total` | counter | `provider`, `fact_kind` | Facts in the committed result, counted per emitted kind |
| `eshu_dp_ci_cd_run_rate_limited_total` | counter | `provider` | Claims whose window committed a partial prefix after provider throttling |
| `eshu_dp_ci_cd_run_partial_generations_total` | counter | `provider`, `reason` | Partial generations, by degradation reason |

Label values are bounded vocabularies, never operator- or provider-supplied strings:

- `provider` is `github_actions` or `gitlab_ci`; any other provider value clamps to `unknown` so untrusted strings never become label values.
- `status_class` is `success` (2xx), `rate_limited` (429), `auth_error` (direct-App 401/403/404), `auth_denied` (host-token 401), or `error` (everything else). Transport failures with no response are not counted here; the claim-level retryable outcome is their signal.
- `fact_kind` is one of the nine kinds in the [fact kinds reference](facts.md).
- `reason` is `runs_truncated`, `jobs_truncated`, `artifacts_truncated`, or `provider_warning`.

## Spans

| Span | Wraps | Attributes |
| --- | --- | --- |
| `ci_cd_run.observe` | The whole claim, from budget resolution to the composed result | none |
| `ci_cd_run.fetch` | The bounded provider fetch inside the claim | `provider` |

`ci_cd_run.fetch` is a child of `ci_cd_run.observe`, and `ci_cd_run.observe` is a child of the host span when the host propagated one. Span names match the canonical telemetry contract vocabulary.

## Trace propagation

The bootstrap joins the host trace through W3C Trace Context, checked in this order:

1. `req.TraceContext` on the SDK request (`traceparent`, plus `tracestate` when present).
2. The `TRACEPARENT` and `TRACESTATE` process environment variables.

The second path is the live one for the `collector-sdk/v1alpha1` stdio protocol this binary speaks today: that protocol's strict request decoder does not carry a trace-context field, so hosts pass the headers through the process environment. When hosts move to a protocol revision that carries `TraceContext`, the same bootstrap prefers it automatically. With neither source set, the claim starts a fresh trace; tracing stays optional and never blocks a claim.

## `Status.SourceLatencyMS`

Every emitted `Status` records `source_latency_ms`: the measured wall-clock latency of the claim's provider fetch in whole milliseconds, clamped to a non-negative value. The handler times the fetch, the producer stamps that value onto the complete, partial, terminal, and retryable statuses it composes, and budget truncation preserves it. Claims that fail before any fetch (for example, an unloadable activation) carry `0`, which the field omits on the wire. The fetch-duration histogram above records the same measurement in seconds for aggregation.

## Logs

Diagnostics are canonical JSON log records on **stderr**. Stdout carries exactly one JSON `collector.Result` document and nothing else, so logging can never corrupt the wire protocol.

Each record carries the unified keys: `timestamp` (RFC 3339 UTC), `severity_text`, `message`, `service_name` (`eshu-collector-cicd-run`), `service_namespace`, `component`, and `runtime_role`. When a span is active, the record also carries `trace_id` and `span_id` so a log line correlates with the host trace. A failed claim writes one bounded `collector claim failed` record naming only the claim work item, the bounded `failure_class`, and the `result` state (`terminal` or `retryable`). It never carries the scope id or raw error text. Successful claims write no claim record.

## Environment variables

| Variable | Effect |
| --- | --- |
| `TRACEPARENT`, `TRACESTATE` | Host W3C trace context fallback when the request carries none |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | Enables OTLP span export to this endpoint (unset means no export) |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `grpc` (default) or `http/protobuf` for the OTLP exporter |
| `OTEL_EXPORTER_OTLP_INSECURE` | `true` disables TLS for a bare `host:port` OTLP endpoint |

Activation and credential environment variables are separate; see the [configuration reference](configuration.md).

## Redaction guarantees

Telemetry follows the same redaction boundary as fact emission:

- Metric labels and span attributes take values only from the bounded vocabularies above. Instance IDs, repository names, target URLs, token values, and raw API payloads never appear in them.
- Log records name the claim work item and bounded failure classes only. They never quote scope ids, raw error text, request config values, credentials, target URLs, or provider response bodies, and provider error paths drop response bodies for the same reason.
- `Result.Telemetry` contains metric names, units, bounded labels, and numeric deltas only — no free text crosses that seam.

A claim that cannot be served still degrades honestly: telemetry trouble is reported on stderr, and the result on stdout stays a truthful complete, partial, unchanged, retryable, or terminal outcome rather than a silent success.
