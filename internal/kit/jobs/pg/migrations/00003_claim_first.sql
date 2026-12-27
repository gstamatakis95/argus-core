-- claim_jobs sorted every ready job at each claim, so a backlog made every claim slower. It now goes from tenant to
-- tenant along an index and reads only the first job of each. What it gives out stays the same: the first job of each
-- tenant that is below its cap, by priority and then by age.

-- +goose Up
CREATE INDEX jobs_first ON jobs (tenant, priority DESC, run_after, id) WHERE state = 'ready';

CREATE OR REPLACE FUNCTION claim_jobs(kinds text[], worker text, n integer, running_cap integer, lease interval)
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
