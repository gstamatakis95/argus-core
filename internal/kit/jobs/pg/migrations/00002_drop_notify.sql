-- Databases made before 22 December 2026 have a trigger on jobs that notified the workers. Both are forbidden in this
-- code base, so 00001 no longer creates it and this removes it where it exists. Workers ask with a cheap read.

-- +goose Up
DROP TRIGGER IF EXISTS jobs_notify ON jobs;
DROP FUNCTION IF EXISTS jobs_notify();

-- +goose Down
SELECT 1;
