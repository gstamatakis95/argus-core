-- Clusters (schema "clusters"): the vectors that an embedding model made of documents (vectors), the clusters that people
-- keep in the graph (pins) and the documents in each of them (members). The groups themselves are worked out when
-- somebody looks, and are not stored.

-- +goose Up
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

-- reach is how far from the centre a new document may be. central is the document in the middle.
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
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('pins');

-- first marks the documents that were there when the cluster was pinned, which say what it is about.
CREATE TABLE members (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  pin_id     text NOT NULL,
  doc_id     text NOT NULL,
  first      boolean NOT NULL,
  created_at timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX members_pin ON members (tenant, namespace, pin_id);
CREATE INDEX members_doc ON members (tenant, namespace, doc_id);
SELECT scope_wall('members');

-- One row per embedding model that is reading documents, so that only one job does at a time. note says why it did not
-- answer, when it did not.
CREATE TABLE readings (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  note       text,
  at         timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('readings');

-- +goose Down
DROP TABLE readings;
DROP TABLE members;
DROP TABLE pins;
DROP TABLE vectors;
