-- The knowledge schema: entities, mentions, assertions (facts) and evidence, the merges and contradiction links the
-- knowledge passes record, entity summaries and the ABox op log. Table and column names are the ones of the Python
-- store (ontosvc/store.py, resolution.py, contradiction.py, summaries.py), so snapshots and history read the same.

-- +goose Up
CREATE TABLE entities (
  tenant           text NOT NULL,
  namespace        text NOT NULL,
  id               text NOT NULL,
  class_id         text,
  name             text,
  norm             text,
  aliases          jsonb,
  status           text DEFAULT 'active',
  merged_into      text,
  origin           text,
  locked           boolean DEFAULT false,
  ontology_version text,
  created_at       text,
  valid_from       text,
  valid_to         text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX entities_class ON entities (tenant, namespace, class_id);
CREATE INDEX entities_norm ON entities (tenant, namespace, norm);
CREATE INDEX entities_lname ON entities (tenant, namespace, lower(name));
SELECT scope_wall('entities');

CREATE TABLE mentions (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  id        text NOT NULL,
  doc_id    text,
  start     bigint,
  "end"     bigint,
  text      text,
  entity_id text,
  class_id  text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX mentions_doc ON mentions (tenant, namespace, doc_id);
CREATE INDEX mentions_entity ON mentions (tenant, namespace, entity_id);
SELECT scope_wall('mentions');

CREATE TABLE assertions (
  tenant           text NOT NULL,
  namespace        text NOT NULL,
  id               text NOT NULL,
  subject_id       text,
  property_id      text,
  object_id        text,
  value            jsonb,
  value_norm       text,
  assertion_status text DEFAULT 'asserted',
  confidence       double precision,
  status           text,
  speaker          text,
  valid_from       text,
  valid_to         text,
  ontology_version text,
  origin           text,
  locked           boolean DEFAULT false,
  features         jsonb,
  run_id           text,
  created_at       text,
  merged_into      text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX assertions_subject ON assertions (tenant, namespace, subject_id);
CREATE INDEX assertions_property ON assertions (tenant, namespace, property_id);
CREATE INDEX assertions_object ON assertions (tenant, namespace, object_id);
CREATE INDEX assertions_status ON assertions (tenant, namespace, status);
SELECT scope_wall('assertions');

CREATE TABLE evidence (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  target_kind text,
  target_id   text,
  doc_id      text,
  revision    bigint,
  start       bigint,
  "end"       bigint,
  quote       text,
  speaker     text,
  context     text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX evidence_target ON evidence (tenant, namespace, target_id);
CREATE INDEX evidence_doc ON evidence (tenant, namespace, doc_id);
SELECT scope_wall('evidence');

CREATE TABLE entity_merges (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  source_id   text,
  target_id   text,
  score       double precision,
  evidence    jsonb,
  moved       jsonb,
  status      text,
  author_kind text,
  author      text,
  undone_by   text,
  undone_at   text,
  created_at  text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX entity_merges_source ON entity_merges (tenant, namespace, source_id);
CREATE INDEX entity_merges_target ON entity_merges (tenant, namespace, target_id);
CREATE INDEX entity_merges_status ON entity_merges (tenant, namespace, status);
SELECT scope_wall('entity_merges');

CREATE TABLE fact_links (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  kind        text,
  a_id        text,
  b_id        text,
  reason      text,
  detail      text,
  confidence  double precision,
  ended_at    text,
  status      text,
  author_kind text,
  author      text,
  undone_by   text,
  undone_at   text,
  created_at  text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX fact_links_kind ON fact_links (tenant, namespace, kind);
CREATE INDEX fact_links_a ON fact_links (tenant, namespace, a_id);
CREATE INDEX fact_links_b ON fact_links (tenant, namespace, b_id);
CREATE INDEX fact_links_status ON fact_links (tenant, namespace, status);
SELECT scope_wall('fact_links');

CREATE TABLE entity_summaries (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  entity_id   text,
  version     bigint,
  current     boolean,
  text        text,
  sentences   jsonb,
  proof_count bigint,
  fact_count  bigint,
  source_hash text,
  stale       boolean DEFAULT false,
  locked      boolean DEFAULT false,
  origin      text,
  author      text,
  dropped     bigint DEFAULT 0,
  created_at  text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX entity_summaries_entity ON entity_summaries (tenant, namespace, entity_id);
CREATE INDEX entity_summaries_current ON entity_summaries (tenant, namespace, current);
SELECT scope_wall('entity_summaries');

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
CREATE INDEX oplog_layer ON oplog (tenant, namespace, layer);
SELECT scope_wall('oplog');

-- +goose Down
DROP TABLE oplog;
DROP TABLE entity_summaries;
DROP TABLE fact_links;
DROP TABLE entity_merges;
DROP TABLE evidence;
DROP TABLE assertions;
DROP TABLE mentions;
DROP TABLE entities;
