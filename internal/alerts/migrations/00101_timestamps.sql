-- Times are real timestamps. They were ISO-8601 text, which reads the same but sorts and compares as a string.

-- +goose Up
ALTER TABLE alert_watches
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz;
ALTER TABLE alerts
  ALTER COLUMN snoozed_until TYPE timestamptz USING NULLIF(snoozed_until, '')::timestamptz,
  ALTER COLUMN event_at TYPE timestamptz USING NULLIF(event_at, '')::timestamptz,
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz,
  ALTER COLUMN done_at TYPE timestamptz USING NULLIF(done_at, '')::timestamptz;
ALTER TABLE alert_prefs
  ALTER COLUMN updated_at TYPE timestamptz USING NULLIF(updated_at, '')::timestamptz;

-- +goose Down
ALTER TABLE alert_watches
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
ALTER TABLE alerts
  ALTER COLUMN snoozed_until TYPE text USING to_char(snoozed_until, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00'),
  ALTER COLUMN event_at TYPE text USING to_char(event_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00'),
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00'),
  ALTER COLUMN done_at TYPE text USING to_char(done_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
ALTER TABLE alert_prefs
  ALTER COLUMN updated_at TYPE text USING to_char(updated_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
