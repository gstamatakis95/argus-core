-- When and where each member of the team was last seen. Who is on the team is known to the access domain now, so
-- team_members is no longer read or written. It stays, with the people a namespace had before.

-- +goose Up
CREATE TABLE team_presence (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  name      text NOT NULL,
  at        timestamptz,
  route     text,
  PRIMARY KEY (tenant, namespace, name)
);
SELECT scope_wall('team_presence');

-- +goose Down
DROP TABLE team_presence;
