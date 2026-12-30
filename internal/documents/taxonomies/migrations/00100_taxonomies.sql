-- Taxonomies (schema "taxonomies"): trees of subjects (taxonomies, subjects), what people decided about single
-- documents (choices), and the documents under each subject (filings). The trees and the decisions keep versions, so a
-- change can be taken back. Filings are worked out from the documents and hold today only.

CREATE TABLE taxonomies (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  name        text NOT NULL,
  purpose     text NOT NULL,
  depth       bigint NOT NULL,
  upkeep      text NOT NULL,
  in_graph    boolean NOT NULL,
  author_kind text,
  author      text,
  created_at  timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('taxonomies');

-- absorbed are the ids of the subjects that were merged into this one, whose words speak for it too. without are the
-- words that say nothing about it, whatever was learned. by_person says that a person made the subject or changed it.
CREATE TABLE subjects (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  taxonomy_id text NOT NULL,
  parent_id   text NOT NULL,
  label       text NOT NULL,
  other_names jsonb NOT NULL,
  definition  text NOT NULL,
  absorbed    jsonb NOT NULL,
  without     jsonb NOT NULL,
  by_person   boolean NOT NULL,
  author_kind text,
  author      text,
  created_at  timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX subjects_taxonomy ON subjects (tenant, namespace, taxonomy_id);
SELECT scope_wall('subjects');

-- A person put a source under a subject, or keeps it out. It holds for every revision of the source. doc_id is the
-- document that a decision is about, so that its name goes when the document is purged.
CREATE TABLE choices (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  taxonomy_id text NOT NULL,
  subject_id  text NOT NULL,
  source_ref  text NOT NULL,
  keep_out    boolean NOT NULL,
  author_kind text,
  author      text,
  created_at  timestamptz,
  doc_id      text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX choices_source ON choices (tenant, namespace, taxonomy_id, source_ref);
SELECT scope_wall('choices');

-- The words that speak for a subject, learned from docs documents. They stay when a subject goes, for when it comes
-- back. One that absorbed others learns under an id of its own, so that taking the merge back brings its old words
-- back.
CREATE TABLE profiles (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  taxonomy_id text NOT NULL,
  words       jsonb NOT NULL,
  docs        bigint NOT NULL,
  created_at  timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX profiles_taxonomy ON profiles (tenant, namespace, taxonomy_id);
SELECT scope_wall('profiles');

-- One row per document and subject, and one without a subject for a document that fits none. day is the one the
-- document is about, or came in on. step counts the times that documents of the taxonomy were filed, for who reads what
-- is new.
CREATE TABLE filings (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  taxonomy_id text NOT NULL,
  subject_id  text NOT NULL,
  doc_id      text NOT NULL,
  score       double precision NOT NULL,
  found_by    text NOT NULL,
  quote       text NOT NULL,
  from_at     bigint NOT NULL,
  to_at       bigint NOT NULL,
  day         text NOT NULL,
  step        bigint NOT NULL,
  created_at  timestamptz,
  several     boolean NOT NULL DEFAULT false,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX filings_subject ON filings (tenant, namespace, taxonomy_id, subject_id, score);
CREATE INDEX filings_step ON filings (tenant, namespace, taxonomy_id, step, doc_id);
CREATE INDEX filings_doc ON filings (tenant, namespace, doc_id);
CREATE INDEX filings_several ON filings (tenant, namespace, taxonomy_id) WHERE several;
SELECT scope_wall('filings');

-- key names what a suggestion is about, so that one that was turned down is not made again.
CREATE TABLE suggestions (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  taxonomy_id text NOT NULL,
  key         text NOT NULL,
  title       text NOT NULL,
  reason      text NOT NULL,
  steps       jsonb NOT NULL,
  status      text NOT NULL,
  by_model    boolean NOT NULL,
  decided_by  text,
  created_at  timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX suggestions_taxonomy ON suggestions (tenant, namespace, taxonomy_id, status);
SELECT scope_wall('suggestions');

-- What was done to a tree. things are the versions it replaced and wrote, for taking it back.
CREATE TABLE changes (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  taxonomy_id text NOT NULL,
  title       text NOT NULL,
  reason      text NOT NULL,
  things      jsonb NOT NULL,
  author_kind text,
  author      text,
  undone_by   text,
  created_at  timestamptz,
  doc_id      text,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX changes_taxonomy ON changes (tenant, namespace, taxonomy_id, created_at);
SELECT scope_wall('changes');

-- How far the work on a taxonomy is, under its id. held_until keeps two jobs from working on it at once. floor and
-- common are what was learned of the documents: the least score that counts, and how many of them have the usual words.
-- feed is the place in the change feed of the documents, version the state of the documents that was reached, tree the
-- parent of each subject when documents were last filed, looked the documents there were when changes were last looked
-- for, counted those that common was counted in, filer the algorithm that filed, step the last one of the filings, and
-- stats the counts and measures. asked counts the changes of a tree, so that a job knows whether one came while it
-- worked. relearn asks for the words of all subjects to be learned again, after a document they were learned from was
-- purged.
CREATE TABLE progress (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  state      text NOT NULL,
  note       text NOT NULL,
  held_until timestamptz,
  floor      double precision NOT NULL,
  common     jsonb NOT NULL,
  scope      text NOT NULL,
  feed       text NOT NULL,
  version    text NOT NULL,
  tree       jsonb NOT NULL,
  looked     bigint NOT NULL,
  counted    bigint NOT NULL,
  filer      text NOT NULL,
  step       bigint NOT NULL,
  seen       jsonb NOT NULL,
  stats      jsonb NOT NULL,
  created_at timestamptz,
  asked      bigint NOT NULL DEFAULT 0,
  relearn    boolean NOT NULL DEFAULT false,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('progress');

-- What the algorithm that files has learned, under the id of the taxonomy, for one that learns. filer names it with its
-- parameters. tree, docs and sure are what it learned from: the subjects, the documents, and those people decided
-- about.
CREATE TABLE lessons (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  taxonomy_id text NOT NULL,
  filer       text NOT NULL,
  tree        text NOT NULL,
  docs        bigint NOT NULL,
  sure        bigint NOT NULL,
  learned     text NOT NULL,
  created_at  timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('lessons');

-- The entities of the graph that stand for subjects, under the ids of the subjects.
CREATE TABLE entities (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  taxonomy_id text NOT NULL,
  entity_id   text NOT NULL,
  label       text NOT NULL,
  parent_id   text NOT NULL,
  created_at  timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('entities');
