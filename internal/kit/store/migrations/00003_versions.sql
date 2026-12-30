-- The version log, the system of record of a domain that keeps history: one row per version of every row, with when it
-- held in the world (valid) and when argus believed it (tx). The newest start and the newest end are read at every
-- write, which keeps the transaction clock ahead of all processes.

CREATE TABLE versions (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  vid         text NOT NULL,
  kind        text NOT NULL,
  id          text NOT NULL,
  valid_from  timestamptz,
  valid_to    timestamptz,
  tx_from     timestamptz NOT NULL,
  tx_to       timestamptz,
  data        jsonb,
  author_kind text,
  author      text,
  reason      text,
  prev_vid    text,
  PRIMARY KEY (tenant, namespace, vid)
);
CREATE INDEX versions_open ON versions (tenant, namespace, kind, id) WHERE tx_to IS NULL;
CREATE INDEX versions_thing ON versions (tenant, namespace, kind, id, tx_from);
CREATE INDEX versions_tx ON versions (tenant, namespace, tx_from);
CREATE INDEX versions_tx_to ON versions (tenant, namespace, tx_to) WHERE tx_to IS NOT NULL;
SELECT scope_wall('versions');
