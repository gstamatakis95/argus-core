-- The alerts schema: watches, the alerts raised for each person and their alert preferences.

CREATE TABLE alert_watches (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  member      text,
  target_kind text,
  target_id   text,
  scope       text,
  properties  jsonb,
  kinds       jsonb,
  created_at  timestamptz,
  PRIMARY KEY (tenant, namespace, id),
  UNIQUE (tenant, namespace, member, target_id)
);
CREATE INDEX alert_watches_target ON alert_watches (tenant, namespace, target_id);
SELECT scope_wall('alert_watches');

CREATE TABLE alerts (
  tenant          text NOT NULL,
  namespace       text NOT NULL,
  id              text NOT NULL,
  member          text,
  kind            text,
  event           text,
  title           text,
  fact_id         text,
  other_fact_id   text,
  entity_id       text,
  property_id     text,
  payload         jsonb,
  why             jsonb,
  dedupe          text,
  notification_id text,
  state           text,
  snoozed_until   timestamptz,
  event_at        timestamptz,
  created_at      timestamptz,
  done_at         timestamptz,
  PRIMARY KEY (tenant, namespace, id),
  UNIQUE (tenant, namespace, member, dedupe)
);
CREATE INDEX alerts_dedupe ON alerts (tenant, namespace, dedupe);
SELECT scope_wall('alerts');

CREATE TABLE alert_prefs (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  member     text NOT NULL,
  reviewed   boolean,
  assigned   boolean,
  owned      boolean,
  soon_days  integer,
  updated_at timestamptz,
  PRIMARY KEY (tenant, namespace, member)
);
SELECT scope_wall('alert_prefs');
