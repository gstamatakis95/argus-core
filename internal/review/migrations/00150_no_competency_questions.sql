-- The competency questions moved to the answer tests, where a question may carry a query with the rows it must give.

-- +goose Up
DROP TABLE competency_questions;

-- +goose Down
CREATE TABLE competency_questions (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  id        text NOT NULL,
  text      text,
  sparql    text,
  expected  jsonb,
  status    text DEFAULT 'active',
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('competency_questions');
