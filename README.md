# eshu-collector-cicd-run

Your pipelines run all day, and it's easy to lose track of what actually happened. This collector reads recent GitHub Actions or GitLab CI runs (jobs, steps, artifacts, deployments) and hands Eshu a checked summary of what ran and how it ended. It only reads history. Starting, cancelling, or changing a run is never on the table.

In Eshu's context graph, this collector supplies the build-and-delivery evidence that links repositories and commits to CI/CD runs, produced artifacts, and deployments so downstream reducers can correlate end-to-end supply-chain lineage.

What you get:

- Recent workflow runs with their jobs and steps, from GitHub Actions or GitLab CI
- Artifacts and deployment outcomes, linked back to the run that produced them
- Failed builds included, with the failure recorded, so red pipelines don't vanish from the picture
- Windows cut short by a limit still commit what was fetched, flagged as partial with a warning
- Addresses and free text cleaned before anything leaves, credential-bearing ones dropped outright

```mermaid
flowchart LR
  A["GitHub Actions or GitLab CI"] --> B["This collector"] --> C["Eshu host"] --> D["Eshu core"]
```

Reach for it when Eshu needs current build and deploy activity for repositories you name, read on a schedule Eshu controls. Skip it to trigger pipelines, read run logs, or as a general GitHub or GitLab API tool.

## How Eshu runs it

The host starts the program for one claim at a time.
It sends one bounded `collector-sdk/v1alpha1` request on stdin and reads one result from stdout.
Target configuration and per-claim budgets arrive on the request when present; otherwise the activation comes from the process environment (`ESHU_COLLECTOR_INSTANCES_JSON`).
Then the host validates the result and commits it, and the collector stores nothing itself.

In other words, there's no long-running service to babysit here.
You enable it, Eshu calls it claim by claim, and each call either
comes back with checked facts or with a plain explanation of why not.
If that loop is new to you, the concepts page in the table below
walks through one claim from start to finish.

## Required permissions and least-privilege token scopes

This collector is read-only. Every provider call is an HTTP `GET` request, except `POST /app/installations/{installation_id}/access_tokens` when `auth_mode: github_app` exchanges an App JWT for a short-lived installation token. Give each credential only the minimum read scopes below:

| Provider | Auth mode | Minimum permissions (read-only where the provider offers them) | Provider API endpoints read |
| --- | --- | --- | --- |
| GitHub Actions (`github_actions`) | Fine-grained PAT (`token_env`) or GitHub App (`host_minted`, `github_app`) | `actions:read` (required), `metadata:read` (required; also covers org discovery via `organization` or `owner/*`), `deployments:read` (optional) | `/repos/{owner}/{repo}/actions/runs`, `.../jobs`, `.../artifacts`; `/orgs/{org}/repos`; `/repos/{owner}/{repo}/deployments`, `.../statuses` |
| GitHub Actions (`github_actions`) | Classic PAT (`token_env`, not recommended over fine-grained tokens or Apps) | `repo` (private repositories — grants full read+write control; use only when fine-grained tokens or Apps are unavailable) or `public_repo` (public repositories) | Same endpoints as above |
| GitLab CI (`gitlab_ci`) | Personal, project, or group access token (`token_env`, sent as `PRIVATE-TOKEN`) | `read_api` (no write `api` scope required) | `/projects/{id}/pipelines`, `.../pipelines/{pipeline_id}`, `.../jobs` |

If a GitHub credential omits `deployments:read`, the collector does not fail the claim: it still commits workflow run, job, step, and artifact facts and emits a `deployment_permission_denied` warning. Credential configuration lives in [Configuration reference](docs/reference/configuration.md#credentials). On the Eshu host side, publishing the nine `ci.*` fact kinds also requires Eshu core producer grants (see [grant.example.json](grant.example.json)).

## Documentation

Start at the [documentation index](docs/README.md) if you'd like a map, or jump straight to what you need:

| Guide | What you will find |
| --- | --- |
| [Getting started](docs/getting-started/README.md) | The fastest honest path from a fresh checkout to something working |
| [Concepts](docs/concepts/README.md) | What it collects, how a claim plays out, and a worked example from the fixtures |
| [Guides](docs/guides/README.md) | Seeding, operating, and troubleshooting, plus how releases work |
| [Configuration reference](docs/reference/configuration.md) | Every config key, credentials, and the size limits |
| [Fact kinds reference](docs/reference/facts.md) | Every fact kind it can return, mirroring the manifest |
| [Telemetry reference](docs/reference/telemetry.md) | The metrics, spans, logs, and trace propagation each claim emits |
| [Architecture](docs/architecture/README.md) | Where it sits inside Eshu, what it's made of, and the versions it pins |
| [Diagrams](docs/diagrams/README.md) | System context, claim lifecycle, and deployment, each with a text version |
| [Examples](examples/README.md) | The real sample files in this repo and what each one is for |

## Related projects

- [Eshu documentation](https://github.com/eshu-hq/eshu/blob/main/docs/public/index.md) — central documentation for Eshu, including [Start Here](https://github.com/eshu-hq/eshu/blob/main/docs/public/start-here.md), [Collector and Reducer Readiness](https://github.com/eshu-hq/eshu/blob/main/docs/public/reference/collector-reducer-readiness.md), and the [Repository Map](https://github.com/eshu-hq/eshu/blob/main/REPOSITORIES.md).
- [Eshu core](https://github.com/eshu-hq/eshu) runs this collector and owns the final say on what's stored.
- [eshu-sdk](https://github.com/eshu-hq/eshu-sdk) holds the shared collector and fact-schema modules.
- [eshu-deploy](https://github.com/eshu-hq/eshu-deploy) has deployment examples you can copy from.

## Development

Run `make ci` to run the same lint, unit test, race detector, and coverage checks that CI runs (including the offline producer-fixture conformance test). To run the offline conformance check on its own:

```bash
go test -v -count=1 -run TestProducerFixtureConformance ./...
```

To exercise one claim locally from a file, export `GITHUB_TOKEN`, set a future RFC 3339 `deadline`, and pass a full `collector-sdk/v1alpha1` request JSON on stdin:

```bash
cat <<'EOF' > request.json
{
  "protocol_version": "collector-sdk/v1alpha1",
  "claim": {
    "component_id": "dev.eshu.collector.cicd-run",
    "instance_id": "cicd-run-primary",
    "collector_kind": "ci_cd_run",
    "source_system": "ci_cd_run",
    "scope": {
      "id": "ci-cd:github-actions:octocat/hello-world",
      "kind": "ci_cd_run_scope"
    },
    "source_run_id": "run-example-1",
    "generation_id": "gen-example",
    "work_item_id": "work-example-1",
    "fencing_token": "1",
    "attempt": 1,
    "deadline": "2030-01-01T00:00:00Z",
    "config_handle": "component-config:cicd-run"
  },
  "contract": {
    "protocol_version": "collector-sdk/v1alpha1",
    "facts": [
      { "kind": "ci.pipeline_definition", "schema_versions": ["1.0.0"], "source_confidence": ["reported"] },
      { "kind": "ci.run", "schema_versions": ["1.0.0"], "source_confidence": ["reported"] },
      { "kind": "ci.job", "schema_versions": ["1.0.0"], "source_confidence": ["reported"] },
      { "kind": "ci.step", "schema_versions": ["1.0.0"], "source_confidence": ["reported"] },
      { "kind": "ci.artifact", "schema_versions": ["1.0.0"], "source_confidence": ["reported"] },
      { "kind": "ci.trigger_edge", "schema_versions": ["1.0.0"], "source_confidence": ["reported"] },
      { "kind": "ci.environment_observation", "schema_versions": ["1.0.0"], "source_confidence": ["reported"] },
      { "kind": "ci.deployment_event", "schema_versions": ["1.0.0"], "source_confidence": ["reported"] },
      { "kind": "ci.warning", "schema_versions": ["1.0.0"], "source_confidence": ["reported"] }
    ]
  },
  "config": {
    "provider": "github_actions",
    "api_base_url": "https://api.github.com",
    "repository": "octocat/hello-world",
    "allowed_repositories": ["octocat/hello-world"],
    "token_env": "GITHUB_TOKEN"
  }
}
EOF
go run ./cmd/collector < request.json > result.json
```

[CONTRIBUTING.md](CONTRIBUTING.md) covers setup in a bit more detail,
including the tools you'll want installed first.

## Contributing, security, and license

Contributions are welcome. Please read [CONTRIBUTING.md](CONTRIBUTING.md) first, and keep credentials as environment references, never inline values. Report security problems privately through [GitHub Private Vulnerability Reporting](https://github.com/eshu-hq/eshu/security/advisories/new); see the [organization security policy](https://github.com/eshu-hq/.github/blob/main/SECURITY.md). Do not open a public issue for a vulnerability. The license is MIT; see [LICENSE](LICENSE). Source files also carry SPDX MIT license headers. See [CONTRIBUTING.md](CONTRIBUTING.md) for the project rules.
