// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// GitHubClient fetches bounded GitHub Actions metadata through GitHub's
// REST API (runs plus paginated jobs and artifacts per run, deployments plus
// paginated statuses, and optional org-wide repository discovery).
type GitHubClient struct {
	// HTTPClient overrides the fetch transport (nil means a bounded
	// 30-second client). It exists as the fake-server test seam.
	HTTPClient *http.Client
}

// FetchWindow returns the target repository's (or organization's) most recent
// runs (bounded by MaxRuns) with paginated jobs, artifacts, and deployments.
// Deployments are fetched even when zero new runs exist.
func (c GitHubClient) FetchWindow(ctx context.Context, target ResolvedTarget, token string) (Window, error) {
	if err := ctx.Err(); err != nil {
		return Window{}, &RetryableError{Cause: err}
	}
	if strings.TrimSpace(token) == "" {
		return Window{}, &TerminalError{Reason: ReasonActivation, Cause: errors.New("github fetch requires a claim credential")}
	}
	if org := targetOrganization(target); org != "" {
		return c.fetchOrgWindow(ctx, target, org, token)
	}
	if len(target.Allowed) > 0 && !repoAllowed(target.Repository, target.Allowed) {
		return Window{}, &TerminalError{
			Reason: ReasonTargetScopeMismatch,
			Cause:  errors.New("target repository is not permitted by allowed_repositories"),
		}
	}
	return c.fetchRepoWindow(ctx, target, token)
}

func (c GitHubClient) fetchRepoWindow(ctx context.Context, target ResolvedTarget, token string) (Window, error) {
	runs, totalCount, hasMoreRuns, err := c.fetchRunPage(ctx, target, token)
	if err != nil {
		return Window{}, classifyFirstError(err)
	}
	maxRuns := effectiveBound(target.MaxRuns, 10)
	window := Window{
		Provider:  ProviderGitHubActions,
		Truncated: hasMoreRuns || runsPageTruncated(totalCount, len(runs), maxRuns),
	}
	for _, run := range runs {
		if ctx.Err() != nil {
			if len(window.Evidences) == 0 {
				return Window{}, &RetryableError{Cause: ctx.Err()}
			}
			window.Truncated = true
			window.Evidences[0].Warnings = append(window.Evidences[0].Warnings, WarningEvidence{
				Key:     "claim:deadline_margin",
				Reason:  "deadline_margin_reached",
				Message: "claim deadline margin reached mid-window; partial runs committed",
			})
			break
		}
		evidence, halt, err := c.fetchOne(ctx, target, token, run)
		if err != nil {
			if ctx.Err() != nil && len(window.Evidences) > 0 {
				window.Truncated = true
				window.Evidences[0].Warnings = append(window.Evidences[0].Warnings, WarningEvidence{
					Key:     "claim:deadline_margin",
					Reason:  "deadline_margin_reached",
					Message: "claim deadline margin reached mid-window; partial runs committed",
				})
				break
			}
			return Window{}, err
		}
		if halt != nil {
			window.RateLimited = true
			if strings.TrimSpace(evidence.RunID) == "" {
				return Window{}, &RetryableError{
					Cause:      errors.New("provider rate limited before any run committed"),
					RetryAfter: halt.retryAfter,
				}
			}
			window.Evidences = append(window.Evidences, evidence)
			break
		}
		window.Evidences = append(window.Evidences, evidence)
	}
	correlateGitHubRunTriggers(window.Evidences)
	if !window.RateLimited && ctx.Err() == nil {
		if err := c.fetchDeploymentsInto(ctx, target, token, &window); err != nil {
			var limited RateLimitError
			if errors.As(err, &limited) {
				window.RateLimited = true
			} else {
				return Window{}, err
			}
		}
	}
	return window, nil
}

// classifyFirstError maps a runs-list failure before anything committed: a
// first-request throttle is retryable with the provider's guidance, an HTTP
// refusal terminal-fails, anything else stays retryable.
func classifyFirstError(err error) error {
	var limited RateLimitError
	if errors.As(err, &limited) {
		return &RetryableError{Cause: err, RetryAfter: limited.RetryAfter}
	}
	return classifyHTTPError(err)
}

// fetchHalt stops a window with a partial commit: the fetched prefix
// still composes (partial + rate_limited warning) when it holds at
// least one run, and releases retryable otherwise.
type fetchHalt struct {
	retryAfter time.Duration
}

// fetchOne fetches one run's paginated jobs and artifacts and normalizes the
// run to Evidence. A throttled sub-page returns a halt with the run
// committed partial; any other failure aborts the fetch.
func (c GitHubClient) fetchOne(ctx context.Context, target ResolvedTarget, token string, run map[string]any) (Evidence, *fetchHalt, error) {
	evidence, err := normalizeGitHubRun(run)
	if err != nil {
		return Evidence{}, nil, &RetryableError{Cause: err}
	}
	jobs, jobsPartial, err := c.fetchJobs(ctx, target, token, evidence.RunID)
	if err != nil {
		var limited RateLimitError
		if errors.As(err, &limited) {
			evidence.JobsPartial = true
			return evidence, &fetchHalt{retryAfter: limited.RetryAfter}, nil
		}
		return Evidence{}, nil, classifyHTTPError(err)
	}
	artifacts, artifactsPartial, err := c.fetchArtifacts(ctx, target, token, evidence.RunID)
	if err != nil {
		var limited RateLimitError
		if errors.As(err, &limited) {
			normalizeGitHubJobs(&evidence, jobs, jobsPartial)
			evidence.ArtifactsPartial = true
			return evidence, &fetchHalt{retryAfter: limited.RetryAfter}, nil
		}
		return Evidence{}, nil, classifyHTTPError(err)
	}
	normalizeGitHubJobs(&evidence, jobs, jobsPartial)
	normalizeGitHubArtifacts(&evidence, run, artifacts, artifactsPartial)
	return evidence, nil, nil
}

// runsPageTruncated reports whether more workflow runs exist beyond the
// fetched window. The provider's exact total_count wins when present,
// otherwise a full page implies more.
func runsPageTruncated(totalCount, fetchedLen, maxRuns int) bool {
	if totalCount > 0 {
		return totalCount > fetchedLen
	}
	return fetchedLen >= maxRuns && maxRuns > 0
}

// effectiveBound resolves a fetch window bound: a non-positive configured
// bound selects the caller default; positive values pass through.
func effectiveBound(raw, def int) int {
	if raw <= 0 {
		return def
	}
	return raw
}

func (c GitHubClient) fetchRunPage(ctx context.Context, target ResolvedTarget, token string) ([]map[string]any, int, bool, error) {
	maxRuns := effectiveBound(target.MaxRuns, 10)
	endpoint, err := joinURL("api_base_url", target.APIBaseURL,
		"/repos/"+target.Repository+"/actions/runs",
		map[string]string{"per_page": strconv.Itoa(clampPerPage(maxRuns))})
	if err != nil {
		return nil, 0, false, &TerminalError{Reason: ReasonActivation, Cause: err}
	}
	return c.fetchPaginatedWrapped(ctx, target.APIBaseURL, token, endpoint, "workflow_runs", maxRuns, "fetch github actions workflow runs")
}

func (c GitHubClient) fetchJobs(ctx context.Context, target ResolvedTarget, token, runID string) ([]map[string]any, bool, error) {
	maxJobs := effectiveBound(target.MaxJobs, 30)
	endpoint, err := joinURL("api_base_url", target.APIBaseURL,
		"/repos/"+target.Repository+"/actions/runs/"+runID+"/jobs",
		map[string]string{"per_page": strconv.Itoa(clampPerPage(maxJobs))})
	if err != nil {
		return nil, false, &TerminalError{Reason: ReasonActivation, Cause: err}
	}
	items, totalCount, hasMore, err := c.fetchPaginatedWrapped(ctx, target.APIBaseURL, token, endpoint, "jobs", maxJobs, "fetch github actions jobs")
	if err != nil {
		return nil, false, err
	}
	return items, totalCount > len(items) || hasMore, nil
}

func (c GitHubClient) fetchArtifacts(ctx context.Context, target ResolvedTarget, token, runID string) ([]map[string]any, bool, error) {
	maxArtifacts := effectiveBound(target.MaxArtifacts, 30)
	endpoint, err := joinURL("api_base_url", target.APIBaseURL,
		"/repos/"+target.Repository+"/actions/runs/"+runID+"/artifacts",
		map[string]string{"per_page": strconv.Itoa(clampPerPage(maxArtifacts))})
	if err != nil {
		return nil, false, &TerminalError{Reason: ReasonActivation, Cause: err}
	}
	items, totalCount, hasMore, err := c.fetchPaginatedWrapped(ctx, target.APIBaseURL, token, endpoint, "artifacts", maxArtifacts, "fetch github actions artifacts")
	if err != nil {
		return nil, false, err
	}
	return items, totalCount > len(items) || hasMore, nil
}

// fetchPaginatedWrapped follows GitHub's RFC 8288 Link: rel="next" header for
// {"total_count": N, "<listKey>": [...]} endpoints up to bound items.
func (c GitHubClient) fetchPaginatedWrapped(ctx context.Context, baseURL, token, endpoint, listKey string, bound int, op string) ([]map[string]any, int, bool, error) {
	var all []map[string]any
	totalCount := 0
	visited := map[string]bool{endpoint: true}
	for page := 0; page < maxPaginationPages && endpoint != "" && len(all) < bound; page++ {
		if page > 0 && ctx.Err() != nil {
			return all, totalCount, true, nil
		}
		var body map[string]any
		headers, err := c.getJSONWithHeaders(ctx, token, endpoint, &body)
		if err != nil {
			return nil, 0, false, fmt.Errorf("%s: %w", op, err)
		}
		if tc := int(anyInt64(body["total_count"])); tc > totalCount {
			totalCount = tc
		}
		var pageItems []map[string]any
		if rawList, ok := body[listKey].([]any); ok {
			pageItems = make([]map[string]any, 0, len(rawList))
			for _, raw := range rawList {
				if item, ok := raw.(map[string]any); ok {
					pageItems = append(pageItems, item)
				}
			}
		}
		remaining := bound - len(all)
		if len(pageItems) > remaining {
			all = append(all, pageItems[:remaining]...)
			return all, totalCount, true, nil
		}
		all = append(all, pageItems...)
		next, linkErr := nextPageURL(baseURL, headers, visited)
		if linkErr != nil {
			return all, totalCount, true, nil
		}
		if next != "" && len(all) >= bound {
			return all, totalCount, true, nil
		}
		endpoint = next
	}
	return all, totalCount, endpoint != "", nil
}

func (c GitHubClient) getJSONWithHeaders(ctx context.Context, token, endpoint string, out any) (http.Header, error) {
	client := c.HTTPClient
	if client == nil {
		client = defaultHTTPClient()
	}
	return getJSONWithHeaders(ctx, client, "github_actions", endpoint, func(r *http.Request) {
		r.Header.Set("Accept", "application/vnd.github+json")
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	}, out, githubRateLimited, githubRetryAfter)
}

func githubRateLimited(response *http.Response) bool {
	if response.StatusCode == http.StatusTooManyRequests {
		return true
	}
	if response.StatusCode != http.StatusForbidden {
		return false
	}
	return strings.TrimSpace(response.Header.Get("X-RateLimit-Remaining")) == "0" ||
		strings.TrimSpace(response.Header.Get("Retry-After")) != ""
}

func githubRetryAfter(header http.Header, now time.Time) time.Duration {
	if retryAfter := parseRetryAfterHeader(header.Get("Retry-After"), now); retryAfter > 0 {
		return retryAfter
	}
	if epoch, err := strconv.ParseInt(strings.TrimSpace(header.Get("X-RateLimit-Reset")), 10, 64); err == nil && epoch > 0 {
		if delay := time.Unix(epoch, 0).UTC().Sub(now); delay > 0 {
			return delay
		}
	}
	return 0
}
