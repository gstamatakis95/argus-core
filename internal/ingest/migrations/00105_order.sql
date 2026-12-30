-- Where a revision came in, for one from a queue: line is the part of the queue that keeps its messages in order, and
-- rank the place in it. A message that comes after a newer one of its line changes nothing.

-- +goose Up
ALTER TABLE documents ADD COLUMN line text;
ALTER TABLE documents ADD COLUMN rank text;

-- +goose Down
ALTER TABLE documents DROP COLUMN rank;
ALTER TABLE documents DROP COLUMN line;
