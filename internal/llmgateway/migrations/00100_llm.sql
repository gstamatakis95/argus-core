-- Model calls (schema "llm"): what they cost, what those under way may still cost, and the rate limits.

-- The spend ledger: one row per answered model call, with its tokens and cost. Budgets read it per run, and the Spend
-- call sums it by step and by model. Rows carry the scope and sit behind the scope wall.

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

-- What calls under way may still cost: one row per call, written before it is made and removed in the transaction that
-- records its cost. A budget counts these rows next to the spend, so calls at the same time cannot pass it together.
-- ends_at frees what a process that died had set aside.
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

-- The rate limits. rate_limit holds the ones that people set, for a workspace (in the namespace _all) or for one
-- namespace. turn has one row per limit in use and one per model that was refused: full_at is when everything booked so
-- far is used up, and paused_until when a refused model goes on. The rows of turn are in a scope of their own, since
-- limits are shared by all workspaces and hold no data of any.
CREATE TABLE rate_limit (
  tenant              text NOT NULL,
  namespace           text NOT NULL,
  id                  bigserial,
  provider            text NOT NULL DEFAULT '',
  model               text NOT NULL DEFAULT '',
  requests_per_minute integer NOT NULL DEFAULT 0,
  tokens_per_minute   integer NOT NULL DEFAULT 0,
  set_by              text NOT NULL DEFAULT '',
  set_at              timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('rate_limit');

CREATE TABLE turn (
  tenant       text NOT NULL,
  namespace    text NOT NULL,
  name         text NOT NULL,
  full_at      timestamptz NOT NULL,
  paused_until timestamptz NOT NULL,
  refusals     integer NOT NULL DEFAULT 0,
  PRIMARY KEY (tenant, namespace, name)
);
SELECT scope_wall('turn');
