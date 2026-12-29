// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"

	collector "github.com/eshu-hq/eshu-collector-cicd-run"
	"github.com/eshu-hq/eshu-collector-cicd-run/producer"
	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/command"
	sdkotel "github.com/eshu-hq/eshu-sdk/otel"
)

const (
	// maxRequestBytes caps the stdin request document. The host sends one
	// claim plus the per-claim request config (the host-minted token
	// object for host_minted targets); the provider observation itself is
	// fetched in-satellite and never crosses stdin. Keep this in step
	// with the host's process.stdout_limit_bytes.
	maxRequestBytes = 64 << 20
	// maxResultBytes caps the encoded result including its newline. A
	// windowed run observation can fill it: keep this in step with the
	// host's config.limits.maxResultBytes. The handler fails terminal
	// rather than let the host drop an oversized result.
	maxResultBytes = 64 << 20
	// serviceName names this binary in telemetry resource attributes
	// and canonical log records.
	serviceName = "eshu-collector-cicd-run"
)

// telemetryHook, when set, observes each claim's telemetry runtime
// before the claim serves. Production leaves it nil; tests use it to
// register a span recorder on the runtime tracer provider.
var telemetryHook func(*sdkotel.CollectorRuntime)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.Getenv); err != nil {
		fmt.Fprintf(os.Stderr, "collector: %v\n", err)
		os.Exit(1)
	}
}

// run dispatches on the first argument: "seed" installs the binary and
// manifest, anything else serves one claim.
func run(
	ctx context.Context,
	args []string,
	stdin io.Reader,
	stdout io.Writer,
	stderr io.Writer,
	getenv func(string) string,
) error {
	if len(args) > 0 && args[0] == "seed" {
		return runSeed(args[1:], stdout, getenv)
	}
	return runClaim(ctx, args, stdin, stdout, stderr, getenv)
}

func runClaim(
	ctx context.Context,
	args []string,
	stdin io.Reader,
	stdout io.Writer,
	stderr io.Writer,
	getenv func(string) string,
) error {
	return runClaimWithClient(ctx, args, stdin, stdout, stderr, getenv, nil)
}

func runClaimWithClient(
	ctx context.Context,
	args []string,
	stdin io.Reader,
	stdout io.Writer,
	stderr io.Writer,
	getenv func(string) string,
	httpClient *http.Client,
) error {
	flags := flag.NewFlagSet("collector", flag.ContinueOnError)
	flags.SetOutput(stderr)
	// --sdk-stdio is the documented process-adapter argument. Serving one
	// claim from stdin is the only claim mode, so the flag only has to parse.
	flags.Bool("sdk-stdio", true, "read one collector SDK host request from stdin")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	return command.Run(ctx, stdin, stdout, claimHandler(stderr, getenv, httpClient), command.Options{
		SupportedProtocols: []string{sdk.ProtocolVersionV1Alpha1},
		MaxRequestBytes:    maxRequestBytes,
		MaxResultBytes:     maxResultBytes,
	})
}

// claimHandler serves one claim with live telemetry: it bootstraps the
// canonical collector runtime from the request (joining the host W3C
// traceparent from req.TraceContext or the TRACEPARENT/TRACESTATE
// environment fallback), wires the runtime meter, tracer, and stderr
// logger into the handler, then relays the recorded metric deltas to
// the host as Result.Telemetry. A bootstrap failure degrades to the
// plain handler with a stderr note: telemetry config faults never
// fail a claim, and stdout carries only the result JSON either way.
func claimHandler(stderr io.Writer, getenv func(string) string, httpClient *http.Client) command.Handler {
	return func(ctx context.Context, req sdk.Request) (sdk.Result, error) {
		handler := collector.Handler{Getenv: getenv, Log: stderr, HTTPClient: httpClient}
		tracedCtx, runtime, err := sdkotel.BootstrapCollector(ctx, sdkotel.CollectorConfig{
			ServiceName:    serviceName,
			ServiceVersion: producer.ProducerVersion,
			LogWriter:      stderr,
		}, req)
		if err != nil {
			writeBootstrapDegradeNote(stderr)
			return handler.Handle(ctx, req)
		}
		defer func() { _ = runtime.Shutdown(context.WithoutCancel(tracedCtx)) }()
		if telemetryHook != nil {
			telemetryHook(runtime)
		}
		handler.Meter = runtime.Meter("")
		handler.Tracer = runtime.Tracer("")
		handler.Logger = runtime.Logger
		result, err := handler.Handle(tracedCtx, req)
		if err != nil {
			return result, err
		}
		telemetry, collectErr := runtime.CollectTelemetry(context.WithoutCancel(tracedCtx))
		if collectErr != nil {
			warnTelemetry(runtime, tracedCtx, "collector telemetry collection failed", "telemetry_collect_failed")
		} else if telemetry != nil {
			result.Telemetry = telemetry
			capBytes := effectiveMaxResultBytes(req)
			if raw, marshalErr := json.Marshal(result); marshalErr != nil || int64(len(raw)+1) > capBytes {
				// Facts win over telemetry: drop the relay so the
				// encoded result stays within the byte budget the
				// host enforces on stdout.
				result.Telemetry = nil
				warnTelemetry(runtime, tracedCtx, "collector telemetry dropped over result budget", "telemetry_result_budget_exceeded")
			}
		}
		return result, nil
	}
}

// effectiveMaxResultBytes returns the byte cap the encoded result
// (plus its trailing newline) must satisfy: the per-claim budget when
// the request config sets a positive one, never above the process
// ceiling the command runner enforces.
func effectiveMaxResultBytes(req sdk.Request) int64 {
	capBytes := int64(maxResultBytes)
	if budgets, err := producer.ParseClaimBudgets(req.Config); err == nil &&
		budgets.MaxResultBytes > 0 && budgets.MaxResultBytes < capBytes {
		capBytes = budgets.MaxResultBytes
	}
	return capBytes
}

// warnTelemetry logs one bounded telemetry warning through the
// runtime logger (stderr). Only the static message and a closed-set
// failure class cross this seam; raw errors can quote endpoint and
// transport detail and never appear.
func warnTelemetry(runtime *sdkotel.CollectorRuntime, tracedCtx context.Context, message, failureClass string) {
	if runtime == nil || runtime.Logger == nil {
		return
	}
	runtime.Logger.WarnContext(context.WithoutCancel(tracedCtx), message,
		slog.String("failure_class", failureClass))
}

// writeBootstrapDegradeNote writes the static bounded degrade note as
// one canonical JSON record on stderr. The bootstrap error itself is
// never interpolated: OTLP configuration errors quote the raw
// OTEL_EXPORTER_OTLP_ENDPOINT value, which can carry credentials.
func writeBootstrapDegradeNote(stderr io.Writer) {
	line, err := json.Marshal(map[string]string{
		"failure_class": "telemetry_bootstrap_unavailable",
		"message":       "collector: telemetry bootstrap unavailable",
		"service_name":  serviceName,
		"severity_text": "WARN",
	})
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(stderr, "%s\n", line)
}
