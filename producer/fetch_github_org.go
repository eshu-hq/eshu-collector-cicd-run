// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	defaultMaxOrgRepos = 100
	hardMaxOrgRepos    = 500
)

type discoveredRepo struct {
	FullName string
	HTMLURL  string
}

// orgRepoPage is the bounded result of organization repository discovery.
type orgRepoPage struct {
	// Repos holds at most max_repositories discovered repositories.
	Repos []discoveredRepo
	// Truncated reports that more repositories exist beyond Repos.
	Truncated bool
	// LinkRejected reports a refused cross-origin pagination Link target.
	LinkRejected bool
}

// targetOrganization returns the GitHub organization name when target is
// configured for org-wide discovery (either explicit Organization or a
// "org/*" repository wildcard).
func targetOrganization(target ResolvedTarget) string {
	if org := strings.Trim(strings.TrimSpace(target.Organization), "/"); org != "" {
		return org
	}
	repo := strings.Trim(strings.TrimSpace(target.Repository), "/")
	if strings.HasSuffix(repo, "/*") {
		return strings.Trim(strings.TrimSuffix(repo, "/*"), "/")
	}
	return ""
}

// repoAllowed reports whether fullName ("owner/repo") is permitted by allowed.
// An empty allowlist permits every repository.
func repoAllowed(fullName string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	normalized := strings.ToLower(strings.Trim(strings.TrimSpace(fullName), "/"))
	if normalized == "" {
		return false
	}
	_, repoOnly, hasSlash := strings.Cut(normalized, "/")
	for _, entry := range allowed {
		pattern := strings.ToLower(strings.Trim(strings.TrimSpace(entry), "/"))
		if pattern == "" {
			continue
		}
		if pattern == normalized {
			return true
		}
		if strings.HasSuffix(pattern, "/*") {
			prefix := strings.TrimSuffix(pattern, "*")
			if strings.HasPrefix(normalized, prefix) {
				return true
			}
		}
		if hasSlash && !strings.Contains(pattern, "/") && pattern == repoOnly {
			return true
		}
	}
	return false
}

func (c GitHubClient) fetchOrgWindow(ctx context.Context, target ResolvedTarget, org, token string) (Window, error) {
	discovered, err := c.fetchOrgRepositories(ctx, target, org, token)
	if err != nil {
		return Window{}, classifyFirstError(err)
	}
	combined := Window{
		Provider:  ProviderGitHubActions,
		Truncated: discovered.Truncated,
	}
	if discovered.LinkRejected {
		combined.Warnings = append(combined.Warnings, linkRejectedWarning("org:"+org+":repos"))
	}
	if discovered.Truncated {
		combined.Warnings = append(combined.Warnings, WarningEvidence{
			Key:     "org:" + org + ":repos:truncated",
			Reason:  "org_repositories_truncated",
			Message: "organization repository discovery truncated at max_repositories ceiling",
		})
	}
	for _, repo := range discovered.Repos {
		if !repoAllowed(repo.FullName, target.Allowed) {
			continue
		}
		if ctx.Err() != nil {
			if len(combined.Evidences) == 0 && len(combined.Deployments) == 0 {
				return Window{}, &RetryableError{Cause: ctx.Err()}
			}
			combined.Truncated = true
			combined.Warnings = append(combined.Warnings, orgDeadlineWarning())
			break
		}
		repoTarget := target
		repoTarget.Organization = ""
		repoTarget.Repository = repo.FullName
		repoTarget.Allowed = nil
		repoTarget.SourceURI = firstNonBlank(strings.TrimSpace(repo.HTMLURL), apiDerivedRepositoryURL(target.APIBaseURL, repo.FullName))
		sub, err := c.fetchRepoWindow(ctx, repoTarget, token, repo.HTMLURL)
		if err != nil {
			var terminal *TerminalError
			if errors.As(err, &terminal) && (terminal.Reason == ReasonProviderNotFound || terminal.Reason == ReasonProviderDenied) {
				var httpErr HTTPError
				if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusUnauthorized {
					return Window{}, err
				}
				combined.Warnings = append(combined.Warnings, WarningEvidence{
					Key:     "org:repo:" + repo.FullName + ":denied",
					Reason:  "org_repository_unavailable",
					Message: "repository actions metadata unavailable under claim credential",
				})
				continue
			}
			if len(combined.Evidences) > 0 || len(combined.Deployments) > 0 {
				var retryable *RetryableError
				if errors.As(err, &retryable) {
					if deadlineCaused(ctx, err) {
						combined.Truncated = true
						combined.Warnings = append(combined.Warnings, orgDeadlineWarning())
					} else {
						combined.RateLimited = true
					}
					break
				}
			}
			return Window{}, err
		}
		combined.Evidences = append(combined.Evidences, sub.Evidences...)
		combined.Deployments = append(combined.Deployments, sub.Deployments...)
		combined.Warnings = append(combined.Warnings, sub.Warnings...)
		if sub.Truncated {
			combined.Truncated = true
		}
		if sub.RateLimited {
			combined.RateLimited = true
			break
		}
	}
	return combined, nil
}

// deadlineCaused reports whether a retryable fetch failure was caused by the
// claim deadline (or cancellation) rather than provider throttling or a
// transient provider fault.
func deadlineCaused(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

func orgDeadlineWarning() WarningEvidence {
	return WarningEvidence{
		Key:     "claim:deadline_margin",
		Reason:  "deadline_margin_reached",
		Message: "claim deadline margin reached during org discovery; partial repositories committed",
	}
}

// fetchOrgRepositories lists up to max_repositories organization
// repositories, most recently pushed first. The listing is truncated only
// when a trusted rel="next" link remains, the current page held more
// entries than the bound, the page cap or deadline stopped the walk, or a
// Link target was refused; a listing that exactly fills the bound with no
// next link is complete.
func (c GitHubClient) fetchOrgRepositories(ctx context.Context, target ResolvedTarget, org, token string) (orgRepoPage, error) {
	maxRepos := effectiveBound(target.MaxRepositories, defaultMaxOrgRepos)
	endpoint, err := joinURL("api_base_url", target.APIBaseURL,
		"/orgs/"+url.PathEscape(org)+"/repos",
		map[string]string{
			"type":      "all",
			"sort":      "pushed",
			"direction": "desc",
			"per_page":  strconv.Itoa(clampPerPage(maxRepos)),
		})
	if err != nil {
		return orgRepoPage{}, &TerminalError{Reason: ReasonActivation, Cause: err}
	}
	var result orgRepoPage
	visited := map[string]bool{endpoint: true}
	for page := 0; page < maxPaginationPages && endpoint != "" && len(result.Repos) < maxRepos; page++ {
		if page > 0 && ctx.Err() != nil {
			result.Truncated = true
			return result, nil
		}
		var rawRepos []map[string]any
		headers, err := c.getJSONWithHeaders(ctx, token, endpoint, &rawRepos)
		if err != nil {
			return orgRepoPage{}, fmt.Errorf("fetch github org repositories: %w", err)
		}
		for _, item := range rawRepos {
			fullName := strings.Trim(anyString(item["full_name"]), "/")
			if fullName == "" {
				continue
			}
			if len(result.Repos) >= maxRepos {
				// A further named repository exists on this page.
				result.Truncated = true
				return result, nil
			}
			result.Repos = append(result.Repos, discoveredRepo{
				FullName: fullName,
				HTMLURL:  anyString(item["html_url"]),
			})
		}
		next, linkErr := nextPageURL(target.APIBaseURL, headers, visited)
		if linkErr != nil {
			result.Truncated = true
			result.LinkRejected = true
			return result, nil
		}
		endpoint = next
	}
	result.Truncated = endpoint != ""
	return result, nil
}

// correlateGitHubRunTriggers infers a workflow_run trigger edge for a
// workflow_run-triggered run whose payload carried no explicit upstream
// (triggering_workflow_run or a workflow_run trigger). The inference is
// fail-closed: it skips completely when the repository's runs window was
// truncated, excludes workflow_run candidates (only explicit
// triggering_workflow_run links workflow_run -> workflow_run), requires valid
// StartedAt timestamps with the candidate strictly earlier than the triggered
// run, and emits an edge only when exactly one non-workflow_run run in the
// complete window shares the repository and commit SHA under a different
// workflow. Zero, ambiguous, or untimestamped candidates emit no edge, because
// a guessed upstream would become false graph truth.
func correlateGitHubRunTriggers(evidences []Evidence, runsTruncated bool) {
	if runsTruncated || len(evidences) < 2 {
		return
	}
	for i := range evidences {
		current := &evidences[i]
		if !strings.EqualFold(strings.TrimSpace(current.Event), "workflow_run") {
			continue
		}
		if hasWorkflowRunTrigger(current.Triggers) {
			continue
		}
		sha := strings.TrimSpace(current.CommitSHA)
		workflowID := strings.TrimSpace(current.WorkflowID)
		if sha == "" || workflowID == "" {
			continue
		}
		currentTime, ok := parseRunTimestamp(current.StartedAt)
		if !ok {
			continue
		}
		repo := strings.TrimSpace(current.Repository.FullName)
		upstreamID := ""
		candidates := 0
		ambiguous := false
		for j := range evidences {
			if i == j {
				continue
			}
			candidate := evidences[j]
			candidateID := strings.TrimSpace(candidate.RunID)
			if candidateID == "" || candidateID == strings.TrimSpace(current.RunID) {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(candidate.Event), "workflow_run") {
				continue
			}
			if strings.TrimSpace(candidate.CommitSHA) != sha {
				continue
			}
			if !strings.EqualFold(strings.TrimSpace(candidate.Repository.FullName), repo) {
				continue
			}
			if strings.TrimSpace(candidate.WorkflowID) == workflowID {
				continue
			}
			candidateTime, ok := parseRunTimestamp(candidate.StartedAt)
			if !ok {
				ambiguous = true
				break
			}
			if !candidateTime.Before(currentTime) {
				continue
			}
			candidates++
			upstreamID = candidateID
		}
		if ambiguous || candidates != 1 {
			continue
		}
		current.Triggers = deduplicateTriggers(append(current.Triggers, TriggerEvidence{
			Kind:           "workflow_run",
			SourceProvider: string(ProviderGitHubActions),
			SourceRunID:    upstreamID,
		}))
	}
}

func parseRunTimestamp(raw string) (time.Time, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339Nano, trimmed)
	if err != nil {
		return time.Time{}, false
	}
	return parsed, true
}

func hasWorkflowRunTrigger(triggers []TriggerEvidence) bool {
	for _, trigger := range triggers {
		if strings.EqualFold(strings.TrimSpace(trigger.Kind), "workflow_run") && strings.TrimSpace(trigger.SourceRunID) != "" {
			return true
		}
	}
	return false
}

// attachDeploymentEnvironments correlates live GitHub Deployments onto fetched
// runs and jobs to emit ci.environment_observation facts:
//  1. A deployment status log_url referencing /actions/runs/<runID>/job/<jobID>
//     populates that job's Environment and DeploymentStatus directly.
//  2. Otherwise, a deployment whose SHA matches a run's CommitSHA (or whose
//     log_url references /actions/runs/<runID>) attaches a run-level
//     EnvironmentEvidence when no job on that run already observes that
//     environment.
func attachDeploymentEnvironments(evidences []Evidence, deployments []DeploymentEvidence) {
	if len(evidences) == 0 || len(deployments) == 0 {
		return
	}
	runByID := make(map[string]*Evidence, len(evidences))
	for i := range evidences {
		runByID[strings.TrimSpace(evidences[i].RunID)] = &evidences[i]
	}
	for _, deployment := range deployments {
		envName := strings.TrimSpace(deployment.Environment)
		if envName == "" {
			continue
		}
		runID, jobID := parseGitHubActionsRunJobURL(deployment.LogURL)
		if runID != "" && jobID != "" {
			if ev, ok := runByID[runID]; ok {
				for j := range ev.Jobs {
					if strings.TrimSpace(ev.Jobs[j].ID) == jobID {
						if strings.TrimSpace(ev.Jobs[j].Environment) == "" {
							ev.Jobs[j].Environment = envName
						}
						if strings.TrimSpace(ev.Jobs[j].DeploymentStatus) == "" {
							ev.Jobs[j].DeploymentStatus = strings.TrimSpace(deployment.State)
						}
						break
					}
				}
			}
			continue
		}
		if runID != "" {
			if ev, ok := runByID[runID]; ok {
				addRunEnvironment(ev, envName, strings.TrimSpace(deployment.State))
			}
			continue
		}
		sha := strings.TrimSpace(deployment.SHA)
		if sha == "" {
			continue
		}
		depRepo := strings.ToLower(strings.TrimSpace(deployment.Repository.FullName))
		for i := range evidences {
			ev := &evidences[i]
			if strings.TrimSpace(ev.CommitSHA) != sha {
				continue
			}
			if depRepo != "" && ev.Repository.FullName != "" &&
				!strings.EqualFold(strings.TrimSpace(ev.Repository.FullName), depRepo) {
				continue
			}
			addRunEnvironment(ev, envName, strings.TrimSpace(deployment.State))
		}
	}
}

func addRunEnvironment(ev *Evidence, envName, status string) {
	for _, job := range ev.Jobs {
		if strings.EqualFold(strings.TrimSpace(job.Environment), envName) {
			return
		}
	}
	for _, existing := range ev.Environments {
		if strings.EqualFold(strings.TrimSpace(existing.Environment), envName) {
			return
		}
	}
	ev.Environments = append(ev.Environments, EnvironmentEvidence{
		Environment:      envName,
		DeploymentStatus: status,
	})
}

// parseGitHubActionsRunJobURL extracts (runID, jobID) from a GitHub Actions
// run or job log URL such as ".../actions/runs/1001/job/2001".
func parseGitHubActionsRunJobURL(rawURL string) (string, string) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Path == "" {
		return "", ""
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	for i := 0; i+2 < len(parts); i++ {
		if parts[i] == "actions" && parts[i+1] == "runs" && parts[i+2] != "" {
			runID := parts[i+2]
			if i+4 < len(parts) && (parts[i+3] == "job" || parts[i+3] == "jobs") && parts[i+4] != "" {
				return runID, parts[i+4]
			}
			return runID, ""
		}
	}
	return "", ""
}
