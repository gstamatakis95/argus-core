-- The job queue, in its own schema (argus_ops). Bytes never sit in a job, blob_key names them in blob storage (S3 on
-- the platform, a folder locally). A job is waiting (its blob is not uploaded yet), ready, running under a lease, done,
-- or dead after its last attempt. claim_jobs() is the one way to take work: claims are serialised by an advisory lock,
-- oldest first, at most one job per tenant per claim and never more than a cap running per tenant, so one busy tenant
-- cannot starve the rest.

CREATE TABLE jobs (
  id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  tenant       text NOT NULL,
  namespace    text NOT NULL,
  kind         text NOT NULL,
  state        text NOT NULL DEFAULT 'ready' CHECK (state IN ('waiting', 'ready', 'running', 'done', 'dead')),
  payload      jsonb NOT NULL DEFAULT '{}',
  blob_key     text,
  dedupe_key   text,
  priority     integer NOT NULL DEFAULT 0,
  attempts     integer NOT NULL DEFAULT 0,
  max_attempts integer NOT NULL DEFAULT 5,
  run_after    timestamptz NOT NULL DEFAULT now(),
  leased_by    text,
  lease_until  timestamptz,
  last_error   text,
  result       jsonb,
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now(),
  finished_at  timestamptz
);
CREATE UNIQUE INDEX jobs_dedupe ON jobs (tenant, namespace, kind, dedupe_key) WHERE dedupe_key IS NOT NULL;
CREATE INDEX jobs_ready ON jobs (kind, run_after, id) WHERE state = 'ready';
CREATE INDEX jobs_first ON jobs (tenant, priority DESC, run_after, id) WHERE state = 'ready';
CREATE INDEX jobs_running ON jobs (tenant, kind) WHERE state = 'running';
CREATE INDEX jobs_scope ON jobs (tenant, namespace, state);
ALTER TABLE jobs ENABLE ROW LEVEL SECURITY;
CREATE POLICY scope_wall ON jobs
  USING (tenant = current_setting('argus.tenant', true) AND namespace = current_setting('argus.namespace', true))
  WITH CHECK (tenant = current_setting('argus.tenant', true) AND namespace = current_setting('argus.namespace', true));

-- It goes from tenant to tenant along jobs_first and reads only the first job of each, so a backlog does not slow it
-- down.
CREATE FUNCTION claim_jobs(kinds text[], worker text, n integer, running_cap integer, lease interval)
RETURNS SETOF jobs LANGUAGE plpgsql SECURITY DEFINER SET search_path FROM CURRENT AS $$
BEGIN
  PERFORM pg_advisory_xact_lock(hashtext('argus_jobs_claim'));
  UPDATE jobs SET state = CASE WHEN attempts >= max_attempts THEN 'dead' ELSE 'ready' END,
         finished_at = CASE WHEN attempts >= max_attempts THEN now() END,
         last_error = coalesce(last_error, 'lease expired'), leased_by = NULL, lease_until = NULL, updated_at = now()
   WHERE state = 'running' AND lease_until < now() AND kind = ANY (kinds);
  RETURN QUERY
  WITH RECURSIVE tenants AS (
    (SELECT j.tenant FROM jobs j WHERE j.state = 'ready' ORDER BY j.tenant LIMIT 1)
    UNION ALL
    SELECT (SELECT j.tenant FROM jobs j WHERE j.state = 'ready' AND j.tenant > t.tenant ORDER BY j.tenant LIMIT 1)
      FROM tenants t WHERE t.tenant IS NOT NULL
  ), busy AS (
    SELECT j.tenant, count(*) AS running FROM jobs j WHERE j.state = 'running' AND j.kind = ANY (kinds)
     GROUP BY j.tenant
  ), picked AS (
    SELECT f.id FROM tenants t LEFT JOIN busy b USING (tenant) CROSS JOIN LATERAL (
      SELECT j.id, j.priority, j.run_after FROM jobs j
       WHERE j.tenant = t.tenant AND j.state = 'ready' AND j.kind = ANY (kinds) AND j.run_after <= now()
       ORDER BY j.priority DESC, j.run_after, j.id LIMIT 1) f
     WHERE coalesce(b.running, 0) < running_cap
     ORDER BY f.priority DESC, f.run_after, f.id LIMIT n
  )
  UPDATE jobs j SET state = 'running', attempts = j.attempts + 1, leased_by = worker, lease_until = now() + lease,
         updated_at = now()
    FROM picked p WHERE j.id = p.id AND j.state = 'ready'
  RETURNING j.*;
END $$;

CREATE FUNCTION finish_job(job bigint, worker text, outcome text, err text, res jsonb, retry_in interval)
RETURNS text LANGUAGE plpgsql SECURITY DEFINER SET search_path FROM CURRENT AS $$
DECLARE new_state text;
BEGIN
  UPDATE jobs SET
    state = CASE WHEN outcome = 'done' THEN 'done'
                 WHEN outcome = 'dead' OR attempts >= max_attempts THEN 'dead' ELSE 'ready' END,
    run_after = CASE WHEN outcome = 'retry' THEN now() + retry_in ELSE run_after END,
    result = CASE WHEN outcome = 'done' THEN res ELSE result END,
    finished_at = CASE WHEN outcome = 'done' OR outcome = 'dead' OR attempts >= max_attempts THEN now() END,
    last_error = err, leased_by = NULL, lease_until = NULL, updated_at = now()
  WHERE id = job AND leased_by = worker AND state = 'running'
  RETURNING state INTO new_state;
  RETURN new_state;
END $$;

CREATE FUNCTION extend_lease(job bigint, worker text, lease interval)
RETURNS boolean LANGUAGE sql SECURITY DEFINER SET search_path FROM CURRENT AS $$
  UPDATE jobs SET lease_until = now() + lease, updated_at = now()
   WHERE id = job AND leased_by = worker AND state = 'running'
  RETURNING true;
$$;

CREATE FUNCTION reap_jobs(waiting_ttl interval, keep_done interval) RETURNS integer
LANGUAGE plpgsql SECURITY DEFINER SET search_path FROM CURRENT AS $$
DECLARE touched integer; more integer;
BEGIN
  UPDATE jobs SET state = CASE WHEN attempts >= max_attempts THEN 'dead' ELSE 'ready' END,
         finished_at = CASE WHEN attempts >= max_attempts THEN now() END,
         last_error = coalesce(last_error, 'lease expired'), leased_by = NULL, lease_until = NULL, updated_at = now()
   WHERE state = 'running' AND lease_until < now();
  GET DIAGNOSTICS touched = ROW_COUNT;
  UPDATE jobs SET state = 'dead', last_error = 'upload never completed', finished_at = now(), updated_at = now()
   WHERE state = 'waiting' AND created_at < now() - waiting_ttl;
  GET DIAGNOSTICS more = ROW_COUNT;
  touched := touched + more;
  DELETE FROM jobs WHERE state = 'done' AND finished_at < now() - keep_done;
  GET DIAGNOSTICS more = ROW_COUNT;
  RETURN touched + more;
END $$;
