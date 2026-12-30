-- Documents (schema "ingest"): one row per revision of a source, what is cut from it (segments, chunks) and the values
-- that were taken out of it (pii_map), the uploads (runs), and the feed of what was put and deleted (doc_events).

-- ended_at is the earliest day on which another source ends the document, and voided says that another source takes it
-- back. Both follow from doc_cancels. What a document says about its own period is in its meta. For a revision from a
-- queue, line is the part of the queue that keeps its messages in order, and rank the place in it. A message that comes
-- after a newer one of its line changes nothing.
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
  created_at  timestamptz,
  ended_at    text,
  voided      boolean,
  line        text,
  rank        text,
  PRIMARY KEY (tenant, namespace, id),
  UNIQUE (tenant, namespace, source_ref, revision)
);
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
  started_at  timestamptz,
  finished_at timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX runs_kind ON runs (tenant, namespace, kind, started_at);
SELECT scope_wall('runs');

-- An event says enough for a reader above to follow the feed alone: which source, which revision a document replaces,
-- who did it, and whether the words must go too.
CREATE TABLE doc_events (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  seq        bigserial,
  kind       text,
  doc_id     text,
  created_at timestamptz,
  source_ref text,
  previous   text,
  purged     boolean NOT NULL DEFAULT false,
  author     text,
  author_kind text,
  PRIMARY KEY (tenant, namespace, seq)
);
SELECT scope_wall('doc_events');

-- What the newest revision of each source cancels.
CREATE TABLE doc_cancels (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  doc_id     text,
  source_ref text,
  target_ref text,
  at         text,
  void       boolean,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX doc_cancels_target ON doc_cancels (tenant, namespace, target_ref);
CREATE INDEX doc_cancels_source ON doc_cancels (tenant, namespace, source_ref);
SELECT scope_wall('doc_cancels');
