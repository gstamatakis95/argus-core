-- Live documents (schema "livedocs"): what people describe (documents), what argus wrote (texts) and how far both are
-- apart (states). Documents and texts are versioned, so a document can be read as it was on any day.

-- +goose Up
CREATE TABLE documents (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  name        text NOT NULL,
  body        jsonb NOT NULL,
  author_kind text,
  author      text,
  created_at  timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('documents');

CREATE TABLE texts (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  body       jsonb NOT NULL,
  created_at timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('texts');

-- turn names the job that may write the document now, again says that it changed meanwhile. sections holds, per section,
-- the sources that were read for it, which is what a check compares with.
CREATE TABLE states (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  status     text NOT NULL,
  since      timestamptz,
  turn       text,
  again      boolean NOT NULL,
  stale      boolean NOT NULL,
  reasons    jsonb NOT NULL,
  sections   jsonb NOT NULL,
  note       text,
  checked_at timestamptz,
  written_at timestamptz,
  spend_usd  double precision,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('states');

-- The deleted sources, so that a section that was being written when its source was deleted does not keep its words.
CREATE TABLE removed_sources (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  created_at timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('removed_sources');

-- +goose Down
DROP TABLE removed_sources;
DROP TABLE states;
DROP TABLE texts;
DROP TABLE documents;
