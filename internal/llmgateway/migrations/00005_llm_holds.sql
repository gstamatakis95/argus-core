-- What calls under way may still cost: one row per call, written before it is made and removed in the transaction that
-- records its cost. A budget counts these rows next to the spend, so calls at the same time cannot pass it together.
-- ends_at frees what a process that died had set aside.

-- +goose Up
CREATE TABLE hold (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  id        bigserial,
  run_id    text NOT NULL DEFAULT '',
  usd       double precision NOT NULL,
  ends_at   timestamptz NOT NULL,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX hold_run ON hold (tenant, namespace, run_id);
SELECT scope_wall('hold');

-- +goose Down
DROP TABLE hold;
