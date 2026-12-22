-- The reasoner's table (schema "reasoner"): the statements people and agents added beside the ontology. A row is never
-- changed except to say when it was retracted, so what was known at any earlier moment can be read back.

-- +goose Up
CREATE TABLE statements (
  tenant        text NOT NULL,
  namespace     text NOT NULL,
  id            text NOT NULL,
  seq           bigserial,
  body          jsonb NOT NULL,
  valid_from    timestamptz,
  valid_to      timestamptz,
  recorded_at   timestamptz NOT NULL DEFAULT now(),
  retracted_at  timestamptz,
  author_kind   text,
  author        text,
  retracted_by  text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX statements_live ON statements (tenant, namespace, seq) WHERE retracted_at IS NULL;
SELECT scope_wall('statements');

-- +goose Down
DROP TABLE statements;
