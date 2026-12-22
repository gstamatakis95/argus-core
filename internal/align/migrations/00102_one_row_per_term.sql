-- One row per term in a slot (an element in a vocabulary), and one accepted term. Two decisions made at once could
-- leave more. Of the rows of one term the newest decision stays, a suggestion only when nobody decided. Of several
-- accepted terms the one accepted last stays. The others leave current belief as a delete does, their versions stay in
-- the log, closed. So do terms that a person had picked and replaced, which had come back as suggestions. When an agent
-- suggests the same term, its suggestion stays. Versions are closed at the time of the clock, not at the start of the
-- transaction, which may have waited for the locks while others wrote. Row-level security also holds for the owner of
-- a table, so it is lifted while the rows are cleaned up.

-- +goose Up
ALTER TABLE alignments NO FORCE ROW LEVEL SECURITY;
ALTER TABLE versions NO FORCE ROW LEVEL SECURITY;

WITH ranked AS (
  SELECT tenant, namespace, id, status = 'suggested' AND origin = 'human' AS replaced,
    row_number() OVER (PARTITION BY tenant, namespace, element_id, vocab, term
      ORDER BY (status = 'suggested'), (status = 'suggested' AND origin IS NOT DISTINCT FROM 'human'),
        decided_at DESC NULLS LAST, created_at DESC NULLS LAST, id DESC) AS n
  FROM alignments
), gone AS (
  DELETE FROM alignments a USING ranked r
  WHERE (r.n > 1 OR r.replaced) AND a.tenant = r.tenant AND a.namespace = r.namespace AND a.id = r.id
  RETURNING a.tenant, a.namespace, a.id
)
UPDATE versions v SET tx_to = greatest(clock_timestamp(), v.tx_from) FROM gone g
  WHERE v.kind = 'alignments' AND v.tx_to IS NULL
    AND v.tenant = g.tenant AND v.namespace = g.namespace AND v.id = g.id;

WITH ranked AS (
  SELECT tenant, namespace, id, row_number() OVER (PARTITION BY tenant, namespace, element_id, vocab
    ORDER BY decided_at DESC NULLS LAST, created_at DESC NULLS LAST, id DESC) AS n
  FROM alignments WHERE status = 'accepted'
), gone AS (
  DELETE FROM alignments a USING ranked r
  WHERE r.n > 1 AND a.tenant = r.tenant AND a.namespace = r.namespace AND a.id = r.id
  RETURNING a.tenant, a.namespace, a.id
)
UPDATE versions v SET tx_to = greatest(clock_timestamp(), v.tx_from) FROM gone g
  WHERE v.kind = 'alignments' AND v.tx_to IS NULL
    AND v.tenant = g.tenant AND v.namespace = g.namespace AND v.id = g.id;

ALTER TABLE alignments FORCE ROW LEVEL SECURITY;
ALTER TABLE versions FORCE ROW LEVEL SECURITY;

CREATE UNIQUE INDEX alignments_term ON alignments (tenant, namespace, element_id, vocab, term);
CREATE UNIQUE INDEX alignments_accepted ON alignments (tenant, namespace, element_id, vocab)
  WHERE status = 'accepted';

-- +goose Down
DROP INDEX alignments_accepted;
DROP INDEX alignments_term;
