-- additive: a new table that older programs do not know, with the settings that people keep under a name.

-- The presets of a workspace, in its default namespace. body is the settings as argus.settings.v1.Settings in JSON, and
-- parts says which parts of the work they are about.
CREATE TABLE preset (
  tenant       text NOT NULL,
  namespace    text NOT NULL,
  name         text NOT NULL,
  good_for     text NOT NULL DEFAULT '',
  parts        jsonb NOT NULL,
  body         jsonb NOT NULL,
  author_kind  text,
  author       text,
  updated_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant, namespace, name)
);
SELECT scope_wall('preset');
