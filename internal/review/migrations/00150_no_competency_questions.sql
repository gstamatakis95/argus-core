-- Answer tests take the place of the competency questions: a question there may carry a query with the rows it must
-- give. Questions that were saved here are not carried over. Their old versions stay in the versions log.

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
