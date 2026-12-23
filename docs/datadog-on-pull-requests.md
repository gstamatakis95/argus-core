# Datadog on pull requests

Datadog adds two things to a pull request: comments on the lines that have a problem, and one summary of tests and coverage. It scans the code on its own machines. The tests come from the one check GitHub runs (`ci`), which sends its report when the `DD_API_KEY` secret is set, so a fork works without Datadog.

<picture>
  <source media="(max-width: 1199px)" srcset="diagrams/pull-request-phone.svg">
  <img src="diagrams/pull-request.svg" alt="What Datadog adds to a pull request">
</picture>

| What | Settings |
| --- | --- |
| Problems and secrets in the code | `code-security.datadog.yaml` |
| Dependencies with known holes or bad licences | none needed |
| Failed, flaky and new tests | service `argus-core`, the Go tests of `make check` |
| Coverage | `code-coverage.datadog.yml` |

## Setting it up, once

1. Add the GitHub secrets `DD_API_KEY` and `DD_APP_KEY`. The second key needs only the scope `code_analysis_read`.
2. Install the Datadog GitHub App on the repository. Datadog writes its comments through this app.
3. In Datadog, open Security, Code Security, Setup, and turn on Datadog-hosted scanning of this repository for code, secrets and dependencies.
4. In Datadog, turn on pull request comments for Code Security, Test Optimization and Code Coverage.

Until step 3 is done, no pull request is scanned by itself. `gh workflow run datadog.yml --ref <branch>` scans a branch on GitHub.
