-- Labels that a language model gives documents: each run of it with what to label by (labellings), the labels it uses
-- (labels), and the label of each text (labelled). A text is a wording, or a document when each is read by itself.

-- +goose Up
-- left_over is how many texts are still to be read, as of the step of the wordings in step. seq counts the writes, so
-- that a process that holds the labels in memory reads only what came after. grown says that there are labels that were
-- not tidied yet. at is the last sign of life of the job that is reading.
CREATE TABLE labellings (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  criterion   text NOT NULL,
  many        bigint NOT NULL,
  each        boolean NOT NULL,
  max_calls   bigint NOT NULL,
  calls       bigint NOT NULL,
  texts       bigint NOT NULL,
  left_over   bigint NOT NULL,
  step        bigint NOT NULL,
  state       text NOT NULL,
  note        text,
  drafted     boolean NOT NULL,
  grown       boolean NOT NULL,
  seq         bigint NOT NULL,
  author_kind text,
  author      text,
  created_at  timestamptz,
  at          timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('labellings');

-- parent is the label that this one was put under when the labels were tidied. made marks a label that stands for
-- others only.
CREATE TABLE labels (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  labelling  text NOT NULL,
  name       text NOT NULL,
  about      text,
  parent     text,
  made       boolean NOT NULL,
  created_at timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX labels_labelling ON labels (tenant, namespace, labelling);
SELECT scope_wall('labels');

-- An empty label is that of a text that none fits.
CREATE TABLE labelled (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  id        text NOT NULL,
  labelling text NOT NULL,
  text      text NOT NULL,
  label     text NOT NULL,
  seq       bigint NOT NULL,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX labelled_seq ON labelled (tenant, namespace, labelling, seq);
SELECT scope_wall('labelled');

-- +goose Down
DROP TABLE labelled;
DROP TABLE labels;
DROP TABLE labellings;
