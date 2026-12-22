-- Times are real timestamps. They were ISO-8601 text, which reads the same but sorts and compares as a string.

-- +goose Up
ALTER TABLE versions
  ALTER COLUMN valid_from TYPE timestamptz USING NULLIF(valid_from, '')::timestamptz,
  ALTER COLUMN valid_to TYPE timestamptz USING NULLIF(valid_to, '')::timestamptz,
  ALTER COLUMN tx_from TYPE timestamptz USING NULLIF(tx_from, '')::timestamptz,
  ALTER COLUMN tx_to TYPE timestamptz USING NULLIF(tx_to, '')::timestamptz;

-- +goose Down
ALTER TABLE versions
  ALTER COLUMN valid_from TYPE text USING to_char(valid_from, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00'),
  ALTER COLUMN valid_to TYPE text USING to_char(valid_to, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00'),
  ALTER COLUMN tx_from TYPE text USING to_char(tx_from, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00'),
  ALTER COLUMN tx_to TYPE text USING to_char(tx_to, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
