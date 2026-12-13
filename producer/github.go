// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package producer

import (
	"strings"

	"github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/factschema"
	cicdrunv1 "github.com/eshu-hq/eshu-sdk/factschema/cicdrun/v1"
	"github.com/eshu-hq/eshu-sdk/factschema/identity"
)

func buildGitHubFacts(ctx emissionContext, provider Provider, evidence Evidence) ([]collector.Fact, error) {
	if repoURL := strings.TrimSpace(evidence.Repository.HTMLURL); repoURL != "" {
		ctx.sourceURI = repoURL
	}
	var facts []collector.Fact
	if evidence.Workflow != nil {
		fact, err := pipelineDefinitionFact(ctx, provider, evidence)
		if err != nil {
			return nil, err
		}
		facts = append(facts, fact)
	}
	runFact, err := runFact(ctx, provider, evidence)
	if err != nil {
		return nil, err
	}
	facts = append(facts, runFact)
	for _, job := range evidence.Jobs {
		jobFact, err := jobFact(ctx, provider, evidence, job)
		if err != nil {
			return nil, err
		}
		facts = append(facts, jobFact)
		for _, step := range job.Steps {
			stepFact, err := stepFact(ctx, provider, evidence, job, step)
			if err != nil {
				return nil, err
			}
			facts = append(facts, stepFact)
		}
		if strings.TrimSpace(job.Environment) != "" {
			envFact, err := environmentObservationFact(ctx, provider, evidence, EnvironmentEvidence{
				JobID:            strings.TrimSpace(job.ID),
				Environment:      strings.TrimSpace(job.Environment),
				DeploymentStatus: strings.TrimSpace(job.DeploymentStatus),
			})
			if err != nil {
				return nil, err
			}
			facts = append(facts, envFact)
		}
	}
	for _, envObs := range evidence.Environments {
		if strings.TrimSpace(envObs.Environment) == "" {
			continue
		}
		envFact, err := environmentObservationFact(ctx, provider, evidence, envObs)
		if err != nil {
			return nil, err
		}
		facts = append(facts, envFact)
	}
	for _, artifact := range evidence.Artifacts {
		artifactFact, err := gitHubArtifactFact(ctx, provider, evidence, artifact)
		if err != nil {
			return nil, err
		}
		facts = append(facts, artifactFact)
	}
	for _, trigger := range evidence.Triggers {
		if strings.TrimSpace(trigger.SourceRunID) == "" || strings.TrimSpace(trigger.SourceProvider) == "" || strings.TrimSpace(trigger.Kind) == "" {
			warning, err := warningFact(ctx, provider, evidence, WarningEvidence{
				Key:     "trigger:unanchored",
				Reason:  "trigger_edge_missing_anchor",
				Message: "trigger edge omitted source provider, source run ID, or trigger kind",
			})
			if err != nil {
				return nil, err
			}
			facts = append(facts, warning)
			continue
		}
		triggerFact, err := triggerFact(ctx, provider, evidence, trigger)
		if err != nil {
			return nil, err
		}
		facts = append(facts, triggerFact)
	}
	for _, deployment := range evidence.Deployments {
		deploymentFact, err := deploymentFact(ctx, provider, evidence, deployment)
		if err != nil {
			return nil, err
		}
		facts = append(facts, deploymentFact)
	}
	for _, warning := range evidence.Warnings {
		warningFact, err := warningFact(ctx, provider, evidence, warning)
		if err != nil {
			return nil, err
		}
		facts = append(facts, warningFact)
	}
	return facts, nil
}

func actionReference(stepName string) string {
	stepName = strings.TrimPrefix(strings.TrimSpace(stepName), "Run ")
	if strings.Contains(stepName, "@") && !strings.Contains(stepName, " ") {
		return stepName
	}
	return ""
}

// pipelineDefinitionFact builds ci.pipeline_definition (GitHub only).
// Kept map-built because ci.pipeline_definition is intentionally untyped in
// factschema/cicdrun/v1.
func pipelineDefinitionFact(ctx emissionContext, provider Provider, evidence Evidence) (collector.Fact, error) {
	workflow := evidence.Workflow
	payload := sharedPayload(ctx, provider, strings.TrimSpace(evidence.RunID), evidence.RunAttempt)
	canonicalRepoID := repositoryID(ctx, provider, evidence)
	providerRepoID := providerRepositoryID(ctx, provider, evidence)
	payload["workflow_id"] = strings.TrimSpace(workflow.ID)
	payload["workflow_name"] = strings.TrimSpace(workflow.Name)
	payload["workflow_path"] = strings.TrimSpace(workflow.Path)
	payload["workflow_state"] = strings.TrimSpace(workflow.State)
	payload["trigger"] = strings.TrimSpace(workflow.Trigger)
	payload["repository_id"] = canonicalRepoID
	payload["provider_repository_id"] = providerRepoID
	payload["definition_kind"] = "workflow"
	stableKey := identity.StableID(KindPipelineDefinition, map[string]any{
		"provider":      string(provider),
		"repository_id": canonicalRepoID,
		"workflow_id":   payload["workflow_id"],
		"workflow_path": payload["workflow_path"],
	})
	return newFact(ctx, KindPipelineDefinition, stableKey, strings.TrimSpace(workflow.ID), payload, nil), nil
}

func runFact(ctx emissionContext, provider Provider, evidence Evidence) (collector.Fact, error) {
	runID := strings.TrimSpace(evidence.RunID)
	attempt := defaultAttempt(evidence.RunAttempt)
	canonicalRepoID := repositoryID(ctx, provider, evidence)
	providerRepoID := providerRepositoryID(ctx, provider, evidence)
	workflowID := strings.TrimSpace(evidence.WorkflowID)
	workflowPath := strings.TrimSpace(evidence.WorkflowPath)
	if evidence.Workflow != nil {
		if workflowID == "" {
			workflowID = strings.TrimSpace(evidence.Workflow.ID)
		}
		if workflowPath == "" {
			workflowPath = strings.TrimSpace(evidence.Workflow.Path)
		}
	}
	redactions := urlRedaction("url", strings.TrimSpace(evidence.RunURL))
	pullRequests, prRedactions := encodePullRequests(evidence.PullRequests)
	redactions = append(redactions, prRedactions...)
	payload, err := factschema.EncodeCICDRun(cicdrunv1.Run{
		Provider:             string(provider),
		RunID:                runID,
		RunAttempt:           stringPtr(attempt),
		RunNumber:            stringPtr(strings.TrimSpace(evidence.RunNumber)),
		WorkflowName:         stringPtr(strings.TrimSpace(evidence.RunName)),
		WorkflowID:           optionalString(workflowID),
		WorkflowPath:         optionalString(workflowPath),
		Event:                stringPtr(strings.TrimSpace(evidence.Event)),
		Status:               stringPtr(strings.TrimSpace(evidence.Status)),
		Result:               stringPtr(strings.TrimSpace(evidence.Conclusion)),
		Branch:               stringPtr(strings.TrimSpace(evidence.Branch)),
		CommitSHA:            stringPtr(strings.TrimSpace(evidence.CommitSHA)),
		RepositoryID:         optionalString(canonicalRepoID),
		ProviderRepositoryID: optionalString(providerRepoID),
		RepositoryURL:        stringPtr(strings.TrimSpace(evidence.Repository.HTMLURL)),
		Actor:                stringPtr(strings.TrimSpace(evidence.Actor)),
		TriggeringActor:      optionalString(strings.TrimSpace(evidence.TriggeringActor)),
		StartedAt:            stringPtr(strings.TrimSpace(evidence.StartedAt)),
		UpdatedAt:            stringPtr(strings.TrimSpace(evidence.UpdatedAt)),
		URL:                  stringPtr(stripSensitiveURL(evidence.RunURL)),
		CorrelationAnchors:   nonEmptyStrings(canonicalRepoID, strings.TrimSpace(evidence.CommitSHA), runID),
		CollectorInstanceID:  stringPtr(ctx.collectorInstance),
		HeadCommit:           encodeHeadCommit(evidence.HeadCommit),
		PullRequests:         pullRequests,
		ReferencedWorkflows:  encodeReferencedWorkflows(evidence.ReferencedWorkflows),
	})
	if err != nil {
		return collector.Fact{}, err
	}
	stableKey := identity.StableID(KindRun, map[string]any{
		"provider":    string(provider),
		"run_attempt": attempt,
		"run_id":      runID,
	})
	return newFact(ctx, KindRun, stableKey, runID, payload, redactions), nil
}

func encodeHeadCommit(commit *HeadCommitEvidence) *cicdrunv1.HeadCommit {
	if commit == nil {
		return nil
	}
	encoded := &cicdrunv1.HeadCommit{
		SHA:           optionalString(strings.TrimSpace(commit.SHA)),
		TreeID:        optionalString(strings.TrimSpace(commit.TreeID)),
		Timestamp:     optionalString(strings.TrimSpace(commit.Timestamp)),
		AuthorName:    optionalString(strings.TrimSpace(commit.AuthorName)),
		CommitterName: optionalString(strings.TrimSpace(commit.CommitterName)),
	}
	if encoded.SHA == nil && encoded.TreeID == nil && encoded.Timestamp == nil &&
		encoded.AuthorName == nil && encoded.CommitterName == nil {
		return nil
	}
	return encoded
}

func encodePullRequests(prs []PullRequestEvidence) ([]cicdrunv1.PullRequestRef, []collector.Redaction) {
	if len(prs) == 0 {
		return nil, nil
	}
	out := make([]cicdrunv1.PullRequestRef, 0, len(prs))
	var redactions []collector.Redaction
	for _, pr := range prs {
		sanitizedURL := sanitizeDeploymentURL(pr.URL)
		redactions = append(redactions, urlRedaction("pull_requests.url", strings.TrimSpace(pr.URL))...)
		ref := cicdrunv1.PullRequestRef{
			ProviderPullRequestID: optionalString(strings.TrimSpace(pr.ProviderPullRequestID)),
			URL:                   optionalString(sanitizedURL),
			HeadRef:               optionalString(strings.TrimSpace(pr.HeadRef)),
			HeadSHA:               optionalString(strings.TrimSpace(pr.HeadSHA)),
			BaseRef:               optionalString(strings.TrimSpace(pr.BaseRef)),
			BaseSHA:               optionalString(strings.TrimSpace(pr.BaseSHA)),
		}
		if pr.Number > 0 {
			ref.Number = int64Ptr(pr.Number)
		}
		if ref.Number == nil && ref.ProviderPullRequestID == nil && ref.URL == nil &&
			ref.HeadRef == nil && ref.HeadSHA == nil && ref.BaseRef == nil && ref.BaseSHA == nil {
			continue
		}
		out = append(out, ref)
	}
	return out, redactions
}

func encodeReferencedWorkflows(refs []ReferencedWorkflowEvidence) []cicdrunv1.ReferencedWorkflow {
	if len(refs) == 0 {
		return nil
	}
	out := make([]cicdrunv1.ReferencedWorkflow, 0, len(refs))
	for _, ref := range refs {
		encoded := cicdrunv1.ReferencedWorkflow{
			Path: optionalString(strings.TrimSpace(ref.Path)),
			SHA:  optionalString(strings.TrimSpace(ref.SHA)),
			Ref:  optionalString(strings.TrimSpace(ref.Ref)),
		}
		if encoded.Path == nil && encoded.SHA == nil && encoded.Ref == nil {
			continue
		}
		out = append(out, encoded)
	}
	return out
}

// jobFact builds ci.job. Kept map-built because ci.job is intentionally
// untyped in factschema/cicdrun/v1.
func jobFact(ctx emissionContext, provider Provider, evidence Evidence, job JobEvidence) (collector.Fact, error) {
	jobID := strings.TrimSpace(job.ID)
	payload := sharedPayload(ctx, provider, strings.TrimSpace(evidence.RunID), evidence.RunAttempt)
	payload["job_id"] = jobID
	payload["job_name"] = strings.TrimSpace(job.Name)
	payload["status"] = strings.TrimSpace(job.Status)
	payload["result"] = strings.TrimSpace(job.Conclusion)
	payload["started_at"] = strings.TrimSpace(job.StartedAt)
	payload["completed_at"] = strings.TrimSpace(job.CompletedAt)
	payload["runner_labels"] = append([]string(nil), job.Labels...)
	stableKey := identity.StableID(KindJob, map[string]any{
		"job_id":      jobID,
		"run_attempt": payload["run_attempt"],
		"run_id":      payload["run_id"],
	})
	return newFact(ctx, KindJob, stableKey, jobID, payload, nil), nil
}

func stepFact(ctx emissionContext, provider Provider, evidence Evidence, job JobEvidence, step StepEvidence) (collector.Fact, error) {
	runID := strings.TrimSpace(evidence.RunID)
	attempt := defaultAttempt(evidence.RunAttempt)
	stepNumber := strings.TrimSpace(step.Number)
	jobID := strings.TrimSpace(job.ID)
	payload, err := factschema.EncodeCICDStep(cicdrunv1.Step{
		Provider:            string(provider),
		RunID:               runID,
		RunAttempt:          stringPtr(attempt),
		JobID:               stringPtr(jobID),
		StepNumber:          stringPtr(stepNumber),
		StepName:            stringPtr(strings.TrimSpace(step.Name)),
		Status:              stringPtr(strings.TrimSpace(step.Status)),
		Result:              stringPtr(strings.TrimSpace(step.Conclusion)),
		StartedAt:           stringPtr(strings.TrimSpace(step.StartedAt)),
		CompletedAt:         stringPtr(strings.TrimSpace(step.Completed)),
		ActionRef:           stringPtr(actionReference(step.Name)),
		CollectorInstanceID: stringPtr(ctx.collectorInstance),
	})
	if err != nil {
		return collector.Fact{}, err
	}
	stableKey := identity.StableID(KindStep, map[string]any{
		"job_id":      jobID,
		"run_attempt": attempt,
		"run_id":      runID,
		"step_number": stepNumber,
	})
	return newFact(ctx, KindStep, stableKey, jobID+":"+stepNumber, payload, nil), nil
}

func gitHubArtifactFact(ctx emissionContext, provider Provider, evidence Evidence, artifact ArtifactEvidence) (collector.Fact, error) {
	runID := strings.TrimSpace(evidence.RunID)
	attempt := defaultAttempt(evidence.RunAttempt)
	artifactID := strings.TrimSpace(artifact.ID)
	artifactType := strings.TrimSpace(artifact.Type)
	if artifactType == "" {
		artifactType = "generic"
	}
	redactions := urlRedaction("download_url", strings.TrimSpace(artifact.DownloadURL))
	payload, err := factschema.EncodeCICDArtifact(cicdrunv1.Artifact{
		Provider:            string(provider),
		RunID:               runID,
		RunAttempt:          stringPtr(attempt),
		ArtifactID:          stringPtr(artifactID),
		ArtifactName:        stringPtr(strings.TrimSpace(artifact.Name)),
		ArtifactType:        stringPtr(artifactType),
		ArtifactDigest:      stringPtr(strings.TrimSpace(artifact.Digest)),
		SizeBytes:           int64Ptr(artifact.SizeBytes),
		Expired:             boolPtr(artifact.Expired),
		CreatedAt:           stringPtr(strings.TrimSpace(artifact.CreatedAt)),
		ExpiresAt:           stringPtr(strings.TrimSpace(artifact.ExpiresAt)),
		DownloadURL:         stringPtr(stripSensitiveURL(artifact.DownloadURL)),
		CorrelationAnchors:  nonEmptyStrings(runID, strings.TrimSpace(artifact.Digest)),
		CollectorInstanceID: stringPtr(ctx.collectorInstance),
	})
	if err != nil {
		return collector.Fact{}, err
	}
	stableKey := identity.StableID(KindArtifact, map[string]any{
		"artifact_id": artifactID,
		"run_attempt": attempt,
		"run_id":      runID,
	})
	return newFact(ctx, KindArtifact, stableKey, artifactID, payload, redactions), nil
}

func environmentObservationFact(ctx emissionContext, provider Provider, evidence Evidence, obs EnvironmentEvidence) (collector.Fact, error) {
	runID := strings.TrimSpace(evidence.RunID)
	attempt := defaultAttempt(evidence.RunAttempt)
	jobID := strings.TrimSpace(obs.JobID)
	envName := strings.TrimSpace(obs.Environment)
	payload, err := factschema.EncodeCICDEnvironmentObservation(cicdrunv1.EnvironmentObservation{
		Provider:            string(provider),
		RunID:               runID,
		RunAttempt:          stringPtr(attempt),
		JobID:               stringPtr(jobID),
		Environment:         stringPtr(envName),
		DeploymentStatus:    stringPtr(strings.TrimSpace(obs.DeploymentStatus)),
		CollectorInstanceID: stringPtr(ctx.collectorInstance),
	})
	if err != nil {
		return collector.Fact{}, err
	}
	stableKey := identity.StableID(KindEnvironmentObservation, map[string]any{
		"environment": envName,
		"job_id":      jobID,
		"run_attempt": attempt,
		"run_id":      runID,
	})
	return newFact(ctx, KindEnvironmentObservation, stableKey, jobID+":"+envName, payload, nil), nil
}

func triggerFact(ctx emissionContext, provider Provider, evidence Evidence, trigger TriggerEvidence) (collector.Fact, error) {
	runID := strings.TrimSpace(evidence.RunID)
	attempt := defaultAttempt(evidence.RunAttempt)
	sourceRunID := strings.TrimSpace(trigger.SourceRunID)
	triggerKind := strings.TrimSpace(trigger.Kind)
	sourceProvider := strings.TrimSpace(trigger.SourceProvider)
	payload, err := factschema.EncodeCICDTriggerEdge(cicdrunv1.TriggerEdge{
		Provider:            string(provider),
		RunID:               runID,
		RunAttempt:          stringPtr(attempt),
		TriggerKind:         stringPtr(triggerKind),
		SourceProvider:      stringPtr(sourceProvider),
		SourceRunID:         stringPtr(sourceRunID),
		CollectorInstanceID: stringPtr(ctx.collectorInstance),
	})
	if err != nil {
		return collector.Fact{}, err
	}
	stableKey := identity.StableID(KindTriggerEdge, map[string]any{
		"run_attempt":     attempt,
		"run_id":          runID,
		"source_provider": sourceProvider,
		"source_run_id":   sourceRunID,
		"trigger_kind":    triggerKind,
	})
	return newFact(ctx, KindTriggerEdge, stableKey, sourceRunID, payload, nil), nil
}

func deploymentFact(ctx emissionContext, provider Provider, evidence Evidence, deployment DeploymentEvidence) (collector.Fact, error) {
	if repoURL := strings.TrimSpace(deployment.Repository.HTMLURL); repoURL != "" {
		ctx.sourceURI = repoURL
	}
	deploymentID := strings.TrimSpace(deployment.ID)
	statusID := strings.TrimSpace(deployment.StatusID)
	environmentURL := sanitizeDeploymentURL(deployment.EnvironmentURL)
	logURL := sanitizeDeploymentURL(deployment.LogURL)
	redactions := append(
		urlRedaction("environment_url", strings.TrimSpace(deployment.EnvironmentURL)),
		urlRedaction("log_url", strings.TrimSpace(deployment.LogURL))...,
	)
	canonicalRepoID := deploymentRepositoryID(ctx, provider, evidence, deployment)
	providerRepoID := deploymentProviderRepositoryID(ctx, provider, evidence, deployment)
	payload, err := factschema.EncodeCICDDeploymentEvent(cicdrunv1.DeploymentEvent{
		Provider:              string(provider),
		DeploymentID:          deploymentID,
		Environment:           strings.TrimSpace(deployment.Environment),
		SHA:                   strings.TrimSpace(deployment.SHA),
		StatusID:              optionalString(statusID),
		Ref:                   optionalString(strings.TrimSpace(deployment.Ref)),
		Task:                  optionalString(strings.TrimSpace(deployment.Task)),
		State:                 optionalString(strings.TrimSpace(deployment.State)),
		EnvironmentURL:        optionalString(environmentURL),
		LogURL:                optionalString(logURL),
		OriginalEnvironment:   optionalString(strings.TrimSpace(deployment.OriginalEnvironment)),
		Description:           optionalString(strings.TrimSpace(deployment.Description)),
		CreatedAt:             optionalString(strings.TrimSpace(deployment.CreatedAt)),
		UpdatedAt:             optionalString(strings.TrimSpace(deployment.UpdatedAt)),
		ProductionEnvironment: optionalBool(deployment.ProductionEnvironment),
		TransientEnvironment:  optionalBool(deployment.TransientEnvironment),
		RepositoryID:          optionalString(canonicalRepoID),
		ProviderRepositoryID:  optionalString(providerRepoID),
	})
	if err != nil {
		return collector.Fact{}, err
	}
	payload["collector_instance_id"] = ctx.collectorInstance
	repoName := strings.Trim(strings.TrimSpace(deployment.Repository.FullName), "/")
	if repoName == "" {
		repoName = ctx.target.Repository
	}
	stableKey := identity.StableID(KindDeploymentEvent, map[string]any{
		"provider":      string(provider),
		"scope_id":      ctx.claim.Scope.ID,
		"repository":    repoName,
		"deployment_id": deploymentID,
		"status_id":     statusID,
	})
	return newFact(ctx, KindDeploymentEvent, stableKey, deploymentID+":"+statusID, payload, redactions), nil
}
