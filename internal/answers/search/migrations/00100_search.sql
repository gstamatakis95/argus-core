-- Search (schema "search"). The documents themselves live in the index: in the process, or in OpenSearch. How far the
-- index of a scope is and the name of this database in a shared index are in kv.

-- The scopes this database has served, so that a process that keeps a shared index current (the relay) knows which to
-- follow. It holds names only and no data of a tenant, so it is the one table without the scope wall.
CREATE TABLE scopes (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  seen_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant, namespace)
);
