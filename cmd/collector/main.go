// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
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
			_, _ = fmt.Fprintf(stderr, "collector: telemetry bootstrap unavailable: %v\n", err)
			return handler.Handle(ctx, req)
		}
		defer func() { _ = runtime.Shutdown(ctx) }()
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
		if telemetry, collectErr := runtime.CollectTelemetry(tracedCtx); collectErr == nil && telemetry != nil {
			result.Telemetry = telemetry
		}
		return result, nil
	}
}
