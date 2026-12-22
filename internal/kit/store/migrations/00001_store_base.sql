-- The store's own tables, in every domain schema: the version log (the system of record), content-addressed text
-- and a small key-value table. scope_wall() puts the row-level security policy on a table, every domain migration
-- calls it for each table it creates.

-- +goose Up
-- +goose StatementBegin
CREATE FUNCTION scope_wall(t regclass) RETURNS void LANGUAGE plpgsql AS $$
BEGIN
  EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', t);
  EXECUTE format('ALTER TABLE %s FORCE ROW LEVEL SECURITY', t);
  EXECUTE format('CREATE POLICY scope_wall ON %s USING (tenant = current_setting(''argus.tenant'', true) '
    'AND namespace = current_setting(''argus.namespace'', true)) WITH CHECK (tenant = '
    'current_setting(''argus.tenant'', true) AND namespace = current_setting(''argus.namespace'', true))', t);
END $$;
-- +goose StatementEnd

CREATE TABLE versions (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  vid         text NOT NULL,
  kind        text NOT NULL,
  id          text NOT NULL,
  valid_from  text,
  valid_to    text,
  tx_from     text NOT NULL,
  tx_to       text,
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
SELECT scope_wall('versions');

CREATE TABLE blobs (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  sha       text NOT NULL,
  text      text,
  PRIMARY KEY (tenant, namespace, sha)
);
SELECT scope_wall('blobs');

CREATE TABLE kv (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  key       text NOT NULL,
  value     jsonb,
  PRIMARY KEY (tenant, namespace, key)
);
SELECT scope_wall('kv');

-- +goose Down
DROP TABLE kv;
DROP TABLE blobs;
DROP TABLE versions;
DROP FUNCTION scope_wall(regclass);
