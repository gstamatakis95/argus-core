-- additive: older versions do not read these tables
-- Themes: groups of entities that are closely linked by facts, in levels from broad to fine. They follow from the facts
-- and are made again when those change, so they keep no versions.

-- Level 0 is the broadest. finest tells that nothing finer is inside, so the theme stands for itself in every level
-- below. links is how many facts hold it together and documents how many documents those were read from.
-- hubs are the ids of the most linked entities, each with how strongly it is linked.
CREATE TABLE themes (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  id        text NOT NULL,
  parent_id text,
  level     bigint NOT NULL,
  finest    boolean NOT NULL,
  size      bigint NOT NULL,
  links     bigint NOT NULL,
  documents bigint NOT NULL,
  rating    double precision NOT NULL,
  hubs      jsonb NOT NULL,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX themes_level ON themes (tenant, namespace, level);
CREATE INDEX themes_parent_id ON themes (tenant, namespace, parent_id);
SELECT scope_wall('themes');

-- The finest theme of each linked entity, by the id of the entity. Those above it follow from parent_id. strength is how
-- strongly the entity is linked inside its broadest theme.
CREATE TABLE theme_members (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  id        text NOT NULL,
  theme_id  text NOT NULL,
  strength  double precision NOT NULL,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX theme_members_theme_id ON theme_members (tenant, namespace, theme_id);
SELECT scope_wall('theme_members');

-- When and from what the themes were made, one row per namespace. mark is how far the facts had gone by then, and spec
-- the method with its parameters.
CREATE TABLE theme_runs (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  id        text NOT NULL,
  mark      text NOT NULL,
  spec      text NOT NULL,
  took_ms   bigint NOT NULL,
  entities  bigint NOT NULL,
  made_at   timestamptz NOT NULL,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('theme_runs');
