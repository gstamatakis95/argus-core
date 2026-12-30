-- Answer tests (schema "answertests"): datasets of questions, the runs of a dataset and one result per question of a
-- run. All of it belongs to a tenant, so every row is in the tenant's default namespace. The namespace that a run
-- tested is its column target.

CREATE TABLE datasets (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  name        text NOT NULL,
  description text,
  author_kind text,
  author      text,
  created_at  timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('datasets');

CREATE TABLE questions (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  dataset_id text NOT NULL,
  position   bigint NOT NULL,
  about      text,
  body       jsonb NOT NULL,
  created_at timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX questions_dataset ON questions (tenant, namespace, dataset_id, position);
SELECT scope_wall('questions');

CREATE TABLE runs (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  dataset_id  text NOT NULL,
  target      text NOT NULL,
  state       text NOT NULL,
  body        jsonb NOT NULL,
  created_at  timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX runs_dataset ON runs (tenant, namespace, dataset_id, created_at DESC);
CREATE INDEX runs_target ON runs (tenant, namespace, target);
SELECT scope_wall('runs');

CREATE TABLE results (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  run_id      text NOT NULL,
  question_id text NOT NULL,
  position    bigint NOT NULL,
  about       text,
  done        boolean NOT NULL,
  verdict     text,
  by_model    boolean NOT NULL,
  corrected   boolean NOT NULL,
  spend       double precision NOT NULL,
  body        jsonb NOT NULL,
  finished_at timestamptz,
  PRIMARY KEY (tenant, namespace, id),
  UNIQUE (tenant, namespace, run_id, question_id)
);
SELECT scope_wall('results');

-- Which sources the answer of a result quotes, so that its words can be erased when a source is deleted.
CREATE TABLE quotes (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  id        text NOT NULL,
  result_id text NOT NULL,
  run_id    text NOT NULL,
  target    text NOT NULL,
  doc_id    text NOT NULL,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX quotes_doc ON quotes (tenant, namespace, target, doc_id);
CREATE INDEX quotes_run ON quotes (tenant, namespace, run_id);
SELECT scope_wall('quotes');

-- The sources that were deleted from a namespace. An answer that was under way at that moment is stored without its
-- words when it quotes one of them.
CREATE TABLE removed_sources (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  target     text NOT NULL,
  doc_id     text NOT NULL,
  created_at timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX removed_sources_doc ON removed_sources (tenant, namespace, target, doc_id);
SELECT scope_wall('removed_sources');
