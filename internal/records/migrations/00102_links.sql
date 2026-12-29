-- Links between kinds are proposed from the values of all of them, so they change when another kind comes. base has the
-- rules that argus proposed from the fields of the kind alone, which the links are put into. The rules have the links.

-- +goose Up
ALTER TABLE kinds ADD COLUMN base jsonb;

-- +goose Down
ALTER TABLE kinds DROP COLUMN base;
