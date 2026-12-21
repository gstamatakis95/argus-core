-- The extraction schema: the runs of discovery and population (kind, state, parameters, stats, error) and what a
-- population run read that the ontology has no class or property for. Table and column names are the ones of the
-- Python store (ontosvc/store.py).

-- +goose Up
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

-- +goose Down
DROP TABLE unmapped;
DROP TABLE runs;
