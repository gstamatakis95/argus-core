-- The saved views of the workbench (team.py's team_views): a list's filters under a name, kept for one person or
-- shared with the team.

-- +goose Up
CREATE TABLE team_views (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  name       text,
  "view"     text,
  query      jsonb,
  owner      text,
  shared     boolean DEFAULT false,
  created_at text,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('team_views');

-- +goose Down
DROP TABLE team_views;
