-- The extraction schema: the runs of discovery and population (kind, state, parameters, stats, error) and what a
-- population run read that the ontology has no class or property for.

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
CREATE INDEX runs_started ON runs (tenant, namespace, started_at);
SELECT scope_wall('runs');

CREATE TABLE unmapped (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  id        text NOT NULL,
  doc_id    text,
  kind      text,
  label     text,
  context   text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX unmapped_label ON unmapped (tenant, namespace, label);
SELECT scope_wall('unmapped');

-- What the knowledge layer remembers of the documents it reads: which text it saw (stamp), whether population read it,
-- how far the reading got, and what a deletion settled. The documents themselves live in the document store. Those that
-- wait to be read are looked up by their state each time that store is followed.
CREATE TABLE doc_reads (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  source_ref text,
  stamp      text,
  extracted  text,
  state      text,
  stage      text,
  note       text,
  error      text,
  stats      jsonb,
  updated_at timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('doc_reads');
CREATE INDEX doc_reads_state ON doc_reads (tenant, namespace, state);
