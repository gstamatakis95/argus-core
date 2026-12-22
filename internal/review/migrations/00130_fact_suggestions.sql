-- What agents suggest over the agent tools: a fact to add, or a fact or answer that is wrong. A suggestion stays here,
-- apart from the facts, until a person accepts or rejects it.

-- +goose Up
CREATE TABLE fact_suggestions (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  kind       text,
  status     text,
  agent      text,
  why        text,
  payload    jsonb,
  fact_id    text,
  result_id  text,
  signature  text,
  times      bigint DEFAULT 1,
  decided_by text,
  note       text,
  created_at timestamptz,
  decided_at timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX fact_suggestions_status ON fact_suggestions (tenant, namespace, status);
CREATE INDEX fact_suggestions_signature ON fact_suggestions (tenant, namespace, signature);
SELECT scope_wall('fact_suggestions');

-- +goose Down
DROP TABLE fact_suggestions;
