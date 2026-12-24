-- The name of this database's documents in a search index outside of it, made once. Two databases that use the same
-- OpenSearch never see each other's documents, and a new database never meets those of the one it replaced.

-- +goose Up
CREATE TABLE index_name (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  name      text NOT NULL,
  PRIMARY KEY (tenant, namespace)
);
SELECT scope_wall('index_name');

-- +goose Down
DROP TABLE index_name;
