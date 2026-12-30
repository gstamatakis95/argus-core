-- Clusters (schema "clusters"): the vectors that an embedding model made of documents (vectors), the clusters that
-- people keep in the graph (pins) and the documents in each of them (members). The groups themselves are worked out
-- when somebody looks, and are not stored. How far the documents were taken in, and which model is reading, is in kv.

CREATE TABLE vectors (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  model      text NOT NULL,
  stamp      text,
  vector     text NOT NULL,
  created_at timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('vectors');

-- reach is how far from the centre a new document may be. central is the document in the middle. record_kind is the
-- kind of records that the documents of a pattern are of once it was read. also has the central documents of the
-- clusters that were pinned together with it. epoch and step are how far the documents were taken in when the cluster
-- was pinned. What was taken in later is new for the pin, also when the document store has had it for longer. Pins from
-- before have none, and go by the date. seen is up to where the documents and the graph were looked at for the pin, so
-- that the next job looks only at what came after. Anything else has it look at every document of the pin.
CREATE TABLE pins (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  kind        text NOT NULL,
  name        text NOT NULL,
  entity_id   text NOT NULL,
  link_class  text,
  central     text NOT NULL,
  reach       double precision NOT NULL,
  found_by    text NOT NULL,
  author_kind text,
  author      text,
  created_at  timestamptz,
  record_kind text,
  also        text,
  epoch       text,
  step        bigint,
  seen        text NOT NULL DEFAULT '',
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('pins');

-- first marks the documents that were there when the cluster was pinned, which say what it is about. left_out marks a
-- document that somebody took out, so that it is not added again.
CREATE TABLE members (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  pin_id     text NOT NULL,
  doc_id     text NOT NULL,
  first      boolean NOT NULL,
  created_at timestamptz,
  left_out   boolean NOT NULL DEFAULT false,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX members_pin ON members (tenant, namespace, pin_id);
CREATE INDEX members_doc ON members (tenant, namespace, doc_id);
SELECT scope_wall('members');

-- What the clusters keep of the documents, so that each one is read once: the wording of every document (places), the
-- wordings themselves (wordings) and the centres of the topics (fits). All of it can be made again from the documents.
-- step counts the writes, so that a process that holds the wordings in memory reads only what came after its last step.
-- dated is the day that a document is about, empty when it has none.
CREATE TABLE places (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  id        text NOT NULL,
  stamp     text,
  wording   text NOT NULL,
  taken     timestamptz,
  step      bigint NOT NULL,
  dated     text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX places_step ON places (tenant, namespace, step, id);
CREATE INDEX places_wording ON places (tenant, namespace, wording);
SELECT scope_wall('places');

-- The words of each wording, under the hash of them.
CREATE TABLE wordings (
  tenant    text NOT NULL,
  namespace text NOT NULL,
  id        text NOT NULL,
  words     text NOT NULL,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('wordings');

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

-- Labels that a language model gives documents: each run of it with what to label by (labellings), the labels it uses
-- (labels), and the label of each text (labelled). A text is a wording, or a document when each is read by itself.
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
