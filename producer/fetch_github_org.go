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
)

const (
	defaultMaxOrgRepos = 100
	hardMaxOrgRepos    = 500
)

type discoveredRepo struct {
	FullName string
	HTMLURL  string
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
	repos, orgTruncated, err := c.fetchOrgRepositories(ctx, target, org, token)
	if err != nil {
		return Window{}, classifyFirstError(err)
	}
	combined := Window{
		Provider:  ProviderGitHubActions,
		Truncated: orgTruncated,
	}
	if orgTruncated {
		combined.Warnings = append(combined.Warnings, WarningEvidence{
			Key:     "org:" + org + ":repos:truncated",
			Reason:  "org_repositories_truncated",
			Message: "organization repository discovery truncated at max_repositories ceiling",
		})
	}
	for _, repo := range repos {
		if !repoAllowed(repo.FullName, target.Allowed) {
			continue
		}
		if ctx.Err() != nil {
			if len(combined.Evidences) == 0 && len(combined.Deployments) == 0 {
				return Window{}, &RetryableError{Cause: ctx.Err()}
			}
			combined.Truncated = true
			combined.Warnings = append(combined.Warnings, WarningEvidence{
				Key:     "claim:deadline_margin",
				Reason:  "deadline_margin_reached",
				Message: "claim deadline margin reached during org discovery; partial repositories committed",
			})
			break
		}
		repoTarget := target
		repoTarget.Organization = ""
		repoTarget.Repository = repo.FullName
		repoTarget.Allowed = nil
		repoTarget.SourceURI = firstNonBlank(repo.HTMLURL, "https://github.com/"+repo.FullName)
		sub, err := c.fetchRepoWindow(ctx, repoTarget, token)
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
					combined.RateLimited = true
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

func (c GitHubClient) fetchOrgRepositories(ctx context.Context, target ResolvedTarget, org, token string) ([]discoveredRepo, bool, error) {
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
		return nil, false, &TerminalError{Reason: ReasonActivation, Cause: err}
	}
	var all []discoveredRepo
	visited := map[string]bool{endpoint: true}
	for page := 0; page < maxPaginationPages && endpoint != "" && len(all) < maxRepos; page++ {
		if page > 0 && ctx.Err() != nil {
			return all, true, nil
		}
		var rawRepos []map[string]any
		headers, err := c.getJSONWithHeaders(ctx, token, endpoint, &rawRepos)
		if err != nil {
			return nil, false, fmt.Errorf("fetch github org repositories: %w", err)
		}
		for _, item := range rawRepos {
			fullName := strings.Trim(anyString(item["full_name"]), "/")
			if fullName == "" {
				continue
			}
			all = append(all, discoveredRepo{
				FullName: fullName,
				HTMLURL:  anyString(item["html_url"]),
			})
			if len(all) >= maxRepos {
				next, _ := nextPageURL(target.APIBaseURL, headers, visited)
				return all, next != "" || len(rawRepos) > 0 && len(all) == maxRepos, nil
			}
		}
		next, linkErr := nextPageURL(target.APIBaseURL, headers, visited)
		if linkErr != nil {
			return all, true, nil
		}
		endpoint = next
	}
	return all, endpoint != "", nil
}

// correlateGitHubRunTriggers links workflow_run-triggered runs to their
// upstream run on the same repository and commit SHA within the fetched window.
func correlateGitHubRunTriggers(evidences []Evidence) {
	if len(evidences) < 2 {
		return
	}
	for i := range evidences {
		current := &evidences[i]
		if !strings.EqualFold(strings.TrimSpace(current.Event), "workflow_run") {
			continue
		}
		sha := strings.TrimSpace(current.CommitSHA)
		if sha == "" {
			continue
		}
		repo := strings.ToLower(strings.TrimSpace(current.Repository.FullName))
		upstreamID := ""
		for j := range evidences {
			if i == j {
				continue
			}
			candidate := evidences[j]
			if candidate.RunID == "" || candidate.RunID == current.RunID {
				continue
			}
			if strings.TrimSpace(candidate.CommitSHA) != sha {
				continue
			}
			if repo != "" && strings.ToLower(strings.TrimSpace(candidate.Repository.FullName)) != repo {
				continue
			}
			if current.WorkflowID != "" && candidate.WorkflowID == current.WorkflowID {
				continue
			}
			if !strings.EqualFold(strings.TrimSpace(candidate.Event), "workflow_run") {
				upstreamID = candidate.RunID
				break
			}
			if upstreamID == "" {
				upstreamID = candidate.RunID
			}
		}
		if upstreamID != "" {
			current.Triggers = deduplicateTriggers(append(current.Triggers, TriggerEvidence{
				Kind:           "workflow_run",
				SourceProvider: string(ProviderGitHubActions),
				SourceRunID:    upstreamID,
			}))
		}
	}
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
