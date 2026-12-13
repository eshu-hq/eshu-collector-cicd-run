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
)

// maxDeploymentStatuses bounds the status window fetched per deployment.
// GitHub deployment statuses are append-only and a deployment typically
// carries only a few transitions; a truncated window emits a
// deployment_statuses_truncated warning rather than being silently short.
const maxDeploymentStatuses = 20

// fetchDeploymentsInto fetches the bounded deployments window (even when zero
// runs exist) and attaches normalized rows, correlated environment observations,
// and warnings to window. A 403/404 refusal is the documented optional-permission
// shape: run facts stay committed with an explicit permission warning.
func (c GitHubClient) fetchDeploymentsInto(ctx context.Context, target ResolvedTarget, token string, window *Window) error {
	addWarning := func(w WarningEvidence) {
		if len(window.Evidences) > 0 {
			window.Evidences[0].Warnings = append(window.Evidences[0].Warnings, w)
			return
		}
		window.Warnings = append(window.Warnings, w)
	}
	deployments, truncated, err := c.fetchDeploymentPage(ctx, target, token)
	if err != nil {
		var httpErr HTTPError
		if errors.As(err, &httpErr) && (httpErr.StatusCode == http.StatusForbidden || httpErr.StatusCode == http.StatusNotFound) {
			addWarning(WarningEvidence{
				Key:     "deployments:permission_denied",
				Reason:  "deployment_permission_denied",
				Message: "deployments read refused; run, job and artifact facts were still collected",
			})
			return nil
		}
		return classifyHTTPError(err)
	}
	repoEvidence := RepositoryEvidence{
		FullName: strings.Trim(strings.TrimSpace(target.Repository), "/"),
		HTMLURL:  strings.TrimSpace(target.SourceURI),
	}
	rows := make([]DeploymentEvidence, 0, len(deployments))
	for index, deployment := range deployments {
		if ctx.Err() != nil {
			truncated = true
			break
		}
		deploymentID, err := numericProviderID(deployment["id"])
		if err != nil || strings.TrimSpace(deploymentID) == "" {
			return &RetryableError{Cause: fmt.Errorf("github deployment.id: %v", deployment["id"])}
		}
		if anyString(deployment["sha"]) == "" || anyString(deployment["environment"]) == "" {
			addWarning(WarningEvidence{
				Key:     fmt.Sprintf("deployment:%d", index),
				Reason:  "deployment_missing_required_field",
				Message: "deployment metadata omitted provider id, sha, or environment",
			})
			continue
		}
		statuses, statusesPartial, err := c.fetchDeploymentStatuses(ctx, target, token, deploymentID)
		if err != nil {
			var httpErr HTTPError
			if errors.As(err, &httpErr) && (httpErr.StatusCode == http.StatusForbidden || httpErr.StatusCode == http.StatusNotFound) {
				addWarning(WarningEvidence{
					Key:     "deployments:permission_denied",
					Reason:  "deployment_permission_denied",
					Message: "deployments read refused; run, job and artifact facts were still collected",
				})
				return nil
			}
			return classifyHTTPError(err)
		}
		normalized, err := normalizeGitHubDeployment(deployment, statuses)
		if err != nil {
			return &RetryableError{Cause: err}
		}
		for i := range normalized {
			normalized[i].Repository = repoEvidence
		}
		rows = append(rows, normalized...)
		if statusesPartial {
			addWarning(WarningEvidence{
				Key:     "deployment:" + deploymentID + ":statuses:partial",
				Reason:  "deployment_statuses_truncated",
				Message: "deployment status window was truncated; a later transition may be missing",
			})
		}
	}
	if len(window.Evidences) > 0 {
		window.Evidences[0].Deployments = append(window.Evidences[0].Deployments, rows...)
		attachDeploymentEnvironments(window.Evidences, rows)
	} else {
		window.Deployments = append(window.Deployments, rows...)
	}
	if truncated {
		addWarning(WarningEvidence{
			Key:     "deployments:partial",
			Reason:  "deployments_truncated",
			Message: "additional deployments exist beyond the collected window",
		})
	}
	return nil
}

func (c GitHubClient) fetchDeploymentPage(ctx context.Context, target ResolvedTarget, token string) ([]map[string]any, bool, error) {
	bound := effectiveBound(target.MaxDeployments, 10)
	endpoint, err := joinURL("api_base_url", target.APIBaseURL,
		"/repos/"+target.Repository+"/deployments",
		map[string]string{"per_page": strconv.Itoa(clampPerPage(bound))})
	if err != nil {
		return nil, false, &TerminalError{Reason: ReasonActivation, Cause: err}
	}
	return c.fetchPaginatedArray(ctx, target.APIBaseURL, token, endpoint, bound, "fetch github deployments")
}

func (c GitHubClient) fetchDeploymentStatuses(ctx context.Context, target ResolvedTarget, token, deploymentID string) ([]map[string]any, bool, error) {
	endpoint, err := joinURL("api_base_url", target.APIBaseURL,
		"/repos/"+target.Repository+"/deployments/"+deploymentID+"/statuses",
		map[string]string{"per_page": strconv.Itoa(clampPerPage(maxDeploymentStatuses))})
	if err != nil {
		return nil, false, &TerminalError{Reason: ReasonActivation, Cause: err}
	}
	return c.fetchPaginatedArray(ctx, target.APIBaseURL, token, endpoint, maxDeploymentStatuses, "fetch github deployment statuses")
}

func (c GitHubClient) fetchPaginatedArray(ctx context.Context, baseURL, token, endpoint string, bound int, op string) ([]map[string]any, bool, error) {
	var all []map[string]any
	visited := map[string]bool{endpoint: true}
	for page := 0; page < maxPaginationPages && endpoint != "" && len(all) < bound; page++ {
		if page > 0 && ctx.Err() != nil {
			return all, true, nil
		}
		var items []map[string]any
		headers, err := c.getJSONWithHeaders(ctx, token, endpoint, &items)
		if err != nil {
			return nil, false, fmt.Errorf("%s: %w", op, err)
		}
		remaining := bound - len(all)
		if len(items) > remaining {
			all = append(all, items[:remaining]...)
			return all, true, nil
		}
		all = append(all, items...)
		next, linkErr := nextPageURL(baseURL, headers, visited)
		if linkErr != nil {
			return all, true, nil
		}
		if next != "" && len(all) >= bound {
			return all, true, nil
		}
		endpoint = next
	}
	return all, endpoint != "" || len(all) == bound, nil
}
