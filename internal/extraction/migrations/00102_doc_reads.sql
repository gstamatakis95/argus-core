-- What the knowledge layer remembers of the documents it reads: which text it saw (stamp), whether population read it,
-- how far the reading got, and what a deletion settled. The documents themselves live in the document store.

-- +goose Up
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

-- +goose Down
DROP TABLE doc_reads;
