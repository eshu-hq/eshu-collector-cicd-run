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

// maxDeploymentStatuses bounds the status window fetched per deployment.
// GitHub deployment statuses are append-only and a deployment typically
// carries only a few transitions; a truncated window emits a
// deployment_statuses_truncated warning rather than being silently short.
const maxDeploymentStatuses = 20

// fetchDeploymentsInto fetches the bounded deployments window (even when zero
// runs exist) and attaches normalized rows, correlated environment observations,
// and warnings to window. A 403/404 refusal is the documented optional-permission
// shape: run facts stay committed with an explicit permission warning.
func (c GitHubClient) fetchDeploymentsInto(ctx context.Context, target ResolvedTarget, token, repoHTMLURL string, window *Window) error {
	addWarning := func(w WarningEvidence) {
		if len(window.Evidences) > 0 {
			window.Evidences[0].Warnings = append(window.Evidences[0].Warnings, w)
			return
		}
		window.Warnings = append(window.Warnings, w)
	}
	deploymentPage, err := c.fetchDeploymentPage(ctx, target, token)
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
	if deploymentPage.LinkRejected {
		addWarning(linkRejectedWarning("deployments"))
	}
	truncated := deploymentPage.Truncated
	repoEvidence := deploymentRepositoryEvidence(target, repoHTMLURL, window)
	rows := make([]DeploymentEvidence, 0, len(deploymentPage.Items))
	for index, deployment := range deploymentPage.Items {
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
		statusPage, err := c.fetchDeploymentStatuses(ctx, target, token, deploymentID)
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
		if statusPage.LinkRejected {
			addWarning(linkRejectedWarning("deployment:" + deploymentID + ":statuses"))
		}
		normalized, err := normalizeGitHubDeployment(deployment, statusPage.Items)
		if err != nil {
			return &RetryableError{Cause: err}
		}
		for i := range normalized {
			normalized[i].Repository = repoEvidence
		}
		rows = append(rows, normalized...)
		if statusPage.Truncated {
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

// deploymentRepositoryEvidence returns the repository identity deployments
// carry so ci.deployment_event joins the exact repository_id and
// provider_repository_id that ci.run and ci.pipeline_definition carry. When
// runs exist the first run's provider-reported repository is reused verbatim
// (an empty one makes both sides fall back identically). With zero runs the
// provider-reported repoHTMLURL from org discovery wins; otherwise the host
// derives from api_base_url, never from the source_uri default, which is
// always github.com.
func deploymentRepositoryEvidence(target ResolvedTarget, repoHTMLURL string, window *Window) RepositoryEvidence {
	if window != nil && len(window.Evidences) > 0 {
		return window.Evidences[0].Repository
	}
	fullName := strings.Trim(strings.TrimSpace(target.Repository), "/")
	return RepositoryEvidence{
		FullName: fullName,
		HTMLURL:  firstNonBlank(strings.TrimSpace(repoHTMLURL), apiDerivedRepositoryURL(target.APIBaseURL, fullName)),
	}
}

// apiDerivedRepositoryURL builds the repository web URL from api_base_url:
// api.github.com -> github.com, api.<tenant>.ghe.com -> <tenant>.ghe.com, and
// a GitHub Enterprise Server base (https://<host>/api/v3) keeps <host>. An
// unparseable base falls back to github.com.
func apiDerivedRepositoryURL(apiBaseURL, fullName string) string {
	host := "github.com"
	if parsed, err := url.Parse(strings.TrimSpace(apiBaseURL)); err == nil && parsed.Host != "" {
		host = canonicalProviderHost(ProviderGitHubActions, parsed.Host)
	}
	return "https://" + host + "/" + strings.Trim(strings.TrimSpace(fullName), "/")
}

func (c GitHubClient) fetchDeploymentPage(ctx context.Context, target ResolvedTarget, token string) (pageResult, error) {
	bound := effectiveBound(target.MaxDeployments, 10)
	endpoint, err := joinURL("api_base_url", target.APIBaseURL,
		"/repos/"+target.Repository+"/deployments",
		map[string]string{"per_page": strconv.Itoa(clampPerPage(bound))})
	if err != nil {
		return pageResult{}, &TerminalError{Reason: ReasonActivation, Cause: err}
	}
	return c.fetchPaginatedArray(ctx, target.APIBaseURL, token, endpoint, bound, "fetch github deployments")
}

func (c GitHubClient) fetchDeploymentStatuses(ctx context.Context, target ResolvedTarget, token, deploymentID string) (pageResult, error) {
	endpoint, err := joinURL("api_base_url", target.APIBaseURL,
		"/repos/"+target.Repository+"/deployments/"+deploymentID+"/statuses",
		map[string]string{"per_page": strconv.Itoa(clampPerPage(maxDeploymentStatuses))})
	if err != nil {
		return pageResult{}, &TerminalError{Reason: ReasonActivation, Cause: err}
	}
	return c.fetchPaginatedArray(ctx, target.APIBaseURL, token, endpoint, maxDeploymentStatuses, "fetch github deployment statuses")
}

// fetchPaginatedArray follows RFC 8288 rel="next" links over bare JSON array
// endpoints up to bound items. A page that exactly fills bound with no next
// link is complete, not truncated; a refused Link target sets LinkRejected.
func (c GitHubClient) fetchPaginatedArray(ctx context.Context, baseURL, token, endpoint string, bound int, op string) (pageResult, error) {
	var result pageResult
	visited := map[string]bool{endpoint: true}
	for page := 0; page < maxPaginationPages && endpoint != "" && len(result.Items) < bound; page++ {
		if page > 0 && ctx.Err() != nil {
			result.Truncated = true
			return result, nil
		}
		var items []map[string]any
		headers, err := c.getJSONWithHeaders(ctx, token, endpoint, &items)
		if err != nil {
			return pageResult{}, fmt.Errorf("%s: %w", op, err)
		}
		remaining := bound - len(result.Items)
		if len(items) > remaining {
			result.Items = append(result.Items, items[:remaining]...)
			result.Truncated = true
			return result, nil
		}
		result.Items = append(result.Items, items...)
		next, linkErr := nextPageURL(baseURL, headers, visited)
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
