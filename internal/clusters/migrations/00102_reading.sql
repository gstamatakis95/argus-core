-- Reading patterns, joining clusters and taking documents out of a pin.

-- +goose Up
-- record_kind is the kind of records that the documents of a pattern are of once it was read. also has the central
-- documents of the clusters that were pinned together with it.
ALTER TABLE pins ADD COLUMN record_kind text;
ALTER TABLE pins ADD COLUMN also text;
-- left_out marks a document that somebody took out, so that it is not added again.
ALTER TABLE members ADD COLUMN left_out boolean NOT NULL DEFAULT false;
-- dated is the day that a document is about, empty when it has none.
ALTER TABLE places ADD COLUMN dated text;

-- +goose Down
ALTER TABLE places DROP COLUMN dated;
ALTER TABLE members DROP COLUMN left_out;
ALTER TABLE pins DROP COLUMN also;
ALTER TABLE pins DROP COLUMN record_kind;
