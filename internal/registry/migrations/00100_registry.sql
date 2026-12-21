-- The registry's tables (schema "registry"): the TBox op log, which is append-only and folds into every version,
-- and the change sets that group ops with who made them and why. Each class and property version is in the
-- store's versions table under kind 'class' or 'property'.

-- +goose Up
CREATE TABLE oplog (
  tenant       text NOT NULL,
  namespace    text NOT NULL,
  seq          bigserial,
  layer        text,
  changeset_id text,
  op           jsonb,
  inverse      jsonb,
  author_kind  text,
  author       text,
  version      text,
  created_at   text,
  PRIMARY KEY (tenant, namespace, seq)
);
CREATE INDEX oplog_layer ON oplog (tenant, namespace, layer, seq);
CREATE INDEX oplog_changeset ON oplog (tenant, namespace, changeset_id);
SELECT scope_wall('oplog');

CREATE TABLE change_sets (
  tenant        text NOT NULL,
  namespace     text NOT NULL,
  id            text NOT NULL,
  status        text,
  kind          text,
  author        text,
  base_version  text,
  version_after text,
  rationale     text,
  run_id        text,
  stats         jsonb,
  created_at    text,
  decided_at    text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX change_sets_status ON change_sets (tenant, namespace, status);
SELECT scope_wall('change_sets');

CREATE TABLE change_ops (
  tenant       text NOT NULL,
  namespace    text NOT NULL,
  id           text NOT NULL,
  changeset_id text,
  idx          bigint,
  op           jsonb,
  status       text,
  confidence   double precision,
  support      bigint,
  evidence     jsonb,
  reason       text,
  note         text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX change_ops_changeset ON change_ops (tenant, namespace, changeset_id);
SELECT scope_wall('change_ops');

-- +goose Down
DROP TABLE change_ops;
DROP TABLE change_sets;
DROP TABLE oplog;
