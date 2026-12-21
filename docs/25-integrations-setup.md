# Setting up GitHub, AWS, Cloudflare and Datadog, AWS Organizations, the rename to argus, and keeping the repository ready to open-source

Status: plan only, 21 December 2026. Nothing has been created in any account. This doc lists, for each of the four services, what George does by hand once, what Terraform does, and where every secret lives. The hosting design it serves is [24](24-core-and-platform.md) section 6.

George's rule (21 December 2026): the GitHub repository holds all state (docs, infrastructure as code, code and the rest) and is ready to be open-sourced.

George's answers later the same day:

- **Name**: the project becomes **argus**. The old argus repository will be deleted and this one takes over its name (section 8).
- **Domain**: none for now. Use the free hostname Cloudflare generates, `<worker>.<account>.workers.dev`.
- **Datadog**: reuse argus's Datadog organisation, and as many argus components as we like.
- **AWS**: his personal account, which needs AWS Organizations set up first (section 7).
- **Licence**: Apache 2.0. The `LICENSE` file already holds the Apache 2.0 text.
- He has signed in to Cloudflare in the browser this work can use.

## 1. What "the repository holds all state" means

Everything needed to rebuild the system from nothing is in the repository, except two things that must never be in a public repository:

| In the repository | Never in the repository |
| --- | --- |
| code (`core/`, `platform/`), docs, decisions (this folder) | **secrets**: API keys, tokens, passwords, private keys |
| Terraform for every resource on AWS, Cloudflare, Datadog and GitHub | **Terraform state**: it can contain secret values (for example generated passwords or token outputs), so it lives in an encrypted, versioned S3 bucket that the bootstrap stack creates |
| Helm chart and kind config for local runs, `wrangler.jsonc` | account ids, the domain and the region, which are git-ignored `*.tfvars`, with `*.tfvars.example` committed |
| `.env.example`, `*.tfvars.example`, runbooks for every manual step | customer data; only public data (Wikipedia, Wikidata) and synthetic fixtures |
| CI workflows, Datadog monitors and dashboards as code | |

Rebuilding from nothing therefore means: clone, fill in the example files, set the secrets listed in section 6, run the bootstrap once, then let CI apply the rest.

## 2. Who does what, in order

```mermaid
sequenceDiagram
  autonumber
  participant G as George (once, by hand)
  participant GH as GitHub
  participant AWS as AWS
  participant CF as Cloudflare
  participant DD as Datadog
  participant TF as Terraform in CI
  G->>AWS: Organizations, Identity Center, org stack (section 7),<br/>Bedrock model access for Claude
  G->>CF: Workers Paid plan, R2 on (no zone yet: workers.dev),<br/>Zero Trust team name, two API tokens
  G->>DD: reuse the argus org (EU),<br/>new keys under argus-dev
  G->>GH: environment "prod" with George as reviewer,<br/>environment secrets (section 6), branch protection
  G->>AWS: run the bootstrap stack from his machine
  AWS-->>GH: OIDC provider and roles exist
  TF->>AWS: aws stack: VPC, RDS, OpenSearch, k3s node, S3, Secrets Manager
  TF->>CF: cloudflare stack: DNS, WAF, Access, Tunnel, R2, Queues, Logpush
  TF->>DD: datadog stack: AWS and Cloudflare integrations, monitors, RUM
  TF->>CF: wrangler deploy of the edge Worker and its secrets
  G->>AWS: put runtime secret values in Secrets Manager (section 6)
```

## 3. Per service

### GitHub

| Step | Who | Notes |
| --- | --- | --- |
| Environment `prod`, required reviewer George, deployments from `main` only | George by hand (or the bootstrap stack with the `integrations/github` provider and a short-lived token he creates) | the AWS deploy role trusts only this environment |
| Environment secrets: Cloudflare tokens, Datadog keys (section 6) | George by hand | environment secrets are not given to pull requests from forks |
| Repository variables: AWS account id, region, the role ARNs printed by the bootstrap | George by hand | not secret, but kept out of the code so forks can use their own |
| Branch protection on `main`: CI required, no force pushes | George by hand or bootstrap | already the practice |
| Secret scanning and push protection, Dependabot alerts and updates, private vulnerability reporting | George by hand (repository settings) | free for public repositories |
| Workflows: CI (exists), `plan` on pull requests, `apply` on `main` behind `prod`, `wrangler deploy` | code in `.github/workflows/` | actions pinned by commit SHA (argus's pin check, [24](24-core-and-platform.md) section 2a) |

### AWS

| Step | Who | Notes |
| --- | --- | --- |
| AWS Organizations from his personal account, a member account for the demo, IAM Identity Center, SCPs | George by hand once, then the `org` Terraform stack (section 7) | keeps the demo away from his personal resources |
| Bedrock model access for the Claude models in the chosen region | George by hand (Bedrock console) | needed before the first extraction call |
| **Bootstrap stack** (in the demo member account): state bucket (versioned, encrypted, blocks public access), GitHub OIDC provider, roles `plan` (read-only) and `deploy` (with a permission boundary), Claude's role (same boundary), Budget alert at $150, CloudTrail, IAM Access Analyzer | Terraform, run once by George | prints the role ARNs for the GitHub variables |
| **aws stack**: VPC with private subnets and VPC endpoints, RDS for PostgreSQL, OpenSearch Service, the k3s node with its instance role and SSM, S3 for OpenSearch snapshots, empty Secrets Manager entries, Bedrock permissions on the node role, the IAM role that Datadog's AWS integration assumes | Terraform in CI | secret values are filled in afterwards (section 6), never by Terraform from the repository |

### Cloudflare

| Step | Who | Notes |
| --- | --- | --- |
| Workers Paid plan ($5 a month) | George by hand | Durable Objects and Queues need it |
| **No zone for now** (George: use the free generated hostname). The edge Worker is served on `workers.dev`; Access is turned on for the `workers.dev` route; the Worker reaches the AWS node through a **Workers VPC binding to the Tunnel**, which needs no zone. WAF custom rules, zone Logpush datasets and zone metrics wait until a domain is added; the Worker's own rate limits cover the gap | Terraform | when a domain is added, the zone, DNS records, WAF rules and zone Logpush jobs are switched on by a variable, with no redesign |
| Turn on R2 and set the Zero Trust team name, with GitHub or Google as the identity provider for Access | George by hand | both are one-time dashboard steps |
| Two API tokens: **read** (plans) and **edit** (applies), scoped to Workers, Durable Objects, Queues, R2, Access, Tunnel, Turnstile, AI Gateway and Logpush on this account | George by hand | a token that can create tokens is not used, so a leaked token cannot mint others |
| A third token for the worker's queue pull consumer (Queues read and write only) | George by hand | stored in Secrets Manager |
| **cloudflare stack**: DNS records, WAF and rate-limit rules, Access applications and policies (admin, reviewers, MCP), the Turnstile widget, the Tunnel and its routes, R2 buckets, Queues, AI Gateway, Logpush jobs to Datadog | Terraform in CI | starts from argus's `infra/cloudflare/terraform` ([24](24-core-and-platform.md) section 2a) |
| The edge Worker, its Durable Objects and Worker secrets | `wrangler deploy` in the same CI job | Worker secrets come from GitHub environment secrets |
| Removing argus from Cloudflare | a separate thread | names of Workers, buckets and queues must not clash with argus's while both exist |

### Datadog

| Step | Who | Notes |
| --- | --- | --- |
| **Reuse argus's organisation** (George, 21 December): EU site `datadoghq.eu`, service account `argus-dev` | decided | argus's monitors, dashboards, keys and RUM apps are retired by the argus decommission thread, or adopted into the new state where the name fits (argus's `adopt.tf` pattern) |
| The service account `argus-dev` exists; new API and application keys for this project, made under it | George by hand, or Terraform with an access token | the old argus keys are revoked by the decommission thread |
| **datadog stack**: the AWS integration (with the IAM role from the aws stack and its external id), the Cloudflare integration, log pipelines and indexes, monitors and SLOs, dashboards, Synthetics, the RUM application, LLM Observability settings | Terraform in CI | starts from argus's `infra/datadog/terraform`; the Cloudflare integration needs its own read-only Cloudflare token |
| The Datadog Agent on the k3s node | Helm (Datadog Operator) from the platform chart | reads its API key from a Kubernetes secret synced from Secrets Manager |
| CI Visibility for the GitHub workflows | a workflow step with the API key secret | |

### Datadog integrations carried over from argus

George asked (21 December 2026) to carry over at least the Datadog integrations argus had, where they make sense, and said Datadog access is essentially unlimited. argus documents a dozen of them (`docs/datadog/` and `infra/datadog/terraform/` in argus, provider DataDog/datadog 4.30.0). argus reports to the **EU site (`datadoghq.eu`)**, so that is the default here too, unless George says otherwise.

| argus integration | Here | How |
| --- | --- | --- |
| **Cloudflare integration** (`datadog_integration_cloudflare_account`, Workers request, error, CPU and wall-time metrics), with a read-only token made by Terraform (`argus-datadog-cloudflare`) | **keep**; add zone, DNS and WAF metrics once there is a domain (none yet, like argus) | datadog stack; the token is made by the cloudflare stack and passed through state, so no person handles it |
| **Workers Logpush** (`workers_trace_events` to the EU logs intake, one job per environment) | **keep**; HTTP request and firewall event datasets follow once there is a zone | cloudflare stack, `cloudflare_logpush_job` |
| **Cloudflare platform metrics collector** (`argus.cf.*`: R2, Durable Objects, Queues, AI Gateway, KV and Logpush health from Cloudflare's GraphQL analytics, run on a cron Worker) | **keep**, cut to what we use (R2, Durable Objects, Queues, AI Gateway) | copied from argus `apps/gateway/src/cfmetrics/` into `platform/edge/` |
| **OTLP telemetry** (traces, metrics, logs from the services and the Worker) | **adapt**: `ddtrace` in the Python app through the Agent; the Worker sends traces to the OTLP intake | APM, profiling and logs on the k3s node |
| **LLM Observability** with three custom evaluations | **keep and extend**: every Claude call, plus our eval gates (precision, ECE) as custom evaluations | `DD_LLMOBS_ENABLED`; evaluations submitted from the eval runs |
| **RUM and Session Replay** (`datadog_rum_application`, inputs masked), Product Analytics funnels | **keep** for the workbench | datadog stack; the RUM client token is public by design and goes in the Worker's config |
| **Synthetics** (`/healthz` and browser journeys that select by test id, behind Access) | **keep**: API health, the search box, a past read, the timeline | datadog stack, with an Access service token |
| **Monitors (35), SLOs (4), one dashboard set, log indexes and pipelines, log- and span-based metrics, metric metadata** | **adapt**: our own monitors (API latency and errors, relay lag W9, stream gaps and freshness W5 and W6, LLM spend W7, RDS, OpenSearch health); Argus's Lance and ingest dashboards dropped | datadog stack, HCL only, with argus's offline guard (`make datadog-check`) |
| **CI Visibility and Test Optimization** (JUnit from CI, its own API key `argus-ci`), **DORA** deployment events | **keep** | datadog stack makes the CI key; GitHub workflows upload |
| **Source Code Integration** (full commit SHA and repository URL on every signal) | **keep**; links work once the repository is public | `DD_GIT_COMMIT_SHA` and `DD_GIT_REPOSITORY_URL` set at build |
| **Software Catalog** (a system and its services) | **keep**: system `ontology-1`, services api, worker, relay, edge | datadog stack |
| **Code Security** (CycloneDX SBOM upload) | **keep**, and add Datadog's dependency scanning for the Python and TypeScript lockfiles | CI step |
| **Alert webhook** (alerts written back as logs) | **keep** | datadog stack |
| **Profiler** (ddprof in the Rust images) | **adapt**: the Python profiler in `ddtrace` | `DD_PROFILING_ENABLED` |
| **Jobs Monitoring** (OpenLineage runs of maintenance jobs) | **drop for now**: we have no batch jobs (George, 21 December) | |
| **Datadog MCP server** (read-only, for diagnostics from Claude Code) | **keep** | configured on the developer's machine, not in the repository |
| **Local loop** (`env:local` through a local Agent, its own local Terraform state) | **keep** | `make up` with a key set reports as `env:local`; off by default |

New, because we now have AWS, which argus did not: the **AWS integration** (CloudWatch metrics for RDS, OpenSearch, EC2, S3 and Bedrock, plus AWS resource inventory), **Database Monitoring** on RDS, the **OpenSearch** Agent check, and **Cloud Security** misconfiguration findings on both accounts.

## 4. How the integrations connect

```mermaid
flowchart LR
  subgraph GH["GitHub"]
    ENV["environment prod<br/>(secrets, approval)"]
    WF["workflows: CI, plan, apply,<br/>wrangler deploy"]
  end
  subgraph AWS["AWS"]
    OIDC["OIDC provider + roles"]
    SM["Secrets Manager"]
    NODE["k3s node<br/>app, Agent, cloudflared"]
    DDR["IAM role for Datadog"]
  end
  subgraph CF["Cloudflare"]
    WK["edge Worker, DOs"]
    Q[["Queues"]]
    TUN["Tunnel"]
    LP["Logpush"]
  end
  subgraph DD["Datadog"]
    INT["AWS and Cloudflare<br/>integrations"]
    IN["APM, logs, LLM Obs, RUM"]
  end
  WF -- "OIDC" --> OIDC
  ENV -- "CF token, DD keys" --> WF
  WF -- "API token" --> CF
  WF -- "API + app key" --> DD
  NODE -- "reads at start" --> SM
  NODE -- "outbound only" --> TUN --> WK
  NODE -- "pull token" --> Q
  NODE -- "Agent" --> IN
  LP --> IN
  INT -- "assumes" --> DDR
```

## 5. Ready to open-source

| Item | State today | Action |
| --- | --- | --- |
| `LICENSE` | Apache 2.0 (George, 21 December) | done; add a `NOTICE` file once code is borrowed from argus (also Apache 2.0, same author) |
| `SECURITY.md` with a private reporting route | missing | add; turn on GitHub private vulnerability reporting |
| `CONTRIBUTING.md`, code of conduct | missing | add short versions |
| Secrets in history | not scanned | run `gitleaks detect` over the whole history; rotate anything found, then rewrite history only if needed |
| Customer or personal data | the evals use synthetic and public data | check `data/`, `eval_results/` and the docs once more before going public |
| Personal details in docs | docs quote George by first name | George to confirm he is happy with that before going public |
| Example config | `.env.example` and `*.tfvars.example` to be added with the platform | add with M3 and M6 of [24](24-core-and-platform.md) |
| CI on forks | the current CI needs no secrets | keep it that way: fork PRs run tests and evals with no secrets, and plans only run on branches in this repository |

## 6. Every secret, and where it lives

| Secret | Created by | Stored in | Used by |
| --- | --- | --- | --- |
| Cloudflare read token | George | GitHub environment secret (and a repository secret for plans on branches) | Terraform plan |
| Cloudflare edit token | George | GitHub environment secret `prod` | Terraform apply, `wrangler deploy` |
| Cloudflare queue pull token | George | AWS Secrets Manager | the worker on the k3s node |
| Cloudflare token for the Datadog integration (read-only analytics) | George | GitHub environment secret `prod` | the datadog stack |
| Datadog API key and app key | George (service account) | GitHub environment secret `prod`; the API key also in Secrets Manager | Terraform, CI Visibility, the Agent, Logpush |
| Tunnel token | Terraform (cloudflare stack) | written straight to Secrets Manager by the apply job | `cloudflared` on the node |
| RDS master password | RDS (managed secret) | Secrets Manager, rotated by RDS | the app, through the node role |
| Wikimedia OAuth token and contact address | George | Secrets Manager and a Worker secret | the tap |
| Anthropic key | not used in production (Bedrock through the node role); optional for the lab | the developer's own environment | the lab only |
| Edge-to-origin shared secret (or Access service token) | Terraform | Worker secret and Secrets Manager | the edge Worker and the app |

No secret is ever written to a file in the repository, printed in a workflow log, or passed as a Terraform variable from a committed file.

## 7. AWS Organizations, starting from George's personal account

George's personal account becomes the **management account** of a new AWS Organization. Nothing of this project runs in it: it only holds the organisation, IAM Identity Center, billing and the organisation-wide trail. The demo runs in a **member account** created by the organisation, so it gets its own bill, its own limits and its own blast radius, and George's personal resources stay where they are.

```mermaid
flowchart TB
  MA["Management account<br/>(George's personal account)<br/>Organizations, IAM Identity Center,<br/>consolidated billing, org CloudTrail"]
  MA --> R["Root"]
  R --> SEC["OU Security"]
  R --> WL["OU Workloads"]
  R --> SB["OU Sandbox (later)"]
  SEC --> LOG["account argus-log-archive<br/>CloudTrail and Config logs<br/>(optional for the demo)"]
  WL --> DEV["account argus-dev<br/>the demo: Terraform state,<br/>VPC, RDS, OpenSearch, k3s, Bedrock"]
  WL --> PROD["account argus-prod<br/>(later, same stacks)"]
  SCP["SCPs on Workloads"] -.-> WL
```

| Step | Who | What |
| --- | --- | --- |
| 1 | George, console, once | Turn on AWS Organizations in the personal account (all features). Make sure root has MFA and no access keys. |
| 2 | George, console, once | Turn on IAM Identity Center (in the home region) with its built-in directory, create his user with MFA, and give himself `AdministratorAccess` on the management account. From now on he signs in through Identity Center, not as root. |
| 3 | George, from his machine, once | Run the **`org` stack** (`platform/deploy/terraform/org/`) with his Identity Center session. It creates the OUs, the member account `argus-dev` (and later `argus-prod`), the SCPs, the permission sets, the organisation trail, and a Budget per account. |
| 4 | George, from his machine, once | Run the **bootstrap stack** in `argus-dev` through the organisation's `OrganizationAccountAccessRole`. From then on CI applies everything else. |
| 5 | George, console | Turn on Bedrock model access for the Claude models in `argus-dev`. |

Permission sets in IAM Identity Center:

| Permission set | Who | Accounts |
| --- | --- | --- |
| `Admin` | George | all, for break-glass |
| `Developer` (power user with a permission boundary) | Claude, when George grants access | `argus-dev` |
| `ReadOnly` | Claude, for investigation | all workload accounts |

The GitHub roles (OIDC) live inside `argus-dev` and are made by the bootstrap stack. They are not Identity Center users.

Service control policies on the Workloads OU:

- deny leaving the organisation;
- deny actions by the root user of member accounts;
- deny creating IAM users and access keys (people use Identity Center, CI uses OIDC);
- deny stopping or deleting CloudTrail, GuardDuty and Config;
- allow only the chosen region (default `eu-central-1`, Frankfurt: near Athens and the Datadog EU site; one Terraform variable, `aws_region`), plus `us-east-1` for global services;
- deny turning off default EBS and S3 encryption.

Costs: Organizations, IAM Identity Center and SCPs are free. An organisation trail stored in S3 costs cents a month at this size. GuardDuty is optional, at a few dollars a month for one small account.

## 8. Renaming the project to argus

George's goal: delete the old argus repository and give this project its name. In order:

| Step | Who | What | Notes |
| --- | --- | --- | --- |
| 1 | the argus decommission thread | take argus off Cloudflare and retire its Datadog monitors, keys and RUM apps | already running |
| 2 | Claude | copy what we borrow from argus (doc 24 section 2a) into `platform/` | before the old repository goes away |
| 3 | George | archive `gstamatakis95/argus`, then delete it once nothing points at it | deleting frees the name |
| 4 | George, or Claude with his go-ahead | rename `gstamatakis95/ontology-1` to `gstamatakis95/argus` | GitHub redirects the old URL, clones and API calls, as long as no new repository takes the name `ontology-1` |
| 5 | Claude | rename in code: packages `ontosvc` to `argus` and `ontoplatform` to `argus_platform`, the CLI `ontosvc` to `argus`, environment variables `ONTOSVC_*` to `ARGUS_*` (the old names read for one release, with a warning), Datadog `service` and `system` tags, Terraform resource names | one PR; breaking changes are acceptable (George) |
| 6 | Claude | update the GitHub OIDC trust (`repo:gstamatakis95/argus:environment:prod`) and the Datadog Source Code Integration | the OIDC subject contains the repository name, so CI deploys fail until this is changed |

The renames in step 5 come after the platform exists (step M3 of [24](24-core-and-platform.md)), so the code moves only once. Until then the docs say "argus (this repository, today ontology-1)".

## 9. Open questions for George

1. Do you want the optional `argus-log-archive` account and GuardDuty now, or after the demo works?

## Sources

- argus repository, read 21 December 2026: `docs/datadog/README.md` and its pages, `infra/datadog/terraform/` (`cloudflare.tf`, `ci.tf`, `alerts.tf`, `rum.tf`, `synthetics.tf`), `infra/cloudflare/terraform/logpush.tf`, `apps/gateway/src/cfmetrics/`.
- Cloudflare: [Workers VPC](https://developers.cloudflare.com/workers-vpc), [VPC Services](https://developers.cloudflare.com/workers-vpc/configuration/vpc-services), [VPC Networks beta](https://developers.cloudflare.com/changelog/post/2026-04-14-vpc-networks/), [Queues pull consumers](https://developers.cloudflare.com/queues/configuration/pull-consumers/), [Logpush to Datadog](https://developers.cloudflare.com/logs/get-started/enable-destinations/datadog/).
- Datadog: [Cloudflare integration](https://docs.datadoghq.com/integrations/cloudflare), [LLM Observability auto-instrumentation](https://docs.datadoghq.com/llm_observability/instrumentation/auto_instrumentation/).
