-- What a save needs to match a change against the rules: a copy of the published rules, and the matches it found. A
-- match is written in the transaction of the change and is gone once the rules service has taken it.

-- +goose Up
CREATE TABLE rule_sets (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  id        text NOT NULL,
  revision  bigint NOT NULL,
  defs      jsonb,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('rule_sets');

CREATE TABLE rule_matches (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  rule_id    text NOT NULL,
  rule_version bigint NOT NULL,
  change     jsonb NOT NULL,
  fault      text,
  due        timestamptz NOT NULL,
  created_at timestamptz NOT NULL,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('rule_matches');

-- +goose Down
DROP TABLE rule_matches;
DROP TABLE rule_sets;
