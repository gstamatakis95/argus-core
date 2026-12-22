-- The sources that were deleted from a namespace. An answer that was under way at that moment is stored without its
-- words when it quotes one of them.

-- +goose Up
CREATE TABLE removed_sources (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  target     text NOT NULL,
  doc_id     text NOT NULL,
  created_at timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX removed_sources_doc ON removed_sources (tenant, namespace, target, doc_id);
SELECT scope_wall('removed_sources');

-- +goose Down
DROP TABLE removed_sources;
