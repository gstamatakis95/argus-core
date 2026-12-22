-- The competency questions: what people need to ask of the knowledge base, each with the query that answers it and,
-- when someone wrote them down, the expected answers.

-- +goose Up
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

-- +goose Down
DROP TABLE competency_questions;
