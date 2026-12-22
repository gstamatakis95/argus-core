-- Events from before 00102 get their source. The update there saw no rows unless a superuser ran it, since row-level
-- security also holds for the owner of a table. It is lifted for the owner while this update runs, inside the
-- migration's transaction.

-- +goose Up
ALTER TABLE doc_events NO FORCE ROW LEVEL SECURITY;
ALTER TABLE documents NO FORCE ROW LEVEL SECURITY;
UPDATE doc_events e SET source_ref = d.source_ref FROM documents d
  WHERE e.source_ref IS NULL AND d.tenant = e.tenant AND d.namespace = e.namespace AND d.id = e.doc_id;
ALTER TABLE doc_events FORCE ROW LEVEL SECURITY;
ALTER TABLE documents FORCE ROW LEVEL SECURITY;

-- +goose Down
SELECT 1;
