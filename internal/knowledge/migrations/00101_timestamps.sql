-- Times are real timestamps. They were ISO-8601 text, which reads the same but sorts and compares as a string.

-- +goose Up
ALTER TABLE entities
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz,
  ALTER COLUMN valid_from TYPE timestamptz USING NULLIF(valid_from, '')::timestamptz,
  ALTER COLUMN valid_to TYPE timestamptz USING NULLIF(valid_to, '')::timestamptz;
ALTER TABLE assertions
  ALTER COLUMN valid_from TYPE timestamptz USING NULLIF(valid_from, '')::timestamptz,
  ALTER COLUMN valid_to TYPE timestamptz USING NULLIF(valid_to, '')::timestamptz,
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz;
ALTER TABLE entity_merges
  ALTER COLUMN undone_at TYPE timestamptz USING NULLIF(undone_at, '')::timestamptz,
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz;
ALTER TABLE fact_links
  ALTER COLUMN ended_at TYPE timestamptz USING NULLIF(ended_at, '')::timestamptz,
  ALTER COLUMN undone_at TYPE timestamptz USING NULLIF(undone_at, '')::timestamptz,
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz;
ALTER TABLE entity_summaries
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz;
ALTER TABLE oplog
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz;

-- +goose Down
ALTER TABLE entities
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00'),
  ALTER COLUMN valid_from TYPE text USING to_char(valid_from, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00'),
  ALTER COLUMN valid_to TYPE text USING to_char(valid_to, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
ALTER TABLE assertions
  ALTER COLUMN valid_from TYPE text USING to_char(valid_from, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00'),
  ALTER COLUMN valid_to TYPE text USING to_char(valid_to, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00'),
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
ALTER TABLE entity_merges
  ALTER COLUMN undone_at TYPE text USING to_char(undone_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00'),
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
ALTER TABLE fact_links
  ALTER COLUMN ended_at TYPE text USING to_char(ended_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00'),
  ALTER COLUMN undone_at TYPE text USING to_char(undone_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00'),
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
ALTER TABLE entity_summaries
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
ALTER TABLE oplog
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
