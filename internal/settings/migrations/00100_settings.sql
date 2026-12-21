-- The settings domain's table (schema "settings"): every saved version of a namespace's settings, newest last. The
-- latest row is the namespace layer; the older rows are its history.

-- +goose Up
CREATE TABLE namespace_settings (
  tenant          text NOT NULL,
  namespace       text NOT NULL,
  seq             bigserial,
  body            jsonb NOT NULL,
  author_kind     text,
  author          text,
  created_at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant, namespace, seq)
);
SELECT scope_wall('namespace_settings');

-- +goose Down
DROP TABLE namespace_settings;
