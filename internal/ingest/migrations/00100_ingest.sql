-- The ingest schema: documents (one row per revision of a source), their segments, chunks and PII map, the
-- uploads (runs of kind upload, as in the Python store) and the feed of document events Watch reads. Table and
-- column names are the ones of the Python store (ontosvc/store.py), so snapshots and history read the same.

-- +goose Up
CREATE TABLE documents (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  source_type text,
  source_ref  text,
  title       text,
  revision    bigint DEFAULT 1,
  body        text,
  meta        jsonb,
  status      text DEFAULT 'chunked',
  created_at  text,
  PRIMARY KEY (tenant, namespace, id),
  UNIQUE (tenant, namespace, source_ref, revision)
);
CREATE INDEX documents_ref ON documents (tenant, namespace, source_ref);
SELECT scope_wall('documents');

CREATE TABLE segments (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  id        text NOT NULL,
  doc_id    text,
  idx       bigint,
  start     bigint,
  "end"     bigint,
  kind      text,
  speaker   text,
  role      text,
  heading   text,
  t_start   text,
  meta      jsonb,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX segments_doc ON segments (tenant, namespace, doc_id);
SELECT scope_wall('segments');

CREATE TABLE chunks (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  id        text NOT NULL,
  doc_id    text,
  idx       bigint,
  start     bigint,
  "end"     bigint,
  text      text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX chunks_doc ON chunks (tenant, namespace, doc_id);
SELECT scope_wall('chunks');

CREATE TABLE pii_map (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  id        text NOT NULL,
  doc_id    text,
  token     text,
  original  text,
  kind      text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX pii_map_doc ON pii_map (tenant, namespace, doc_id);
SELECT scope_wall('pii_map');

CREATE TABLE runs (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  kind        text,
  status      text,
  params      jsonb,
  stats       jsonb,
  error       text,
  started_at  text,
  finished_at text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX runs_kind ON runs (tenant, namespace, kind, started_at);
SELECT scope_wall('runs');

CREATE TABLE doc_events (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  seq        bigserial,
  kind       text,
  doc_id     text,
  created_at text,
  PRIMARY KEY (tenant, namespace, seq)
);
SELECT scope_wall('doc_events');

-- +goose Down
DROP TABLE doc_events;
DROP TABLE runs;
DROP TABLE pii_map;
DROP TABLE chunks;
DROP TABLE segments;
DROP TABLE documents;
