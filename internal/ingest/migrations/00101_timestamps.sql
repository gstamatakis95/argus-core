-- Times are real timestamps. They were ISO-8601 text, which reads the same but sorts and compares as a string.

-- +goose Up
ALTER TABLE documents
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz;
ALTER TABLE runs
  ALTER COLUMN started_at TYPE timestamptz USING NULLIF(started_at, '')::timestamptz,
  ALTER COLUMN finished_at TYPE timestamptz USING NULLIF(finished_at, '')::timestamptz;
ALTER TABLE doc_events
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz;

-- +goose Down
ALTER TABLE documents
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
ALTER TABLE runs
  ALTER COLUMN started_at TYPE text USING to_char(started_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00'),
  ALTER COLUMN finished_at TYPE text USING to_char(finished_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
ALTER TABLE doc_events
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
