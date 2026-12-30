# Security Policy

## Supported Versions

Security fixes target the latest tagged release and `main`.

| Version | Supported |
| ------- | --------- |
| Latest  | Yes       |
| Older   | No        |

## Reporting a Vulnerability

Do not open a public GitHub issue for security problems.

1. Use [GitHub private vulnerability reporting](https://github.com/eshu-hq/eshu-collector-cicd-run/security/advisories/new) or follow the [organization security policy](https://github.com/eshu-hq/.github/blob/main/SECURITY.md).
2. Include impact, reproduction steps, affected components, and any suggested mitigation.

## Security Expectations for `eshu-collector-cicd-run`

- Provider tokens are referenced by `*_env` names (or minted per claim by
  the host under `host_minted` mode), never passed inline or on argv, and
  never logged.
- Credential values are never echoed in errors, logs, or status output.
- Never commit credentials, tokens, or private keys to the repository or tests.
