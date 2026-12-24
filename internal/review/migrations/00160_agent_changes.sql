-- What agents changed over MCP, so that each change can be shown and taken back: the things it touched, with the
-- versions that were open before and the ones it wrote.

-- +goose Up
CREATE TABLE agent_changes (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  operation  text,
  actor      text,
  things     jsonb,
  summary    jsonb,
  undone_by  text,
  undone_at  timestamptz,
  created_at timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX agent_changes_created ON agent_changes (tenant, namespace, created_at);
SELECT scope_wall('agent_changes');

-- +goose Down
DROP TABLE agent_changes;
