-- What the clusters keep of the documents, so that each one is read once: the wording of every document (places), the
-- wordings themselves (wordings), how far along the change feed that is (states), and the centres of the topics (fits).
-- All of it can be made again from the documents. step counts the writes, so that a process that holds the wordings in
-- memory reads only what came after its last step.

-- +goose Up
CREATE TABLE places (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  id        text NOT NULL,
  stamp     text,
  wording   text NOT NULL,
  taken     timestamptz,
  step      bigint NOT NULL,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX places_step ON places (tenant, namespace, step, id);
CREATE INDEX places_wording ON places (tenant, namespace, wording);
SELECT scope_wall('places');

CREATE TABLE wordings (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  id        text NOT NULL,
  words     text NOT NULL,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('wordings');

-- shape is the scope and the algorithm that the wordings were made with. With another one they are made again.
CREATE TABLE states (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  id        text NOT NULL,
  shape     text NOT NULL,
  epoch     text NOT NULL,
  cursor    text NOT NULL,
  version   text NOT NULL,
  step      bigint NOT NULL,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('states');

-- points is how many points there were when the centres were found, and fit how well they fitted.
CREATE TABLE fits (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  centres    text NOT NULL,
  points     bigint NOT NULL,
  fit        double precision NOT NULL,
  created_at timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('fits');

-- What a language model says about topics: a name, a sentence, and which other topic is the same subject. view is the
-- kind of vectors that the centre is of, and docs are the documents that the model was shown.
CREATE TABLE names (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  view       text NOT NULL,
  centre     text NOT NULL,
  name       text NOT NULL,
  summary    text,
  same_as    text,
  docs       text,
  created_at timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX names_view ON names (tenant, namespace, view);
SELECT scope_wall('names');

-- +goose Down
DROP TABLE names;
DROP TABLE fits;
DROP TABLE states;
DROP TABLE wordings;
DROP TABLE places;
