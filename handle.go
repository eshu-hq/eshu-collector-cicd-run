// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/eshu-hq/eshu-collector-cicd-run/producer"
	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// hostAdmittedAuthorizer authorizes every claim the host launches this
// process for. Process mode relies on host grant admission: the extension
// host validates the component manifest against live core-issued grants
// at activation and per emission, and the satellite process only runs
// when the host starts it for an admitted claim. Claim binding (kind,
// instance, scope, generation, fencing) is still enforced per emission
// by the producer, so a claim that is not this producer's never emits.
type hostAdmittedAuthorizer struct{}

// Authorize implements producer.Authorizer: admission already happened
// host-side.
func (hostAdmittedAuthorizer) Authorize(sdk.Claim) error {
	return nil
}

// Handler runs one claim. The zero value is usable: it reads the process
// environment. Set Getenv in tests to inject the activation.
type Handler struct {
	// Getenv resolves the activation environment (the
	// ESHU_COLLECTOR_INSTANCES_JSON operator shape plus the credential
	// env references its targets name); nil falls back to os.Getenv,
	// which is what the binary in cmd/collector injects.
	Getenv func(string) string
	// Log receives one bounded diagnostic line per failed claim; nil
	// discards it. The binary points it at stderr, which the extension
	// host's process runner does not surface (it keeps only a byte
	// count), so the line helps a local run and a test, not an operator
	// in production.
	Log io.Writer
	// HTTPClient overrides the provider and mint transports (nil means
	// bounded default clients). It exists as the fake-server test seam;
	// production leaves it nil.
	HTTPClient *http.Client
	// Meter backs the live eshu_dp_ci_cd_run_* instruments for one
	// claim; nil disables metric recording. The binary wires the
	// BootstrapCollector runtime meter so recordings relay to the host
	// as Result.Telemetry.
	Meter metric.Meter
	// Tracer backs the ci_cd_run.observe and ci_cd_run.fetch spans;
	// nil uses a no-op tracer. The binary wires the BootstrapCollector
	// runtime tracer so spans join the host trace.
	Tracer trace.Tracer
	// Logger receives the bounded per-failure diagnostic as a
	// canonical structured record; nil falls back to the Log JSON
	// line. The binary wires the BootstrapCollector runtime logger,
	// which writes to stderr so stdout stays pure result JSON.
	Logger *slog.Logger
	// MaxRecordsPerClaim caps the number of facts emitted per claim when
	// request.Config does not set one (0 means unlimited).
	MaxRecordsPerClaim int
	// MaxResultBytes caps the serialized result size when request.Config
	// does not set one (0 defaults to producer.DefaultMaxResultBytes).
	MaxResultBytes int64
	// DeadlineMargin reserves time before claim.Deadline for marshaling
	// and writing the SDK result (0 defaults to producer.DefaultDeadlineMargin).
	// It is not reserved when no more than the margin remains.
	DeadlineMargin time.Duration
}

// Handle maps one host request to the SDK result the host validates and
// commits. It loads the activation, binds the claim to its provider
// target, resolves the claim credential (static token, per-claim host
// token, or a fresh in-satellite App mint), fetches the bounded provider
// window under the claim deadline, and composes one generation. It never
// returns facts together with a failure state and echoes the claim
// unchanged so the host's identity check passes. A claim the satellite
// cannot serve terminal-fails with an invalid_config.<reason> class
// naming the wiring fault; a transient fault releases the claim
// retryable. A cancelled claim returns a non-nil error so the command
// writes no result. Errors and log lines never quote input, config
// values, or credentials.
func (h Handler) Handle(ctx context.Context, request sdk.Request) (sdk.Result, error) {
	ctx, span := h.tracer().Start(ctx, producer.SpanObserve)
	defer span.End()
	instruments := producer.NewInstruments(h.Meter)
	claim := request.Claim
	budgets, err := h.resolveBudgets(request.Config)
	if err != nil {
		return h.recordFailure(ctx, span, claim,
			terminalResult(claim, producer.InvalidConfigClass(producer.ReasonActivation))), nil
	}
	config, err := h.loadConfig(claim, request.Config)
	if err != nil {
		return h.recordFailure(ctx, span, claim,
			terminalResult(claim, producer.InvalidConfigClass(producer.ReasonActivation))), nil
	}
	target, err := producer.ResolveClaimTarget(claim, config)
	if err != nil {
		return h.recordFailure(ctx, span, claim, terminalResult(claim, bindFailureClass(err))), nil
	}
	token, err := h.claimToken(ctx, target, request.Config)
	if err != nil {
		// A throttled mint releases retryable like any other
		// transient; a denied mint fails with its distinct terminal.
		return h.recordFailure(ctx, span, claim, resultForFetchError(claim, err)), nil
	}
	window, latencyMS, err := h.fetchWindow(ctx, claim, target, token, budgets.DeadlineMargin, instruments)
	if err != nil {
		return h.recordFailure(ctx, span, claim,
			stampSourceLatency(resultForFetchError(claim, err), latencyMS)), nil
	}
	window.SourceLatencyMS = latencyMS
	result, err := producer.BuildWindowResult(claim, config, window, hostAdmittedAuthorizer{})
	if err != nil {
		return h.recordFailure(ctx, span, claim,
			stampSourceLatency(terminalResult(claim, bindFailureClass(err)), latencyMS)), nil
	}
	result, err = producer.EnforceResultBudgets(result, config.InstanceID, target.Provider, budgets)
	if err != nil {
		if errors.Is(err, producer.ErrResultBudgetExceeded) {
			return h.recordFailure(ctx, span, claim,
				stampSourceLatency(terminalResult(claim, producer.FailureClassResultBudgetExceeded), latencyMS)), nil
		}
		h.recordFailure(ctx, span, claim, sdk.Result{})
		return sdk.Result{}, err
	}
	instruments.RecordResult(ctx, target.Provider, window, result)
	if _, err := sdk.NewValidator(Contract()).ValidateResult(result); err != nil {
		// The producer built a result the pinned SDK rejects: that is a
		// satellite bug, not a claim decision. Fail the command so
		// nothing commits; the detail stays in the error, never in a
		// result the host could persist.
		h.recordFailure(ctx, span, claim, sdk.Result{})
		return sdk.Result{}, errors.New("validate emission result")
	}
	return result, nil
}

func (h Handler) loadConfig(claim sdk.Claim, reqConfig map[string]any) (producer.Config, error) {
	cfg, present, err := producer.LoadConfigFromRequest(claim, reqConfig, h.getenv)
	if err != nil {
		return producer.Config{}, err
	}
	if present {
		return cfg, nil
	}
	return producer.LoadConfig(
		h.getenv(producer.EnvCollectorInstances),
		h.getenv(producer.EnvCollectorInstanceID),
		h.getenv,
	)
}

func (h Handler) resolveBudgets(reqConfig map[string]any) (producer.ClaimBudgets, error) {
	budgets, err := producer.ParseClaimBudgets(reqConfig)
	if err != nil {
		return producer.ClaimBudgets{}, err
	}
	if budgets.MaxRecordsPerClaim == 0 && h.MaxRecordsPerClaim > 0 {
		budgets.MaxRecordsPerClaim = h.MaxRecordsPerClaim
	}
	if budgets.MaxResultBytes == 0 {
		if h.MaxResultBytes > 0 {
			budgets.MaxResultBytes = h.MaxResultBytes
		} else {
			budgets.MaxResultBytes = producer.DefaultMaxResultBytes
		}
	}
	if budgets.DeadlineMargin == 0 {
		if h.DeadlineMargin > 0 {
			budgets.DeadlineMargin = h.DeadlineMargin
		} else {
			budgets.DeadlineMargin = producer.DefaultDeadlineMargin
		}
	}
	return budgets, nil
}

// claimToken resolves the Bearer [REDACTED] spends for one claim: the
// static token for token_env, the per-claim host object for host_minted,
// or a fresh in-satellite mint for direct github_app. A failed mint is a
// distinct terminal (never an empty credential), so a mint fault can
// never serve zero facts as success.
func (h Handler) claimToken(ctx context.Context, target producer.ResolvedTarget, config map[string]any) (string, error) {
	switch producer.NormalizeAuthMode(target.AuthMode) {
	case producer.AuthModeTokenEnv:
		if strings.TrimSpace(target.Token) == "" {
			return "", &producer.TerminalError{Reason: producer.ReasonActivation, Cause: errors.New("static token did not resolve a credential")}
		}
		return target.Token, nil
	case producer.AuthModeHostMinted:
		return producer.ResolveHostToken(config, target.ScopeID)
	case producer.AuthModeGitHubApp:
		return producer.MintClaimToken(ctx, target, h.HTTPClient)
	default:
		return "", &producer.TerminalError{Reason: producer.ReasonActivation, Cause: fmt.Errorf("unsupported auth_mode %q", target.AuthMode)}
	}
}

// fetchWindow fetches one claim's bounded provider window under the claim
// deadline minus the safety margin: the deadline is the fetch bound, so an
// overrun release reads as transient, never as committed truth. When no
// more than the margin remains, the fetch gets the claim deadline itself,
// so reserving the margin never expires a live claim before it starts.
// It measures the actual fetch latency (returned as non-negative whole
// milliseconds for Status.SourceLatencyMS), records the fetch-duration
// histogram, counts completed provider responses, and wraps the fetch
// in the ci_cd_run.fetch span.
func (h Handler) fetchWindow(ctx context.Context, claim sdk.Claim, target producer.ResolvedTarget, token string, margin time.Duration, instruments *producer.Instruments) (producer.Window, int, error) {
	ctx, span := h.tracer().Start(ctx, producer.SpanFetch,
		trace.WithAttributes(attribute.String(producer.LabelProvider, producer.ProviderLabel(target.Provider))))
	defer span.End()
	fetchCtx := ctx
	if !claim.Deadline.IsZero() {
		fetchDeadline := claim.Deadline
		if claim.Deadline.After(time.Now().Add(margin)) {
			fetchDeadline = claim.Deadline.Add(-margin)
		}
		var cancel context.CancelFunc
		fetchCtx, cancel = context.WithDeadline(ctx, fetchDeadline)
		defer cancel()
	}
	client := h.HTTPClient
	if instruments != nil {
		client = producer.InstrumentedClient(client, func(statusCode int) {
			instruments.RecordProviderRequest(fetchCtx, target.Provider, statusCode, target.AuthMode)
		})
	}
	started := time.Now()
	var window producer.Window
	var err error
	switch target.Provider {
	case producer.ProviderGitHubActions:
		window, err = (producer.GitHubClient{HTTPClient: client}).FetchWindow(fetchCtx, target, token)
	case producer.ProviderGitLabCI:
		window, err = (producer.GitLabClient{HTTPClient: client}).FetchWindow(fetchCtx, target, token)
	default:
		err = &producer.TerminalError{Reason: producer.ReasonActivation, Cause: fmt.Errorf("unsupported provider %q", target.Provider)}
	}
	elapsed := time.Since(started)
	instruments.RecordFetchDuration(ctx, target.Provider, elapsed.Seconds())
	if err != nil {
		span.SetStatus(codes.Error, boundedFailureClass(err))
	}
	return window, producer.LatencyMS(elapsed), err
}

// tracer returns the wired tracer, or a no-op tracer when the binary
// did not bootstrap one (library and test callers).
func (h Handler) tracer() trace.Tracer {
	if h.Tracer != nil {
		return h.Tracer
	}
	return noop.NewTracerProvider().Tracer("")
}

// stampSourceLatency stamps the measured fetch latency onto every
// status of a result composed outside the producer builders (the
// handler's own terminal and retryable shapes).
func stampSourceLatency(result sdk.Result, latencyMS int) sdk.Result {
	for i := range result.Statuses {
		if latencyMS > result.Statuses[i].SourceLatencyMS {
			result.Statuses[i].SourceLatencyMS = latencyMS
		}
	}
	return result
}

// terminalResultFor maps a credential-resolution failure onto its
// terminal: classified terminals keep their invalid_config reason, and
// anything unclassified fails closed as activation.
func terminalResultFor(err error, claim sdk.Claim) sdk.Result {
	var terminal *producer.TerminalError
	if errors.As(err, &terminal) {
		return terminalResult(claim, terminal.FailureClass())
	}
	return terminalResult(claim, producer.InvalidConfigClass(producer.ReasonActivation))
}

// resultForFetchError maps a fetch failure onto its result: transient
// faults release the claim retryable with bounded provider guidance, and
// classified terminals fail with their invalid_config reason. A bare
// rate-limit escape (the clients convert every observed throttle to a
// partial commit or a retryable) releases retryable rather than dropping
// the claim.
func resultForFetchError(claim sdk.Claim, err error) sdk.Result {
	var retryable *producer.RetryableError
	if errors.As(err, &retryable) {
		return retryableResult(claim, retryAfterSeconds(retryable.RetryAfter))
	}
	var limited producer.RateLimitError
	if errors.As(err, &limited) {
		return retryableResult(claim, retryAfterSeconds(limited.RetryAfter))
	}
	return terminalResultFor(err, claim)
}

// bindFailureClass maps a claim-binding failure onto its terminal class:
// an unregistered scope is target_scope_mismatch, every other mismatch
// (kind, instance, generation, fencing) is claim_binding.
func bindFailureClass(err error) string {
	if errors.Is(err, producer.ErrScopeNotRegistered) {
		return producer.InvalidConfigClass(producer.ReasonTargetScopeMismatch)
	}
	return producer.InvalidConfigClass(producer.ReasonClaimBinding)
}

// retryAfterSeconds clamps provider retry guidance onto the result's
// backoff: absent guidance keeps the established 30-second default, and
// guidance past five minutes clamps rather than hiding the work item.
func retryAfterSeconds(retryAfter time.Duration) int {
	seconds := int(retryAfter / time.Second)
	if seconds < 1 {
		return 30
	}
	if seconds > 300 {
		return 300
	}
	return seconds
}

// retryableResult releases a claim for bounded retry. It carries no facts.
func retryableResult(claim sdk.Claim, retryAfterSeconds int) sdk.Result {
	return sdk.Result{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		State:           sdk.ResultRetryable,
		Claim:           claim,
		Generation:      sdk.Generation{ID: claim.GenerationID, ObservedAt: time.Now().UTC()},
		Statuses: []sdk.Status{{
			Class:             sdk.StatusFailure,
			FailureClass:      "transient_transport",
			RetryAfterSeconds: retryAfterSeconds,
		}},
	}
}

// terminalResult terminal-fails a claim the satellite cannot serve. It
// carries no facts and echoes the claim and generation the host expects.
func terminalResult(claim sdk.Claim, failureClass string) sdk.Result {
	return sdk.Result{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		State:           sdk.ResultTerminal,
		Claim:           claim,
		Generation:      sdk.Generation{ID: claim.GenerationID, ObservedAt: time.Now().UTC()},
		Statuses: []sdk.Status{{
			Class:        sdk.StatusFailure,
			FailureClass: failureClass,
		}},
	}
}

// handlerErrorClass is the bounded failure class for handler-error
// returns that carry no result (a satellite bug, never a claim
// decision). It is closed-set text, never derived from error strings.
const handlerErrorClass = "handler_error"

// failureClassOf returns the bounded failure class a composed result
// already carries, or handlerErrorClass when no result exists.
func failureClassOf(result sdk.Result) string {
	for _, status := range result.Statuses {
		if status.FailureClass != "" {
			return status.FailureClass
		}
	}
	return handlerErrorClass
}

// boundedFailureClass maps an error onto a closed-set failure class
// without ever quoting its text: classified terminals keep their
// invalid_config reason, transients are transient_transport, and
// anything else is the generic handler error.
func boundedFailureClass(err error) string {
	var retryable *producer.RetryableError
	if errors.As(err, &retryable) {
		return "transient_transport"
	}
	var limited producer.RateLimitError
	if errors.As(err, &limited) {
		return "transient_transport"
	}
	var terminal *producer.TerminalError
	if errors.As(err, &terminal) {
		return terminal.FailureClass()
	}
	return handlerErrorClass
}

// recordFailure marks the observe span failed with the result's
// bounded failure class, writes the bounded diagnostic, and returns
// the result unchanged.
func (h Handler) recordFailure(ctx context.Context, span trace.Span, claim sdk.Claim, result sdk.Result) sdk.Result {
	failureClass := failureClassOf(result)
	span.SetStatus(codes.Error, failureClass)
	h.logFailure(ctx, claim, result.State, failureClass)
	return result
}

// logFailure writes one bounded diagnostic naming only the claim work
// item, the bounded failure class, and the result state. With a
// Logger wired it is a canonical structured record (trace-correlated,
// stderr in the binary); otherwise it is the legacy JSON line on Log.
// Raw error text, scope IDs, instance IDs, repository names, target
// URLs, and credential values never appear: error chains in this
// handler wrap transport errors that quote provider URLs.
func (h Handler) logFailure(ctx context.Context, claim sdk.Claim, resultState sdk.ResultState, failureClass string) {
	if h.Logger != nil {
		h.Logger.WarnContext(ctx, "collector claim failed",
			slog.String("claim", claim.WorkItemID),
			slog.String("failure_class", failureClass),
			slog.String("result", string(resultState)))
		return
	}
	if h.Log == nil {
		return
	}
	line, marshalErr := json.Marshal(map[string]string{
		"claim":         claim.WorkItemID,
		"failure_class": failureClass,
		"result":        string(resultState),
	})
	if marshalErr != nil {
		return
	}
	_, _ = h.Log.Write(append(line, '\n'))
}

func (h Handler) getenv(key string) string {
	if h.Getenv != nil {
		return h.Getenv(key)
	}
	return os.Getenv(key)
}
