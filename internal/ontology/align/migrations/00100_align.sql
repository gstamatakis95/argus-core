-- The align schema: one row per candidate or decision of a learned element against a standard term. A term has one row
-- in a slot, which is an element in a vocabulary, and a slot has one accepted term.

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
  decided_at   timestamptz,
  note         text,
  created_at   timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX alignments_status ON alignments (tenant, namespace, status);
CREATE UNIQUE INDEX alignments_term ON alignments (tenant, namespace, element_id, vocab, term);
CREATE UNIQUE INDEX alignments_accepted ON alignments (tenant, namespace, element_id, vocab)
  WHERE status = 'accepted';
SELECT scope_wall('alignments');

-- The history of what people decided on one class or property reads its versions by the element.
CREATE INDEX versions_element ON versions (tenant, namespace, kind, (data->>'element_id'))
    WHERE (data->>'element_id') IS NOT NULL;
