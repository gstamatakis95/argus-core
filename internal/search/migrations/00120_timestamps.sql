-- Times are real timestamps. They were ISO-8601 text, which reads the same but sorts and compares as a string.

-- +goose Up
ALTER TABLE index_state
  ALTER COLUMN built_at TYPE timestamptz USING NULLIF(built_at, '')::timestamptz;

-- +goose Down
ALTER TABLE index_state
  ALTER COLUMN built_at TYPE text USING to_char(built_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
