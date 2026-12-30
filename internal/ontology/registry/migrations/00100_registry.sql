-- The registry (schema "registry"): the log of every change of the ontology (oplog), which is append-only and folds
-- into every version, and the change sets that group ops with who made them and why. Each class and property version is
-- in the store's versions table under kind 'class' or 'property'.

CREATE TABLE oplog (
  tenant       text NOT NULL,
  namespace    text NOT NULL,
  seq          bigserial,
  changeset_id text,
  op           jsonb,
  inverse      jsonb,
  author_kind  text,
  author       text,
  version      text,
  created_at   timestamptz,
  PRIMARY KEY (tenant, namespace, seq)
);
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
  created_at    timestamptz,
  decided_at    timestamptz,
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

-- Folded copies of the ontology, so that a read does not replay the op log. Every change writes the whole new ontology.
-- Of the older copies only the anchors stay, for reads of old versions and past beliefs. All of it is derived from
-- oplog: rows may be deleted at any time and are never copied with a namespace.
CREATE TABLE ontology_snapshots (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  seq        bigint NOT NULL,   -- the last op the copy covers
  format     bigint NOT NULL,   -- how the body was folded and written, other formats are ignored
  version    text NOT NULL,     -- the ontology version of that op
  stamp      text NOT NULL,     -- identifies that op, so a copy of a log since replaced is recognised
  anchor     boolean NOT NULL,  -- kept when a newer copy is written
  since      bigint NOT NULL,   -- ops since the last anchor
  holds_from text NOT NULL,     -- the copy is right for days from here ...
  holds_to   text NOT NULL,     -- ... to before here (empty: for good)
  body       text NOT NULL,     -- classes and properties as JSON, in the order they were added
  PRIMARY KEY (tenant, namespace, seq)
);
SELECT scope_wall('ontology_snapshots');
CREATE INDEX oplog_version ON oplog (tenant, namespace, version, seq);
CREATE INDEX oplog_created ON oplog (tenant, namespace, created_at, seq);
