-- The scopes this database has served, so that a process that keeps a shared index current (`argus relay`, the
-- platform's relay) knows which to follow. It holds names only and no tenant data, so it is the one table without
-- the scope wall: every other table is readable one scope at a time.

-- +goose Up
CREATE TABLE scopes (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  seen_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant, namespace)
);

-- +goose Down
DROP TABLE scopes;
