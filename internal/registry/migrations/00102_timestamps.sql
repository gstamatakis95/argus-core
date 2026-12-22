-- Times are real timestamps. They were ISO-8601 text, which reads the same but sorts and compares as a string.

-- +goose Up
ALTER TABLE oplog
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz;
ALTER TABLE change_sets
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz,
  ALTER COLUMN decided_at TYPE timestamptz USING NULLIF(decided_at, '')::timestamptz;

-- +goose Down
ALTER TABLE oplog
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
ALTER TABLE change_sets
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00'),
  ALTER COLUMN decided_at TYPE text USING to_char(decided_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
