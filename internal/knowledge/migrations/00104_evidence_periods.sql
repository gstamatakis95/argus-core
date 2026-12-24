-- What a quote itself says about when its fact holds: the start and the end it states, empty where it states none and
-- the fact takes the period of the document. dated is null for evidence from before this was kept.

-- +goose Up
ALTER TABLE evidence ADD COLUMN says_from text;
ALTER TABLE evidence ADD COLUMN says_to text;
ALTER TABLE evidence ADD COLUMN dated boolean;

-- +goose Down
ALTER TABLE evidence DROP COLUMN dated;
ALTER TABLE evidence DROP COLUMN says_to;
ALTER TABLE evidence DROP COLUMN says_from;
