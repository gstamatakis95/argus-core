-- The align schema: one row per candidate or decision of a learned element against a standard term. Columns are
-- the Python store's (ontosvc/align/service.py), so snapshots and history read the same.

-- +goose Up
CREATE TABLE alignments (
  tenant       text NOT NULL,
  namespace    text NOT NULL,
  id           text NOT NULL,
  element_id   text,
  element_kind text,
  vocab        text,
  term         text,
  relation     text,
  confidence   double precision,
  signals      jsonb,
  status       text,
  origin       text,
  decided_by   text,
  decided_at   text,
  note         text,
  created_at   text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX alignments_element ON alignments (tenant, namespace, element_id);
CREATE INDEX alignments_status ON alignments (tenant, namespace, status);
SELECT scope_wall('alignments');

-- +goose Down
DROP TABLE alignments;
