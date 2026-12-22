-- What each fold of duplicate facts did to the facts in it, in the order they were made. Undoing an entity merge takes
-- apart every fold across the line between the two entities, also one that the duplicate pass made later.

-- +goose Up
CREATE TABLE fact_folds (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  seq         bigserial,
  survivor_id text,
  undo        jsonb,
  created_at  timestamptz,
  PRIMARY KEY (tenant, namespace, seq)
);
CREATE INDEX fact_folds_survivor_id ON fact_folds (tenant, namespace, survivor_id);
SELECT scope_wall('fact_folds');

-- +goose Down
DROP TABLE fact_folds;
