-- Knowledge (schema "knowledge"): the entities with where they are named (mentions), the facts (assertions) with their
-- quotes (evidence), which entities were merged and which fact ended which other one, the summaries, and the log of
-- every change (oplog).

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
  created_at       timestamptz,
  valid_from       timestamptz,
  valid_to         timestamptz,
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
  valid_from       timestamptz,
  valid_to         timestamptz,
  ontology_version text,
  origin           text,
  locked           boolean DEFAULT false,
  features         jsonb,
  run_id           text,
  created_at       timestamptz,
  merged_into      text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX assertions_subject ON assertions (tenant, namespace, subject_id);
CREATE INDEX assertions_property ON assertions (tenant, namespace, property_id);
CREATE INDEX assertions_object ON assertions (tenant, namespace, object_id);
CREATE INDEX assertions_status ON assertions (tenant, namespace, status);
SELECT scope_wall('assertions');

-- says_from and says_to are the start and the end that the quote itself states, empty where it states none and the fact
-- takes the period of the document. dated is null for a quote that was read before this was kept.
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
  says_from   text,
  says_to     text,
  dated       boolean,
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
  undone_at   timestamptz,
  created_at  timestamptz,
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
  ended_at    timestamptz,
  status      text,
  author_kind text,
  author      text,
  undone_by   text,
  undone_at   timestamptz,
  created_at  timestamptz,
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
  created_at  timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX entity_summaries_entity ON entity_summaries (tenant, namespace, entity_id);
CREATE INDEX entity_summaries_current ON entity_summaries (tenant, namespace, current);
SELECT scope_wall('entity_summaries');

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
SELECT scope_wall('oplog');

-- What a save needs to match a change against the rules: a copy of the published rules, and the matches it found. A
-- match is written in the transaction of the change and is gone once the rules service has taken it.
CREATE TABLE rule_sets (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  id        text NOT NULL,
  revision  bigint NOT NULL,
  defs      jsonb,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('rule_sets');

CREATE TABLE rule_matches (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  rule_id    text NOT NULL,
  rule_version bigint NOT NULL,
  change     jsonb NOT NULL,
  fault      text,
  due        timestamptz NOT NULL,
  created_at timestamptz NOT NULL,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('rule_matches');

-- What each fold of duplicate facts did to the facts in it, in the order they were made. Undoing an entity merge takes
-- apart every fold across the line between the two entities, also one that the duplicate pass made later.
CREATE TABLE fact_folds (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  seq         bigserial,
  survivor_id text,
  undo        jsonb,
  created_at  timestamptz,
  PRIMARY KEY (tenant, namespace, seq)
);
CREATE INDEX fact_folds_survivor_id ON fact_folds (tenant, namespace, survivor_id);
SELECT scope_wall('fact_folds');

-- Reads of the past by the thing a fact is about, and of the quotes of a fact, go to their versions instead of
-- rebuilding every fact of the namespace.
CREATE INDEX versions_subject ON versions (tenant, namespace, kind, (data->>'subject_id'))
    WHERE (data->>'subject_id') IS NOT NULL;
CREATE INDEX versions_object ON versions (tenant, namespace, kind, (data->>'object_id'))
    WHERE (data->>'object_id') IS NOT NULL;
CREATE INDEX versions_target ON versions (tenant, namespace, kind, (data->>'target_id'))
    WHERE (data->>'target_id') IS NOT NULL;
