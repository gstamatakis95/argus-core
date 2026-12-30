-- How far the job that keeps a pin current has got with it.

-- +goose Up
-- seen is up to where the documents and the graph were looked at for the pin, so that the next job looks only at what
-- came after. Anything else than that, such as nothing, has it look at every document of the pin.
ALTER TABLE pins ADD COLUMN seen text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE pins DROP COLUMN seen;
