-- When a document holds: ended_at is the earliest day on which another source ends it, and voided says that another
-- source takes it back. Both follow from doc_cancels, which holds what the newest revision of each source cancels.
-- What a document says about its own period is in its meta.

-- +goose Up
ALTER TABLE documents ADD COLUMN ended_at text;
ALTER TABLE documents ADD COLUMN voided boolean;

CREATE TABLE doc_cancels (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  doc_id     text,
  source_ref text,
  target_ref text,
  at         text,
  void       boolean,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX doc_cancels_target ON doc_cancels (tenant, namespace, target_ref);
CREATE INDEX doc_cancels_source ON doc_cancels (tenant, namespace, source_ref);
SELECT scope_wall('doc_cancels');

-- +goose Down
DROP TABLE doc_cancels;
ALTER TABLE documents DROP COLUMN voided;
ALTER TABLE documents DROP COLUMN ended_at;
