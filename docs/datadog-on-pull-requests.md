# Datadog on pull requests

Every pull request gets Datadog's review comments: Code Security violations on the lines that changed, and one summary
comment with the test results and coverage. The workflow is `.github/workflows/datadog.yml`; the platform repository
runs the same workflow.

[![Diagram: what Datadog does on a pull request](diagrams/datadog-on-pull-requests/01-flow.svg)](diagrams/datadog-on-pull-requests/01-flow.d2)

| Datadog product | What runs in CI | What appears on the PR |
| --- | --- | --- |
| Code Security: static analysis and secrets | `DataDog/datadog-static-analyzer-github-action`, diff-aware, rulesets in `static-analysis.datadog.yml` | a review comment on each violating line, with a suggested fix where the rule has one |
| Code Security: Software Composition Analysis | `DataDog/datadog-sca-github-action` | comments on vulnerable or badly licensed dependencies |
| Test Optimization | `gotestsum` on Postgres, then `datadog-ci junit upload` (`DD_ENV=ci`, service `argus-core`) | failed, flaky and new tests in the summary comment |
| Code Coverage | `go test -coverprofile` then `datadog-ci coverage upload --upload-git-diff` (`code-coverage.datadog.yml`) | total and patch coverage in the summary comment |

## It is opt-in

With no `DD_API_KEY` secret (forks, or anyone without Datadog) every step is skipped and the job
passes. The regular `ci` workflow never depends on Datadog.

## What it needs once

- **GitHub secrets** `DD_API_KEY` and `DD_APP_KEY` on the repository. The values live in 1Password, vault `argus`,
  items `datadog/api-key` and `datadog/app-key` (read them with `op item get "datadog/api-key" --vault argus --fields credential --reveal`: an `op://` reference cannot name an item whose title contains a slash). The application key needs the
  `code_analysis_read` scope only.
- **The Datadog GitHub App** installed on the repository with *Pull requests: write*, *Checks: write*, *Contents: read*
  and the pull request webhooks (Datadog's default installation has all of them). Datadog posts the comments through
  this app, not through the workflow's token.
- **PR comments switched on** in Datadog: Code Security, Settings, Repository settings (PR comments for static analysis
  and SCA), and Test Optimization and Code Coverage settings (GitHub comments).

What was verified: the workflow's YAML, the pinned action SHAs (`git ls-remote`), and that `datadog-ci@6.0.0 coverage
upload` accepts these flags. Not yet run against Datadog: nothing reaches it until the two secrets exist.
