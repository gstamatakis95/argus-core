-- Records (schema "records"): the fields of the documents that are records (records), and the kinds they are of with
-- what goes to the graph (kinds). Both are made from the documents and what people set, and hold today only.

-- fields has the texts under each path: {"host.name": ["web-1"]}. applied is the version of the kind that the record
-- was written to the graph with, and wrote what came of it. older and changed are set for a newer text of a record
-- until it is written: the document before it, and since when what is new in it holds.
CREATE TABLE records (
  tenant     text NOT NULL,
  namespace  text NOT NULL,
  id         text NOT NULL,
  source_ref text NOT NULL,
  title      text NOT NULL,
  date       timestamptz,
  stamp      text,
  kind_id    text,
  fields     jsonb NOT NULL,
  size       bigint NOT NULL,
  applied    text NOT NULL,
  entity_id  text,
  wrote      jsonb,
  older      text,
  changed    text,
  created_at timestamptz,
  PRIMARY KEY (tenant, namespace, id)
);
CREATE INDEX records_fields ON records USING gin (fields);
CREATE INDEX records_kind ON records (tenant, namespace, kind_id, date);
CREATE INDEX records_date ON records (tenant, namespace, date);
CREATE INDEX records_ref ON records (tenant, namespace, source_ref);
CREATE INDEX records_entity ON records (tenant, namespace, entity_id);
SELECT scope_wall('records');

-- profile counts how many records of the kind have each path. learned is from how many records the rules were proposed.
-- form is how the texts of a kind are read: the words they share and the names of the gaps between them. It is empty
-- for records that are JSON. base has the rules that argus proposed from the fields of the kind alone, and rules those
-- with the links to other kinds.
CREATE TABLE kinds (
  tenant      text NOT NULL,
  namespace   text NOT NULL,
  id          text NOT NULL,
  name        text NOT NULL,
  class_id    text,
  name_field  text,
  rules       jsonb NOT NULL,
  active      boolean NOT NULL,
  version     bigint NOT NULL,
  profile     jsonb NOT NULL,
  learned     bigint NOT NULL,
  note        text,
  author_kind text,
  author      text,
  created_at  timestamptz,
  form        jsonb,
  base        jsonb,
  PRIMARY KEY (tenant, namespace, id)
);
SELECT scope_wall('kinds');
