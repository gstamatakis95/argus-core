-- Which documents came after a pin.

-- +goose Up
-- epoch and step are how far the documents were taken in when the cluster was pinned. What was taken in later is new for
-- the pin, also when the document store has had it for longer. Pins from before have none, and go by the date.
ALTER TABLE pins ADD COLUMN epoch text;
ALTER TABLE pins ADD COLUMN step bigint;

-- +goose Down
ALTER TABLE pins DROP COLUMN step;
ALTER TABLE pins DROP COLUMN epoch;
