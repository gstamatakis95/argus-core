-- The rate limits. rate_limit holds the ones that people set, for a workspace (in the namespace _all) or for one
-- namespace. turn has one row per limit in use and one per model that was refused: full_at is when everything booked so
-- far is used up, and paused_until when a refused model goes on. The rows of turn are in a scope of their own, since
-- limits are shared by all workspaces and hold no data of any.

-- +goose Up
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

-- +goose Down
DROP TABLE turn;
DROP TABLE rate_limit;
