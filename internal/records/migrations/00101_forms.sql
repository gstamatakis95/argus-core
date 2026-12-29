-- Texts of one wording as records.

-- +goose Up
-- form is how the texts of a kind are read: the words they share and the names of the gaps between them. It is empty for
-- records that are JSON.
ALTER TABLE kinds ADD COLUMN form jsonb;

-- +goose Down
ALTER TABLE kinds DROP COLUMN form;
