-- The rules, their versions, who did what, the runs with what each step did, and the connections to places outside.

-- +goose Up
CREATE TABLE rules (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  title      text NOT NULL,
  summary    text NOT NULL,
  state      text NOT NULL,
  note       text NOT NULL,
  version    bigint NOT NULL,
  source     text NOT NULL,
  draft      text,
  created_at timestamptz NOT NULL,
  created_by text NOT NULL,
  updated_at timestamptz NOT NULL,
  updated_by text NOT NULL,
  live_since timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('rules');

CREATE TABLE rule_versions (
  tenant       text NOT NULL,
  namespace    text NOT NULL,
  id           text NOT NULL,
  rule_id      text NOT NULL,
  version      bigint NOT NULL,
  source       text NOT NULL,
  published_at timestamptz NOT NULL,
  published_by text NOT NULL,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX rule_versions_rule ON rule_versions (tenant, namespace, rule_id, version);
SELECT scope_wall('rule_versions');

CREATE TABLE rule_events (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  id        text NOT NULL,
  subject   text NOT NULL,
  kind      text NOT NULL,
  author    text NOT NULL,
  at        timestamptz NOT NULL,
  detail    text NOT NULL,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX rule_events_subject ON rule_events (tenant, namespace, subject, at);
SELECT scope_wall('rule_events');

CREATE TABLE rule_runs (
  tenant       text NOT NULL,
  namespace    text NOT NULL,
  id           text NOT NULL,
  rule_id      text NOT NULL,
  rule_version bigint NOT NULL,
  state        text NOT NULL,
  about        text NOT NULL,
  change       jsonb,
  event        jsonb,
  turn         bigint NOT NULL,
  tries        bigint NOT NULL,
  step         text NOT NULL,
  fault        jsonb,
  due          timestamptz NOT NULL,
  begins       timestamptz NOT NULL,
  created_at   timestamptz NOT NULL,
  updated_at   timestamptz NOT NULL,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX rule_runs_rule ON rule_runs (tenant, namespace, rule_id, created_at);
CREATE INDEX rule_runs_state ON rule_runs (tenant, namespace, state, created_at);
SELECT scope_wall('rule_runs');

CREATE TABLE rule_steps (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  run_id     text NOT NULL,
  entry      jsonb NOT NULL,
  created_at timestamptz NOT NULL,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX rule_steps_run ON rule_steps (tenant, namespace, run_id, created_at);
SELECT scope_wall('rule_steps');

CREATE TABLE rule_connections (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  kind       text NOT NULL,
  url        text NOT NULL,
  tools      jsonb NOT NULL,
  secret     boolean NOT NULL,
  updated_at timestamptz NOT NULL,
  updated_by text NOT NULL,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('rule_connections');

CREATE TABLE rule_secrets (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  id        text NOT NULL,
  sealed    text NOT NULL,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('rule_secrets');

-- +goose Down
DROP TABLE rule_secrets;
DROP TABLE rule_connections;
DROP TABLE rule_steps;
DROP TABLE rule_runs;
DROP TABLE rule_events;
DROP TABLE rule_versions;
DROP TABLE rules;
