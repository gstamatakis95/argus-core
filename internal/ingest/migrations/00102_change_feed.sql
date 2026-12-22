-- The change feed says enough for a reader above to follow it alone: which source, which revision a document
-- replaces, who did it and whether the words must go too. Whether facts were read from a document is the reader's
-- business, so a document is only chunked or superseded here.

-- +goose Up
ALTER TABLE doc_events
  ADD COLUMN source_ref  text,
  ADD COLUMN previous    text,
  ADD COLUMN purged      boolean NOT NULL DEFAULT false,
  ADD COLUMN author      text,
  ADD COLUMN author_kind text;
UPDATE doc_events e SET source_ref = d.source_ref FROM documents d
  WHERE d.tenant = e.tenant AND d.namespace = e.namespace AND d.id = e.doc_id;

-- +goose Down
ALTER TABLE doc_events
  DROP COLUMN author_kind,
  DROP COLUMN author,
  DROP COLUMN purged,
  DROP COLUMN previous,
  DROP COLUMN source_ref;
