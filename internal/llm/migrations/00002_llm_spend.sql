-- The spend ledger: one row per answered model call, with its tokens and cost. Budgets read it per run, and the
-- Spend call sums it by step and by model. Rows carry the scope and sit behind the scope wall.

-- +goose Up
CREATE TABLE spend (
  tenant             text NOT NULL,
  namespace          text NOT NULL,
  id                 bigserial,
  at                 timestamptz NOT NULL DEFAULT now(),
  run_id             text NOT NULL DEFAULT '',
  step               text NOT NULL DEFAULT '',
  provider           text NOT NULL DEFAULT '',
  model              text NOT NULL DEFAULT '',
  input_tokens       integer NOT NULL DEFAULT 0,
  output_tokens      integer NOT NULL DEFAULT 0,
  cache_read_tokens  integer NOT NULL DEFAULT 0,
  cache_write_tokens integer NOT NULL DEFAULT 0,
  cost_usd           double precision NOT NULL DEFAULT 0,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX spend_run ON spend (tenant, namespace, run_id);
SELECT scope_wall('spend');

-- +goose Down
DROP TABLE spend;
