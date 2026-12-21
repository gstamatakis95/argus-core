-- The search schema: where the index of each tenant and namespace stands in the knowledge domain's version log.
-- The documents themselves live in the index (in process in core, OpenSearch on the platform).

-- +goose Up
CREATE TABLE index_state (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  cursor    text,
  built_at  text,
  engine    text,
  PRIMARY KEY (tenant, namespace)
);
SELECT scope_wall('index_state');

-- +goose Down
DROP TABLE index_state;
