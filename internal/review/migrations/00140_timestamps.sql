-- Times are real timestamps. They were ISO-8601 text, which reads the same but sorts and compares as a string.

-- +goose Up
ALTER TABLE review_items
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz,
  ALTER COLUMN decided_at TYPE timestamptz USING NULLIF(decided_at, '')::timestamptz;
ALTER TABLE rules
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz;
ALTER TABLE review_tags
  ALTER COLUMN at TYPE timestamptz USING NULLIF(at, '')::timestamptz;
ALTER TABLE team_members
  ALTER COLUMN last_seen TYPE timestamptz USING NULLIF(last_seen, '')::timestamptz,
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz;
ALTER TABLE team_comments
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz;
ALTER TABLE team_assignments
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz,
  ALTER COLUMN done_at TYPE timestamptz USING NULLIF(done_at, '')::timestamptz;
ALTER TABLE team_owners
  ALTER COLUMN at TYPE timestamptz USING NULLIF(at, '')::timestamptz;
ALTER TABLE team_notifications
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz;
ALTER TABLE team_proposals
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz,
  ALTER COLUMN decided_at TYPE timestamptz USING NULLIF(decided_at, '')::timestamptz;
ALTER TABLE team_events
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz;
ALTER TABLE learn_events
  ALTER COLUMN decided_at TYPE timestamptz USING NULLIF(decided_at, '')::timestamptz,
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz;
ALTER TABLE learn_state
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz;
ALTER TABLE team_views
  ALTER COLUMN created_at TYPE timestamptz USING NULLIF(created_at, '')::timestamptz;

-- +goose Down
ALTER TABLE review_items
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00'),
  ALTER COLUMN decided_at TYPE text USING to_char(decided_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
ALTER TABLE rules
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
ALTER TABLE review_tags
  ALTER COLUMN at TYPE text USING to_char(at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
ALTER TABLE team_members
  ALTER COLUMN last_seen TYPE text USING to_char(last_seen, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00'),
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
ALTER TABLE team_comments
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
ALTER TABLE team_assignments
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00'),
  ALTER COLUMN done_at TYPE text USING to_char(done_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
ALTER TABLE team_owners
  ALTER COLUMN at TYPE text USING to_char(at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
ALTER TABLE team_notifications
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
ALTER TABLE team_proposals
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00'),
  ALTER COLUMN decided_at TYPE text USING to_char(decided_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
ALTER TABLE team_events
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
ALTER TABLE learn_events
  ALTER COLUMN decided_at TYPE text USING to_char(decided_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00'),
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
ALTER TABLE learn_state
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
ALTER TABLE team_views
  ALTER COLUMN created_at TYPE text USING to_char(created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US+00:00');
