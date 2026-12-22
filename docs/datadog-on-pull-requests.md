# Datadog on pull requests

Datadog reviews every pull request: it comments on the lines that have a problem and adds one summary of tests and coverage. The workflow is `.github/workflows/datadog.yml`. It runs only when the `DD_API_KEY` secret is set, so a fork works without Datadog, and the checks in `ci` never depend on it.

![What Datadog adds to a pull request](diagrams/pull-request.svg)

| What | Settings |
| --- | --- |
| Problems and secrets in the code | `static-analysis.datadog.yml` |
| Dependencies with known holes or bad licences | none needed |
| Failed, flaky and new tests | service `argus-core`, the whole Go suite on Postgres |
| Coverage | `code-coverage.datadog.yml` |

## Setting it up, once

1. Add the GitHub secrets `DD_API_KEY` and `DD_APP_KEY`. The second key needs only the scope `code_analysis_read`.
2. Install the Datadog GitHub App on the repository. Datadog writes its comments through this app.
3. In Datadog, turn on pull request comments for Code Security, Test Optimization and Code Coverage.
