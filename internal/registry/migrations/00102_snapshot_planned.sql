-- Whether an op waits for its day follows from holds_to, so the column that said so goes.

-- +goose Up
ALTER TABLE ontology_snapshots DROP COLUMN skipped;

-- +goose Down
ALTER TABLE ontology_snapshots ADD COLUMN skipped boolean NOT NULL DEFAULT false;
