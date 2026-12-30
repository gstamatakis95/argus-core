-- Changes that come while a job works, and documents that are purged.

-- +goose Up
-- asked counts the changes of a tree, so that a job knows whether one came while it worked. relearn asks for the words
-- of all subjects to be learned again, after a document they were learned from was purged.
ALTER TABLE progress ADD COLUMN asked bigint NOT NULL DEFAULT 0;
ALTER TABLE progress ADD COLUMN relearn boolean NOT NULL DEFAULT false;
-- doc_id is the document that a decision is about, so that its name goes when the document is purged.
ALTER TABLE choices ADD COLUMN doc_id text;
ALTER TABLE changes ADD COLUMN doc_id text;

-- +goose Down
ALTER TABLE changes DROP COLUMN doc_id;
ALTER TABLE choices DROP COLUMN doc_id;
ALTER TABLE progress DROP COLUMN relearn;
ALTER TABLE progress DROP COLUMN asked;
